package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
)

const (
	image        = "hsload-go:p61"
	debugPort    = 6060
	deployGoEnv  = "deploy/familyclaw/env/hindsight-go.env"
	containerBin = "/opt/hsload"
)

// stack is the hybrid under load: one Postgres for the whole run, servers restarted per suite.
type stack struct {
	o       *runOpts
	root    string
	work    string
	bin     string
	pgBin   string
	refPy   string
	flash   string
	goArch  string
	goRev   string
	image   string
	hostNet bool // Linux: the container shares the host network; macOS: published ports and host.docker.internal

	fake   *fakellm.Running
	fakeIn string // fakellm base URL as the container sees it
	pg     *pgctl.Server
	db     *pgx.Conn

	starts   int
	py       *proc.Server
	goName   string
	goURL    string
	dbgURL   string
	front    *proc.Server
	frontURL string
	workerID string
}

func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "harness", "profiles")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("run hsload inside the repository")
		}
		dir = parent
	}
}

func run(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, out)
	}
	return out, nil
}

// prepare builds the binaries and the image, starts hsfakellm and Postgres.
func (s *stack) prepare(ctx context.Context) error {
	var err error
	if s.root, err = repoRoot(); err != nil {
		return err
	}
	s.work, s.bin = filepath.Join(s.o.out, "work"), filepath.Join(s.o.out, "work", "bin")
	if err := os.MkdirAll(filepath.Join(s.bin, "linux"), 0o755); err != nil {
		return err
	}
	if s.pgBin, err = pgctl.FindBinDir(); err != nil {
		return err
	}
	s.refPy = filepath.Join(s.root, ".venv-ref", "bin", "python")
	if p := os.Getenv("HSRUN_REF_PY"); p != "" {
		s.refPy = p
	}
	if _, err := os.Stat(s.refPy); err != nil {
		return fmt.Errorf("reference python: %w (run scripts/harness/setup-ref.sh)", err)
	}
	s.flash = filepath.Join(s.root, "runs", "cache", "flashrank")
	if _, err := os.Stat(filepath.Join(s.flash, "ms-marco-MiniLM-L-12-v2")); err != nil {
		return fmt.Errorf("flashrank cache: %w (any hsrun run with the reference fills it)", err)
	}
	s.hostNet = runtime.GOOS == "linux"
	arch, err := run(ctx, s.root, "docker", "info", "--format", "{{.Architecture}}")
	if err != nil {
		return err
	}
	s.goArch = map[string]string{"aarch64": "arm64", "arm64": "arm64", "x86_64": "amd64", "amd64": "amd64"}[strings.TrimSpace(string(arch))]
	if s.goArch == "" {
		return fmt.Errorf("docker architecture %q", arch)
	}
	if s.o.arch != "" {
		if s.o.arch != "amd64" && s.o.arch != "arm64" {
			return fmt.Errorf("--arch: want amd64 or arm64, got %q", s.o.arch)
		}
		s.goArch = s.o.arch
	}
	s.image = image + "-" + s.goArch
	src, err := s.goSource(ctx)
	if err != nil {
		return err
	}
	build := exec.CommandContext(ctx, "go", "build", "-trimpath", "-o", filepath.Join(s.bin, "linux")+"/", "./cmd/hindsight-api")
	build.Dir, build.Env = src, append(os.Environ(), "GOOS=linux", "GOARCH="+s.goArch, "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		return fmt.Errorf("build hindsight-api linux/%s: %w\n%s", s.goArch, err, out)
	}
	if _, err := run(ctx, s.root, "go", "build", "-o", s.bin+"/", "./cmd/hsfront"); err != nil {
		return err
	}
	if _, err := run(ctx, s.root, "docker", "build", "-q", "--platform", "linux/"+s.goArch, "-t", s.image, filepath.Join(s.root, "tools", "hsload", "container")); err != nil {
		return err
	}

	if s.fake, err = fakellm.Start(fakellm.Options{}, 0); err != nil {
		return err
	}
	s.fakeIn = s.hostURL(strings.TrimSuffix(s.fake.URL, "/v1"))

	port, err := pgctl.FreePort()
	if err != nil {
		return err
	}
	cfg := pgctl.Config{BinDir: s.pgBin, DataDir: filepath.Join(s.work, "pgdata"), Port: port,
		ConfFile: filepath.Join(s.root, "harness", "pg", "postgresql.prod.conf"), LogPath: filepath.Join(s.work, "postgres.log")}
	if err := pgctl.Initdb(ctx, cfg); err != nil {
		return err
	}
	if s.pg, err = pgctl.Start(ctx, cfg); err != nil {
		return err
	}
	if s.db, err = pgx.Connect(ctx, s.pg.DatabaseURL()); err != nil {
		return err
	}
	return nil
}

