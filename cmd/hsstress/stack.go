package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
)

// tools are the binaries a run needs.
type tools struct {
	root, pgBin, refPy, flash string
	goBin, frontBin, hookBin  string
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
			return "", errors.New("run hsstress inside the repository")
		}
		dir = parent
	}
}

// findTools locates Postgres and the reference venv and builds the hsstress hindsight-api, hsfront
// and hswebhook into binDir unless goBin is given (then the other two are expected next to it).
func findTools(ctx context.Context, goBin string) (*tools, error) {
	t := &tools{}
	var err error
	if t.root, err = repoRoot(); err != nil {
		return nil, err
	}
	if t.pgBin, err = pgctl.FindBinDir(); err != nil {
		return nil, err
	}
	t.refPy = filepath.Join(t.root, ".venv-ref", "bin", "python")
	if p := os.Getenv("HSRUN_REF_PY"); p != "" {
		t.refPy = p
	}
	if _, err := os.Stat(t.refPy); err != nil {
		return nil, fmt.Errorf("reference python: %w (run scripts/harness/setup-ref.sh)", err)
	}
	t.flash = filepath.Join(t.root, "runs", "cache", "flashrank")
	binDir := filepath.Join(t.root, "runs", "cache", "hsstress-bin")
	if goBin != "" {
		if t.goBin, err = filepath.Abs(goBin); err != nil {
			return nil, err
		}
		binDir = filepath.Dir(t.goBin)
	} else {
		t.goBin = filepath.Join(binDir, "hindsight-api")
		if err := build(ctx, t.root, binDir, "hsstress", "./cmd/hindsight-api"); err != nil {
			return nil, err
		}
		if err := build(ctx, t.root, binDir, "", "./cmd/hsfront", "./cmd/hswebhook"); err != nil {
			return nil, err
		}
	}
	t.frontBin, t.hookBin = filepath.Join(binDir, "hsfront"), filepath.Join(binDir, "hswebhook")
	for _, b := range []string{t.goBin, t.frontBin, t.hookBin} {
		if _, err := os.Stat(b); err != nil {
			return nil, fmt.Errorf("binary: %w", err)
		}
	}
	return t, nil
}

func build(ctx context.Context, root, out, tags string, pkgs ...string) error {
	args := []string{"build", "-o", out + "/"}
	if tags != "" {
		args = append(args, "-tags", tags)
	}
	cmd := exec.CommandContext(ctx, "go", append(args, pkgs...)...)
	cmd.Dir = root
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build %s: %w\n%s", strings.Join(pkgs, " "), err, b)
	}
	return nil
}

func baseEnv() []string {
	env := []string{"PATH=/usr/bin:/bin"}
	if h, err := os.UserHomeDir(); err == nil {
		env = append(env, "HOME="+h)
	}
	return env
}

func setEnv(env []string, kv ...string) []string {
	for i := 0; i+1 < len(kv); i += 2 {
		k := kv[i]
		env = slices.DeleteFunc(env, func(e string) bool { return strings.HasPrefix(e, k+"=") })
		env = append(env, k+"="+kv[i+1])
	}
	return env
}

// upstream is the in-process hsfakellm behind a fault and request-log layer: while faults are on,
// each embeddings request fails with probability rate (500, 503 or 429); chat is never faulted.
type upstream struct {
	inner http.Handler
	srv   *http.Server
	url   string
	start time.Time

	mu     sync.Mutex
	rng    *rand.Rand
	rate   float64
	faults bool
	log    *os.File
	counts map[string]int
	// holdMatch holds chat requests whose body contains it until the hold is lifted (handover8).
	holdMatch string
	holdGate  chan struct{}
	held      int
}

// setHold holds the chat requests containing match from now on; "" releases the held ones.
func (u *upstream) setHold(match string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.holdGate != nil {
		close(u.holdGate)
		u.holdGate = nil
	}
	u.holdMatch, u.held = match, 0
	if match != "" {
		u.holdGate = make(chan struct{})
	}
}

// holdNoMore lets later requests pass; the held ones stay held until setHold.
func (u *upstream) holdNoMore() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.holdMatch = ""
}

// waitHeld waits until a request is held.
func (u *upstream) waitHeld(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		u.mu.Lock()
		n := u.held
		u.mu.Unlock()
		if n > 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return fmt.Errorf("no request held within %s", timeout)
}