// goSource is the tree the Go server is built from: an export of --rev, or the working tree
// (its HEAD, marked +dirty when Go sources differ from it).
func (s *stack) goSource(ctx context.Context) (string, error) {
	if s.o.rev == "" {
		head, err := run(ctx, s.root, "git", "rev-parse", "HEAD")
		if err != nil {
			return "", err
		}
		s.goRev = strings.TrimSpace(string(head))
		dirty, err := run(ctx, s.root, "git", "status", "--porcelain", "--", "cmd", "internal", "go.mod", "go.sum")
		if err != nil {
			return "", err
		}
		if len(bytes.TrimSpace(dirty)) > 0 {
			s.goRev += "+dirty"
		}
		return s.root, nil
	}
	rev, err := run(ctx, s.root, "git", "rev-parse", "--verify", s.o.rev+"^{commit}")
	if err != nil {
		return "", err
	}
	s.goRev = strings.TrimSpace(string(rev))
	src := filepath.Join(s.work, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		return "", err
	}
	if _, err := run(ctx, s.root, "sh", "-c", `git archive --format=tar "$1" go.mod go.sum cmd internal prompts | tar -x -C "$2"`, "sh", s.goRev, src); err != nil {
		return "", err
	}
	return src, nil
}

// hostURL is a host loopback URL as the Go container reaches it.
func (s *stack) hostURL(u string) string {
	if s.hostNet {
		return u
	}
	return strings.Replace(u, "127.0.0.1", "host.docker.internal", 1)
}

func (s *stack) close() {
	s.stopServers()
	if s.db != nil {
		_ = s.db.Close(context.Background())
	}
	if s.pg != nil {
		_ = s.pg.Stop()
	}
	if s.fake != nil {
		_ = s.fake.Close()
	}
}

func baseEnv() []string {
	env := []string{"PATH=/usr/bin:/bin"}
	if h, err := os.UserHomeDir(); err == nil {
		env = append(env, "HOME="+h)
	}
	return env
}

func setEnv(env []string, k, v string) []string {
	env = slices.DeleteFunc(env, func(e string) bool { return strings.HasPrefix(e, k+"=") })
	return append(env, k+"="+v)
}

// readEnvFile reads KEY=VALUE lines; quotes around a value are dropped as systemd does.
func readEnvFile(path string) ([][2]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out [][2]string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		k, v, ok := strings.Cut(line, "=")
		if line == "" || strings.HasPrefix(line, "#") || !ok {
			continue
		}
		out = append(out, [2]string{k, strings.Trim(v, `"`)})
	}
	return out, sc.Err()
}

// envs returns Python's env (the production profile) and Go's (Python's plus the deploy kit's delta).
func (s *stack) envs(pyPort, goPort int) (py, goEnv []string, err error) {
	prof, err := proc.LoadProfile(filepath.Join(s.root, "harness", "profiles"), "prod")
	if err != nil {
		return nil, nil, err
	}
	fakeBase := strings.TrimSuffix(s.fake.URL, "/v1")
	py, err = prof.Expand(map[string]string{"HSRUN_PORT": strconv.Itoa(pyPort), "HSRUN_DATABASE_URL": s.pg.DatabaseURL(),
		"HSRUN_PROXY_URL": fakeBase, "HSRUN_FLASHRANK_CACHE": s.flash})
	if err != nil {
		return nil, nil, err
	}
	for _, k := range slices.Sorted(maps.Keys(s.o.pySets)) {
		py = setEnv(py, k, s.o.pySets[k])
	}
	goEnv, err = prof.Expand(map[string]string{"HSRUN_PORT": strconv.Itoa(goPort), "HSRUN_DATABASE_URL": s.hostURL(s.pg.DatabaseURL()),
		"HSRUN_PROXY_URL": s.fakeIn, "HSRUN_FLASHRANK_CACHE": "/nonexistent"})
	if err != nil {
		return nil, nil, err
	}
	delta, err := readEnvFile(filepath.Join(s.root, deployGoEnv))
	if err != nil {
		return nil, nil, err
	}
	for _, kv := range delta {
		switch kv[0] {
		case "HINDSIGHT_API_PORT", "HINDSIGHT_API_DATABASE_URL":
		case "HINDSIGHT_API_WORKER_ID":
			s.workerID = kv[1]
			goEnv = setEnv(goEnv, kv[0], kv[1])
		default:
			goEnv = setEnv(goEnv, kv[0], kv[1])
		}
	}
	host, dbg := "0.0.0.0", fmt.Sprintf("0.0.0.0:%d", debugPort)
	if s.hostNet {
		host, dbg = "127.0.0.1", fmt.Sprintf("127.0.0.1:%d", s.o.debugHostPort)
	}
	goEnv = setEnv(goEnv, "HINDSIGHT_API_HOST", host)
	goEnv = setEnv(goEnv, "HINDSIGHT_GO_DEBUG_ADDR", dbg)
	for _, k := range slices.Sorted(maps.Keys(s.o.sets)) {
		goEnv = setEnv(goEnv, k, s.o.sets[k])
	}
	return py, goEnv, nil
}

// startServers starts Python, the Go container and hsfront, in the production order.
func (s *stack) startServers(ctx context.Context) error {
	s.starts++
	pyPort, err := pgctl.FreePort()
	if err != nil {
		return err
	}
	goPort, err := pgctl.FreePort()
	if err != nil {
		return err
	}
	if s.hostNet {
		if s.o.debugHostPort, err = pgctl.FreePort(); err != nil {
			return err
		}
	}
	pyEnv, goEnv, err := s.envs(pyPort, goPort)
	if err != nil {
		return err
	}
	s.py, err = proc.StartServer(ctx, proc.ServerSpec{Name: fmt.Sprintf("python-%d", s.starts), Path: s.refPy,
		Args: []string{"-m", "hindsight_api.main"}, Env: append(baseEnv(), pyEnv...),
		WorkDir: filepath.Join(s.work, "python-cwd"), Port: pyPort, LogPath: filepath.Join(s.work, fmt.Sprintf("python-%d.log", s.starts))})
	if err != nil {
		return err
	}
	if err := s.startGo(ctx, goPort, goEnv); err != nil {
		return err
	}
	frontPort, err := pgctl.FreePort()
	if err != nil {
		return err
	}
	s.front, err = proc.StartServer(ctx, proc.ServerSpec{Name: fmt.Sprintf("hsfront-%d", s.starts), Path: filepath.Join(s.bin, "hsfront"),
		Args: []string{"-listen", "127.0.0.1:" + strconv.Itoa(frontPort), "-go", s.goURL, "-python", s.py.BaseURL,
			"-log", filepath.Join(s.work, "hsfront.jsonl")},
		Env: baseEnv(), WorkDir: filepath.Join(s.work, "hsfront-cwd"), Port: frontPort,
		LogPath: filepath.Join(s.work, fmt.Sprintf("hsfront-%d.log", s.starts)), Ready: 30 * time.Second})
	if err != nil {
		return err
	}
	s.frontURL = s.front.BaseURL
	return nil
}