// hold blocks a chat request that matches the hold until it is lifted or the client goes away;
// false means the client went away.
func (u *upstream) hold(r *http.Request) bool {
	u.mu.Lock()
	match, gate := u.holdMatch, u.holdGate
	u.mu.Unlock()
	if gate == nil || match == "" {
		return true
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	if !bytes.Contains(body, []byte(match)) {
		return true
	}
	u.mu.Lock()
	u.held++
	u.mu.Unlock()
	select {
	case <-gate:
		return true
	case <-r.Context().Done():
		return false
	}
}

type proxyRecord struct {
	T      float64 `json:"t"`
	Kind   string  `json:"kind"`
	Status int     `json:"status"`
	Fault  bool    `json:"fault,omitempty"`
	MS     int64   `json:"ms"`
}

func startUpstream(logPath string, seed uint64, rate float64) (*upstream, error) {
	fs, err := fakellm.New(fakellm.Options{})
	if err != nil {
		return nil, err
	}
	f, err := os.Create(logPath)
	if err != nil {
		return nil, err
	}
	u := &upstream{inner: fs.WithReflect(), rng: rand.New(rand.NewPCG(seed, 0xfa17)), rate: rate, log: f,
		counts: map[string]int{}, start: time.Now()}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	u.srv = &http.Server{Handler: u, ReadHeaderTimeout: 10 * time.Second}
	u.url = "http://" + ln.Addr().String()
	go func() { _ = u.srv.Serve(ln) }()
	return u, nil
}

func (u *upstream) setFaults(on bool) {
	u.mu.Lock()
	u.faults = on
	u.mu.Unlock()
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

var faultStatuses = []int{500, 503, 429}

func (u *upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	t0 := time.Now()
	kind := "chat"
	if strings.HasSuffix(r.URL.Path, "/embeddings") {
		kind = "embeddings"
	}
	status := 0
	u.mu.Lock()
	if kind == "embeddings" && u.faults && u.rng.Float64() < u.rate {
		status = faultStatuses[u.rng.IntN(len(faultStatuses))]
	}
	u.mu.Unlock()
	if kind == "chat" && !u.hold(r) {
		return
	}
	rec := proxyRecord{T: time.Since(u.start).Seconds(), Kind: kind}
	if status != 0 {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"error":{"message":"hsstress: injected %d","type":"server_error"}}`, status)
		rec.Status, rec.Fault = status, true
	} else {
		sw := &statusWriter{ResponseWriter: w, status: 200}
		u.inner.ServeHTTP(sw, r)
		rec.Status = sw.status
	}
	rec.MS = time.Since(t0).Milliseconds()
	b, _ := json.Marshal(rec)
	u.mu.Lock()
	_, _ = u.log.Write(append(b, '\n'))
	key := kind
	if rec.Fault {
		key += "_fault"
	}
	u.counts[key]++
	u.mu.Unlock()
}

func (u *upstream) close() map[string]int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = u.srv.Shutdown(ctx)
	u.mu.Lock()
	defer u.mu.Unlock()
	_ = u.log.Close()
	return u.counts
}

// cluster is the run's Postgres.
type cluster struct {
	pg      *pgctl.Server
	dataDir string
	url     string
}

func startCluster(ctx context.Context, t *tools, dir string) (*cluster, error) {
	port, err := pgctl.FreePort()
	if err != nil {
		return nil, err
	}
	cfg := pgctl.Config{BinDir: t.pgBin, DataDir: filepath.Join(dir, "pgdata"), Port: port,
		ConfFile: filepath.Join(t.root, "harness", "pg", "postgresql.prod.conf"), LogPath: filepath.Join(dir, "postgres.log"),
		Settings: []string{"max_connections=400"}}
	if err := pgctl.Initdb(ctx, cfg); err != nil {
		return nil, err
	}
	pg, err := pgctl.Start(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &cluster{pg: pg, dataDir: cfg.DataDir, url: pg.DatabaseURL()}, nil
}

func (c *cluster) stop(keep bool) error {
	err := c.pg.Stop()
	if !keep {
		err = errors.Join(err, os.RemoveAll(c.dataDir))
	}
	return err
}

// member is one restartable process of the fleet: a standalone worker or an API server.
type member struct {
	Name   string // also the worker id
	Side   string // go | python
	Role   string // worker | api
	Port   int
	Path   string
	Args   []string
	Env    []string
	dir    string
	starts int
	mu     sync.Mutex
	srv    *proc.Server
}

func (m *member) start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.starts++
	s, err := proc.StartServer(ctx, proc.ServerSpec{Name: fmt.Sprintf("%s-%d", m.Name, m.starts), Path: m.Path, Args: m.Args,
		Env: m.Env, WorkDir: filepath.Join(m.dir, m.Name+"-cwd"), Port: m.Port,
		LogPath: filepath.Join(m.dir, "logs", fmt.Sprintf("%s-%d.log", m.Name, m.starts))})
	if err != nil {
		return fmt.Errorf("%s: %w", m.Name, err)
	}
	m.srv = s
	return nil
}

func (m *member) url() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.srv.BaseURL
}

// kill sends SIGKILL and returns the pid it killed.
func (m *member) kill() (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pid := m.srv.Pid()
	return pid, m.srv.Process.Stop(syscall.SIGKILL, 10*time.Second)
}

// running reports a started process that was neither stopped nor killed.
func (m *member) running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.srv == nil {
		return false
	}
	select {
	case <-m.srv.Done():
		return false
	default:
		return true
	}
}

func (m *member) stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.srv == nil {
		return nil
	}
	return m.srv.Stop()
}

// waitTCP waits until addr accepts connections.
func waitTCP(ctx context.Context, addr string, timeout time.Duration) error {
	start := clock.MonoNow()
	for {
		if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
			return c.Close()
		}
		if clock.Since(start) > timeout {
			return fmt.Errorf("%s did not listen within %s", addr, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

const harnessSQL = `
CREATE TABLE IF NOT EXISTS harness._exec_log (
    seq            bigserial PRIMARY KEY,
    operation_ids  uuid[] NOT NULL,
    operation_type text NOT NULL,
    worker_id      text NOT NULL,
    pid            int NOT NULL,
    side           text NOT NULL,
    started_at     timestamptz NOT NULL,
    ended_at       timestamptz,
    outcome        text
);
CREATE TABLE IF NOT EXISTS harness._kills (
    seq       bigserial PRIMARY KEY,
    worker_id text NOT NULL,
    pid       int NOT NULL,
    at        timestamptz NOT NULL DEFAULT clock_timestamp()
);`

// installHarness adds the status-log trigger, the execution log and the kill log.
func installHarness(ctx context.Context, db *pgx.Conn, root string) error {
	trig, err := os.ReadFile(filepath.Join(root, "harness", "sql", "status_log_trigger.sql"))
	if err != nil {
		return err
	}
	if _, err := db.Exec(ctx, string(trig)); err != nil {
		return fmt.Errorf("status log trigger: %w", err)
	}
	if _, err := db.Exec(ctx, harnessSQL); err != nil {
		return fmt.Errorf("exec log: %w", err)
	}
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func itoa(n int) string { return strconv.Itoa(n) }