func (s *stack) startGo(ctx context.Context, goPort int, env []string) error {
	s.goName = fmt.Sprintf("hsload-go-%d-%d", os.Getpid(), s.starts)
	envFile := filepath.Join(s.work, fmt.Sprintf("go-%d.env", s.starts))
	if err := os.WriteFile(envFile, []byte(strings.Join(env, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	args := []string{"run", "-d", "--name", s.goName, "--cpus", s.o.cpus, "--env-file", envFile,
		"-v", filepath.Join(s.bin, "linux") + ":" + containerBin + ":ro", "--stop-timeout", "60"}
	s.goURL = "http://127.0.0.1:" + strconv.Itoa(goPort)
	if s.hostNet {
		args = append(args, "--network", "host")
		s.dbgURL = "http://127.0.0.1:" + strconv.Itoa(s.o.debugHostPort)
	} else {
		dbg, err := pgctl.FreePort()
		if err != nil {
			return err
		}
		args = append(args, "-p", fmt.Sprintf("127.0.0.1:%d:%d", goPort, goPort), "-p", fmt.Sprintf("127.0.0.1:%d:%d", dbg, debugPort))
		s.dbgURL = "http://127.0.0.1:" + strconv.Itoa(dbg)
	}
	args = append(args, "--platform", "linux/"+s.goArch, s.image, containerBin+"/hindsight-api")
	if _, err := run(ctx, s.root, "docker", args...); err != nil {
		return err
	}
	start := clock.MonoNow()
	for {
		if resp, err := http.Get(s.goURL + "/health"); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		state, _ := run(ctx, s.root, "docker", "inspect", "-f", "{{.State.Running}}", s.goName)
		if strings.TrimSpace(string(state)) != "true" {
			s.saveGoLog()
			return fmt.Errorf("go container exited (log %s)", s.goLog())
		}
		if clock.Since(start) > 180*time.Second {
			return fmt.Errorf("go: /health not 200 after 180 s (log %s)", s.goLog())
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (s *stack) goLog() string { return filepath.Join(s.work, fmt.Sprintf("go-%d.log", s.starts)) }

func (s *stack) saveGoLog() {
	out, _ := exec.Command("docker", "logs", s.goName).CombinedOutput()
	_ = os.WriteFile(s.goLog(), out, 0o644)
}

func (s *stack) stopServers() {
	if s.front != nil {
		_ = s.front.Stop()
		s.front = nil
	}
	if s.goName != "" {
		_, _ = exec.Command("docker", "stop", "-t", "60", s.goName).CombinedOutput()
		s.saveGoLog()
		_, _ = exec.Command("docker", "rm", "-f", s.goName).CombinedOutput()
		s.goName = ""
	}
	if s.py != nil {
		_ = s.py.Stop()
		s.py = nil
	}
}

// probe reads one sample of the Go process (container PID 1) and its cgroup, plus Python's RSS.
func (s *stack) probe(ctx context.Context) sample {
	sm := sample{RSS: -1, HWM: -1, Anon: -1, File: -1, CgCurrent: -1, CgPeak: -1, PyRSS: -1, Goroutines: -1,
		HeapObj: -1, HeapGoal: -1, GoTotal: -1, GCCycles: -1}
	out, _ := exec.CommandContext(ctx, "docker", "exec", s.goName, "cat", "/proc/1/status",
		"/sys/fs/cgroup/memory.current", "/sys/fs/cgroup/memory.peak").Output()
	var nums []int64
	for _, line := range strings.Split(string(out), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(line), 10, 64); err == nil {
				nums = append(nums, n)
			}
			continue
		}
		f := strings.Fields(v)
		if len(f) != 2 || f[1] != "kB" {
			continue
		}
		n, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil {
			continue
		}
		switch k {
		case "VmRSS":
			sm.RSS = n << 10
		case "VmHWM":
			sm.HWM = n << 10
		case "RssAnon":
			sm.Anon = n << 10
		case "RssFile":
			sm.File = n << 10
		}
	}
	if len(nums) == 2 {
		sm.CgCurrent, sm.CgPeak = nums[0], nums[1]
	}
	if s.py != nil {
		if b, err := exec.CommandContext(ctx, "ps", "-o", "rss=", "-p", strconv.Itoa(s.py.Pid())).Output(); err == nil {
			if n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil {
				sm.PyRSS = n << 10
			}
		}
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.dbgURL+"/debug/vars", nil)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		var v struct {
			Runtime map[string]int64 `json:"runtime"`
		}
		if json.NewDecoder(resp.Body).Decode(&v) == nil && v.Runtime != nil {
			sm.Goroutines, sm.HeapObj, sm.HeapGoal = v.Runtime["goroutines"], v.Runtime["heap_objects_bytes"], v.Runtime["heap_goal_bytes"]
			sm.GoTotal, sm.GCCycles = v.Runtime["total_bytes"], v.Runtime["gc_cycles"]
		}
		_ = resp.Body.Close()
	}
	return sm
}

// heapProfile saves the Go server's heap profile and its inuse_space top 20.
func (s *stack) heapProfile(ctx context.Context, suite string) error {
	resp, err := http.Get(s.dbgURL + "/debug/pprof/heap")
	if err != nil {
		return err
	}
	b, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return err
	}
	pb := filepath.Join(s.work, suite+"-heap.pb.gz")
	if err := os.WriteFile(pb, b, 0o644); err != nil {
		return err
	}
	top, err := run(ctx, s.root, "go", "tool", "pprof", "-top", "-nodecount=20", "-sample_index=inuse_space", pb)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.o.out, suite+"-heap-top.txt"), top, 0o644)
}

// queryInts runs SQL returning (label, count) rows.
func (s *stack) queryInts(ctx context.Context, sql string, args ...any) (map[string]int, error) {
	rows, err := s.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

func (s *stack) operations(ctx context.Context) (map[string]int, error) {
	return s.queryInts(ctx, `SELECT operation_type || ' ' || status || ' ' ||
		CASE WHEN worker_id IS NULL THEN 'none' WHEN worker_id = $1 THEN 'go' ELSE 'python' END, count(*)::int
		FROM public.async_operations GROUP BY 1`, s.workerID)
}

func (s *stack) units(ctx context.Context) (map[string]int, error) {
	return s.queryInts(ctx, `SELECT fact_type, count(*)::int FROM public.memory_units GROUP BY 1`)
}

// drain waits until no operation is pending or processing (two polls in a row).
func (s *stack) drain(ctx context.Context, limit time.Duration, label string) error {
	start, quiet, lastLog := clock.MonoNow(), 0, clock.MonoNow()
	for {
		var open int
		if err := s.db.QueryRow(ctx, `SELECT count(*) FROM public.async_operations WHERE status IN ('pending', 'processing')`).Scan(&open); err != nil {
			return err
		}
		if open == 0 {
			if quiet++; quiet == 2 {
				return nil
			}
		} else {
			quiet = 0
		}
		if clock.Since(lastLog) > time.Minute {
			fmt.Printf("hsload: %s: %d operations open after %s\n", label, open, clock.Since(start).Round(time.Second))
			lastLog = clock.MonoNow()
		}
		if clock.Since(start) > limit {
			return fmt.Errorf("%s: %d operations still open after %s", label, open, limit)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func (s *stack) pgDump(ctx context.Context, path string) error {
	_, err := run(ctx, s.root, filepath.Join(s.pgBin, "pg_dump"), "-Fc", "-f", path, s.pg.DatabaseURL())
	return err
}

func (s *stack) pgRestore(ctx context.Context, path string) error {
	_, err := run(ctx, s.root, filepath.Join(s.pgBin, "pg_restore"), "--no-owner", "--no-privileges", "--exit-on-error",
		"-d", s.pg.DatabaseURL(), path)
	return err
}
