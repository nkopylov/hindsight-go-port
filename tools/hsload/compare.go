package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

// hsload compare: Hindsight (Python) from PyPI against the Go port, side by side in containers.

const (
	pgImage       = "pgvector/pgvector:0.8.7-pg18"
	toolImage     = "debian:trixie-slim"
	pythonVersion = "1.4.1"
	pythonImage   = "hsload-python:" + pythonVersion
	goImage       = "hsload-go-release:local"
	templateDB    = "bench_template"
	publishedPy   = "ghcr.io/vectorize-io/hindsight-api:" + pythonVersion + "-slim"
	publishedFull = "ghcr.io/vectorize-io/hindsight-api:" + pythonVersion
	publishedGo   = "ghcr.io/nkopylov/hindsight-go-port:0.13.1"
)

type compareOpts struct {
	out, seedFile, rev            string
	rounds, startups, empty       int
	requests, warmup, conc, convs int
	cpus                          int
	memory                        string
	settle                        float64
	quick, skipDisk, profile      bool
	servers                       []string
	sets                          map[string]string
}

type serverSpec struct {
	Name  string            `json:"name"`
	Image string            `json:"image"`
	Cmd   string            `json:"command"`
	Extra map[string]string `json:"env_extra,omitempty"`
}

var serverSpecs = []serverSpec{
	{Name: "python", Image: pythonImage, Cmd: "/venv/bin/hindsight-api"},
	{Name: "go", Image: goImage, Cmd: "/usr/local/bin/hindsight-api"},
	{Name: "python-2-workers", Image: pythonImage, Cmd: "/venv/bin/hindsight-api", Extra: map[string]string{"HINDSIGHT_API_WORKERS": "2"}},
}

type overlap struct {
	A         string  `json:"a"`
	B         string  `json:"b"`
	Kind      string  `json:"kind"`
	Conc      int     `json:"conc"`
	N         int     `json:"n"`
	Identical int     `json:"identical"` // the same answer: recall the same ids in the same order, reflect the same text
	Jaccard   float64 `json:"mean_jaccard,omitempty"`
	Worst     float64 `json:"min_jaccard,omitempty"`
	Top10     float64 `json:"mean_jaccard_top10,omitempty"`
	Common    int     `json:"memories_in_both,omitempty"`
	SameScore int     `json:"memories_in_both_same_scores,omitempty"`
}

type compareRun struct {
	Kind      string            `json:"kind"` // smoke or full
	Started   string            `json:"started"`
	Seconds   float64           `json:"seconds"`
	Host      map[string]string `json:"host"`
	Versions  map[string]string `json:"versions"`
	Settings  map[string]any    `json:"settings"`
	Env       map[string]string `json:"env"`
	Servers   []serverSpec      `json:"servers"`
	Seed      map[string]int    `json:"seed"`
	Disk      map[string]int64  `json:"disk_bytes,omitempty"`
	Startup   []*serverRun      `json:"startup"`
	Rounds    []*serverRun      `json:"rounds"`
	Overlap   []overlap         `json:"overlap"`
	DiskNotes map[string]string `json:"disk_notes,omitempty"`
}

type compare struct {
	compareOpts
	root, work, id string
	arch           string
	ncpu           int
	serverSet      string // CPUs of the server alone; empty when all share
	otherSet       string
	pgID, stubID   string
	cgroup         string // format of a container's cgroup directory
	res            compareRun
}

func compareCmd(args []string) error {
	c := &compare{compareOpts: compareOpts{sets: setFlag{}}, id: "hsload-" + strconv.Itoa(os.Getpid())}
	fs := flag.NewFlagSet("hsload compare", flag.ExitOnError)
	fs.StringVar(&c.out, "out", "runs/hsload-compare/full", "directory for raw.json and tables.md (with --quick: runs/hsload-compare/smoke)")
	fs.StringVar(&c.rev, "rev", "", "build the Go server from this git revision instead of the working tree")
	fs.StringVar(&c.seedFile, "seed-file", "runs/hsload-compare/bench-seed.dump", "pg_dump of the seeded bank: used when it exists, written after seeding otherwise")
	fs.IntVar(&c.rounds, "rounds", 5, "load rounds; each starts every server once on a fresh copy of the bank")
	fs.IntVar(&c.startups, "startups", 12, "timed starts per server on the seeded database, after one discarded start")
	fs.IntVar(&c.empty, "empty-startups", 5, "timed starts per server on an empty database")
	fs.IntVar(&c.requests, "requests", 80, "requests per kind and round, one at a time; twice as many at --concurrency")
	fs.IntVar(&c.warmup, "warmup", 10, "discarded requests before each measurement")
	fs.IntVar(&c.conc, "concurrency", 8, "clients of the concurrent measurements")
	fs.IntVar(&c.convs, "conversations", 5, "LoCoMo conversations in the bank")
	fs.IntVar(&c.cpus, "cpus", 2, "CPU limit of the server's container")
	fs.StringVar(&c.memory, "memory", "2g", "memory limit of the server's container")
	fs.Float64Var(&c.settle, "settle", 15, "seconds without requests before the idle and after-load memory samples")
	fs.BoolVar(&c.quick, "quick", false, "smoke run: 1 round, 8 requests, 2 starts, 2 conversations; the numbers mean nothing")
	fs.BoolVar(&c.skipDisk, "skip-disk", false, "do not measure image sizes (needs to pull two published images)")
	fs.BoolVar(&c.profile, "profile", false, "instead of measuring: per kind of request, where its time goes on both servers, and the Go server's CPU and allocation profiles")
	servers := fs.String("servers", "python,go,python-2-workers", "servers to run, in this order in every round")
	fs.Var(setFlag(c.sets), "set", "env override for every server KEY=VALUE (repeatable)")
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		return errors.New("usage: hsload compare [flags]; hsload compare-tables RAW.json")
	}
	c.servers = strings.Split(*servers, ",")
	c.res.Kind = "full"
	if c.quick {
		if c.out == fs.Lookup("out").DefValue {
			c.out = "runs/hsload-compare/smoke"
		}
		c.rounds, c.startups, c.empty, c.requests, c.warmup, c.convs, c.settle = 1, 2, 1, 8, 3, 2, 4
		c.seedFile, c.res.Kind = strings.TrimSuffix(c.seedFile, ".dump")+"-quick.dump", "smoke"
	}
	if c.profile {
		c.res.Kind = "profile"
		if c.out == fs.Lookup("out").DefValue {
			c.out = "runs/hsload-compare/profile"
		}
	}
	if c.settle < 3 {
		return errors.New("--settle: want at least 3")
	}
	for _, n := range c.servers {
		if !slices.ContainsFunc(serverSpecs, func(s serverSpec) bool { return s.Name == n }) {
			return fmt.Errorf("--servers: unknown server %q", n)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer c.cleanup()
	return c.run(ctx)
}

func (c *compare) logf(format string, args ...any) {
	fmt.Printf("%s hsload: "+format+"\n", append([]any{clock.MonoNow().Format("15:04:05")}, args...)...)
}

func (c *compare) docker(ctx context.Context, args ...string) (string, error) {
	out, err := run(ctx, c.root, "docker", args...)
	return strings.TrimSpace(string(out)), err
}

func (c *compare) cleanup() {
	ctx := context.Background()
	if ids, err := c.docker(ctx, "ps", "-aq", "--filter", "label=hsload="+c.id); err == nil && ids != "" {
		_, _ = c.docker(ctx, append([]string{"rm", "-fv"}, strings.Fields(ids)...)...)
	}
	_, _ = c.docker(ctx, "network", "rm", c.id)
	if c.work != "" {
		_ = os.RemoveAll(c.work)
	}
}

func (c *compare) run(ctx context.Context) error {
	started := clock.MonoNow()
	c.res.Started = started.UTC().Format(time.RFC3339)
	var err error
	if c.root, err = repoRoot(); err != nil {
		return err
	}
	raw, err := fetchLocomo(ctx, filepath.Join(c.root, "runs", "cache", "locomo10.json"))
	if err != nil {
		return err
	}
	data, err := buildData(raw, c.convs)
	if err != nil {
		return err
	}
	phases, err := data.phases(c.requests, c.warmup, c.conc)
	if err != nil {
		return err
	}
	if err := c.prepare(ctx); err != nil {
		return err
	}
	if err := c.seed(ctx, data); err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	c.logf("bank: %v", c.res.Seed)
	c.res.Seed["queries_without_date"], c.res.Seed["queries_with_date"] = data.plainQ, data.datedQ

	if c.profile {
		return c.profileRun(ctx, data, phases)
	}

	single := c.specs(false)
	for i := range c.startups + 1 {
		for _, s := range single {
			r, err := c.session(ctx, s, templateDB, &plan{})
			if err != nil {
				return err
			}
			r.Round, r.DB, r.Discarded = i, "seeded", i == 0
			c.res.Startup = append(c.res.Startup, r)
		}
	}
	for i := range c.empty {
		for _, s := range single {
			r, err := c.session(ctx, s, "", &plan{})
			if err != nil {
				return err
			}
			r.Round, r.DB = i+1, "empty"
			c.res.Startup = append(c.res.Startup, r)
		}
	}
	c.logf("starts measured")
	first := data.plain[len(data.plain)-1]
	for i := range c.rounds {
		for _, s := range c.specs(true) {
			r, err := c.session(ctx, s, templateDB, &plan{Settle: c.settle, First: &first, Phases: phases})
			if err != nil {
				return err
			}
			r.Round, r.DB = i+1, "seeded"
			c.res.Rounds = append(c.res.Rounds, r)
			c.logf("round %d/%d %s: %s", i+1, c.rounds, s.Name, brief(r))
		}
	}
	c.res.Overlap = overlaps(c.res.Rounds)
	if !c.skipDisk {
		if err := c.disk(ctx); err != nil {
			return fmt.Errorf("disk: %w", err)
		}
	}
	c.res.Seconds = math.Round(clock.Since(started).Seconds())
	if err := c.write(); err != nil {
		return err
	}
	failed := 0
	for _, r := range c.res.Rounds {
		for _, p := range r.Phases {
			failed += p.Failed
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d requests failed; see \"errors\" in raw.json", failed)
	}
	return nil
}

// specs are the chosen servers; the starts are timed for the default configuration of each server only.
func (c *compare) specs(all bool) []serverSpec {
	var out []serverSpec
	for _, n := range c.servers {
		s := serverSpecs[slices.IndexFunc(serverSpecs, func(s serverSpec) bool { return s.Name == n })]
		if all || s.Extra == nil {
			out = append(out, s)
		}
	}
	return out
}

func (c *compare) prepare(ctx context.Context) error {
	c.work = filepath.Join(c.root, "runs", "hsload-compare", c.id)
	bin, image := filepath.Join(c.work, "bin"), filepath.Join(c.work, "image")
	for _, p := range []*string{&c.out, &c.seedFile} {
		if !filepath.IsAbs(*p) {
			*p = filepath.Join(c.root, *p)
		}
	}
	// Before any "docker run": its output is read, and a pull would be part of it.
	for _, ref := range []string{pgImage, toolImage} {
		if _, err := c.docker(ctx, "image", "inspect", ref); err == nil {
			continue
		}
		if _, err := c.docker(ctx, "pull", "-q", ref); err != nil {
			return err
		}
	}
	host, err := c.docker(ctx, "info", "--format", "{{.NCPU}}|{{.MemTotal}}|{{.Architecture}}|{{.OperatingSystem}}|{{.KernelVersion}}|{{.ServerVersion}}|{{.ContainersRunning}}|{{.CgroupDriver}}")
	if err != nil {
		return err
	}
	h := strings.Split(host, "|")
	c.ncpu, _ = strconv.Atoi(h[0])
	c.arch = map[string]string{"aarch64": "arm64", "arm64": "arm64", "x86_64": "amd64", "amd64": "amd64"}[h[2]]
	c.cgroup = cgroupRoot + "/docker/%s"
	if h[7] == "systemd" {
		c.cgroup = cgroupRoot + "/system.slice/docker-%s.scope"
	}
	platform := filepath.Join(image, "linux", c.arch)
	for _, d := range []string{bin, platform, filepath.Dir(c.seedFile), c.out} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	c.res.Host = map[string]string{"cpu": hostCPU(ctx), "docker_cpus": h[0], "docker_memory_bytes": h[1], "arch": c.arch,
		"docker": h[3] + " " + h[5], "kernel": h[4], "other_running_containers": h[6]}
	if c.ncpu >= c.cpus+2 {
		siblings, err := c.docker(ctx, "run", "--rm", "--label", "hsload="+c.id, toolImage, "cat", "/sys/devices/system/cpu/cpu0/topology/thread_siblings_list")
		if err != nil {
			return err
		}
		c.res.Host["cpu0_core"] = siblings
		c.serverSet, c.otherSet = cpuSets(siblings, c.cpus, c.ncpu)
	} else {
		c.logf("WARNING: Docker has %d CPUs; the server shares them with Postgres, the stub and the client. Give it %d or more for a real run", c.ncpu, c.cpus+2)
	}

	if h[6] != "0" {
		c.logf("WARNING: %s other containers are running; stop them for a real run", h[6])
	}

	st := &stack{o: &runOpts{rev: c.rev}, root: c.root, work: c.work}
	src, err := st.goSource(ctx)
	if err != nil {
		return err
	}
	build := func(dir, out, flags string, pkgs ...string) error {
		cmd := exec.CommandContext(ctx, "go", append([]string{"build", "-trimpath", "-ldflags", flags, "-o", out + "/"}, pkgs...)...)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), "GOOS=linux", "GOARCH="+c.arch, "CGO_ENABLED=0")
		if b, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("go build %v: %w\n%s", pkgs, err, b)
		}
		return nil
	}
	c.logf("building the Go server at %s", st.goRev)
	if err := build(src, platform, "-s -w", "./cmd/hindsight-api", "./cmd/hindsight-admin", "./cmd/hshealth"); err != nil {
		return err
	}
	if err := build(c.root, bin, "", "./tools/hsload"); err != nil {
		return err
	}
	dockerfile := filepath.Join(c.root, "tools", "hsload", "compare")
	if _, err := c.docker(ctx, "build", "-q", "--build-arg", "TARGETPLATFORM=linux/"+c.arch, "-t", goImage, "-f", filepath.Join(c.root, "Dockerfile"), image); err != nil {
		return err
	}
	c.logf("building the Python image (minutes on the first run)")
	if _, err := c.docker(ctx, "build", "-q", "-t", pythonImage, "-f", filepath.Join(dockerfile, "python.Dockerfile"), dockerfile); err != nil {
		return err
	}

	c.res.Env = map[string]string{
		"TZ": "UTC", "HINDSIGHT_API_HOST": "0.0.0.0", "HINDSIGHT_API_PORT": "8888", "HINDSIGHT_API_WORKER_ID": "benchmark",
		"HINDSIGHT_API_DATABASE_URL": "postgresql://hindsight:hindsight@pg:5432/bench",
		"HINDSIGHT_API_LLM_PROVIDER": "openai", "HINDSIGHT_API_LLM_MODEL": "gpt-4o-mini", "HINDSIGHT_API_LLM_API_KEY": "benchmark",
		"HINDSIGHT_API_LLM_BASE_URL":        "http://stub:" + stubPort + "/v1",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER": "openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL": "text-embedding-3-small",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY": "benchmark", "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL": "http://stub:" + stubPort + "/v1",
		"HINDSIGHT_API_RERANKER_PROVIDER": "rrf", "HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION": "false",
	}
	maps.Copy(c.res.Env, c.sets)
	c.res.Servers = c.specs(true)
	c.res.Settings = map[string]any{"rounds": c.rounds, "startups": c.startups, "empty_startups": c.empty, "requests": c.requests,
		"warmup": c.warmup, "concurrency": c.conc, "conversations": c.convs, "server_cpus": c.cpus, "server_memory": c.memory,
		"settle_s": c.settle, "server_cpu_set": c.serverSet, "other_cpu_set": c.otherSet}

	if _, err := c.docker(ctx, "network", "create", "--label", "hsload="+c.id, c.id); err != nil {
		return err
	}
	helper := []string{"run", "-d", "--label", "hsload=" + c.id, "--network", c.id}
	if c.otherSet != "" {
		helper = append(helper, "--cpuset-cpus", c.otherSet)
	}
	if c.pgID, err = c.docker(ctx, append(slices.Clone(helper), "--network-alias", "pg", "--shm-size", "256m", "-e", "POSTGRES_USER=hindsight",
		"-e", "POSTGRES_PASSWORD=hindsight", pgImage)...); err != nil {
		return err
	}
	tool := []string{"--init", "-v", bin + ":/bench:ro", toolImage, "/bench/hsload"}
	if c.stubID, err = c.docker(ctx, append(append(slices.Clone(helper), "--network-alias", "stub"), append(tool, "stub")...)...); err != nil {
		return err
	}
	// The servers join this container's network and process namespaces: loopback requests, and the
	// client reads their /proc and cgroup without anything added to their images.
	tool[len(tool)-1] = "sleep"
	if _, err := c.docker(ctx, append(append(slices.Clone(helper), "--name", c.id, "--cgroupns", "host", "--cap-add", "SYS_PTRACE"), append(tool, "infinity")...)...); err != nil {
		return err
	}
	for range 120 {
		if _, err = c.docker(ctx, "exec", c.pgID, "pg_isready", "-h", "127.0.0.1", "-U", "hindsight"); err == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err != nil {
		return err
	}
	pgv, err := c.sql(ctx, "postgres", "SELECT version()")
	if err != nil {
		return err
	}
	goVersion, _ := run(ctx, src, "go", "version")
	pyv, _ := c.docker(ctx, "run", "--rm", "--label", "hsload="+c.id, "--entrypoint", "python", pythonImage, "-c",
		"import importlib.metadata as m, platform; print('hindsight-api-slim', m.version('hindsight-api-slim'), 'on Python', platform.python_version())")
	c.res.Versions = map[string]string{"go_server": st.goRev, "go": strings.TrimSpace(string(goVersion)), "python_server": pyv, "postgres": pgv, "postgres_image": pgImage}
	return nil
}

func hostCPU(ctx context.Context) string {
	if runtime.GOOS == "darwin" {
		b, _ := exec.CommandContext(ctx, "sysctl", "-n", "machdep.cpu.brand_string").Output()
		return strings.TrimSpace(string(b))
	}
	b, _ := os.ReadFile("/proc/cpuinfo")
	for _, l := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == "model name" {
			return strings.TrimSpace(v)
		}
	}
	return "unknown"
}

func (c *compare) sql(ctx context.Context, db string, stmts ...string) (string, error) {
	args := []string{"exec", c.pgID, "psql", "-qAtX", "-v", "ON_ERROR_STOP=1", "-U", "hindsight", "-d", db}
	for _, s := range stmts {
		args = append(args, "-c", s)
	}
	return c.docker(ctx, args...)
}

func (c *compare) counts(ctx context.Context, db string) (map[string]int, error) {
	out, err := c.sql(ctx, db, `SELECT 'units_' || fact_type, count(*) FROM memory_units GROUP BY 1
		UNION ALL SELECT 'documents', count(*) FROM documents
		UNION ALL SELECT 'entities', count(*) FROM entities
		UNION ALL SELECT 'links', count(*) FROM memory_links
		UNION ALL SELECT 'operations_' || operation_type || '_' || status, count(*) FROM async_operations GROUP BY 1 ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	m := map[string]int{}
	for _, l := range strings.Fields(out) {
		k, v, _ := strings.Cut(l, "|")
		m[k], _ = strconv.Atoi(v)
	}
	return m, nil
}

// seed makes the template database: the Python server retains the conversations and consolidates
// them, and every later database is a file copy of one restored dump of that.
func (c *compare) seed(ctx context.Context, d *benchData) error {
	const inPg = "/tmp/bench.dump"
	if !fileExists(c.seedFile) {
		c.logf("seeding the bank with the Python server: %d sessions", len(d.seed))
		if _, err := c.sql(ctx, "postgres", "CREATE DATABASE bench"); err != nil {
			return err
		}
		s := serverSpecs[0]
		s.Extra = map[string]string{"HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION": "true"}
		p := &plan{Settle: 3, First: &d.seed[0], Phases: []phaseSpec{{Kind: "retain", Conc: 1, Reqs: d.seed[1:]}}}
		r, err := c.serve(ctx, s, p, func() error {
			for quiet := 0; quiet < 3; {
				n, err := c.sql(ctx, "bench", "SELECT count(*) FROM async_operations WHERE status IN ('pending', 'processing')")
				if err != nil {
					return err
				}
				if quiet++; n != "0" {
					quiet = 0
				}
				time.Sleep(time.Second)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if p := r.Phases[0]; p.Failed > 0 {
			return fmt.Errorf("%d retains failed: %v", p.Failed, p.Errors)
		}
		// The traces of the seeding requests are not part of the bank.
		if _, err := c.sql(ctx, "bench", "TRUNCATE llm_requests"); err != nil {
			return err
		}
		if _, err := c.docker(ctx, "exec", c.pgID, "pg_dump", "-Fc", "-U", "hindsight", "-d", "bench", "-f", inPg); err != nil {
			return err
		}
		if _, err := c.docker(ctx, "cp", c.pgID+":"+inPg, c.seedFile); err != nil {
			return err
		}
	} else if _, err := c.docker(ctx, "cp", c.seedFile, c.pgID+":"+inPg); err != nil {
		return err
	}
	if _, err := c.sql(ctx, "postgres", "DROP DATABASE IF EXISTS bench WITH (FORCE)", "CREATE DATABASE "+templateDB); err != nil {
		return err
	}
	if _, err := c.docker(ctx, "exec", c.pgID, "pg_restore", "-U", "hindsight", "--exit-on-error", "-d", templateDB, inPg); err != nil {
		return err
	}
	if _, err := c.sql(ctx, templateDB, "VACUUM ANALYZE"); err != nil {
		return err
	}
	var err error
	c.res.Seed, err = c.counts(ctx, templateDB)
	return err
}

// session runs p on one server over a fresh database: a copy of template, or an empty one.
func (c *compare) session(ctx context.Context, s serverSpec, template string, p *plan) (*serverRun, error) {
	create := "CREATE DATABASE bench"
	if template != "" {
		create += " TEMPLATE " + template
	}
	if _, err := c.sql(ctx, "postgres", "DROP DATABASE IF EXISTS bench WITH (FORCE)", create, "CHECKPOINT"); err != nil {
		return nil, err
	}
	r, err := c.serve(ctx, s, p, func() error { return nil })
	if err != nil {
		return nil, fmt.Errorf("%s: %w", s.Name, err)
	}
	if p.First != nil {
		if r.DBAfter, err = c.counts(ctx, "bench"); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// serve starts the client, then the server, collects the client's session and stops the server.
func (c *compare) serve(ctx context.Context, s serverSpec, p *plan, before func() error) (*serverRun, error) {
	p.ServerSet, p.OtherSet = c.serverSet, c.otherSet
	p.PgCgroup, p.StubCgroup = fmt.Sprintf(c.cgroup, c.pgID), fmt.Sprintf(c.cgroup, c.stubID)
	in, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	agent := exec.CommandContext(ctx, "docker", "exec", "-i", c.id, "/bench/hsload", "agent")
	var stderr bytes.Buffer
	agent.Stdin, agent.Stderr = bytes.NewReader(in), &stderr
	stdout, err := agent.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := agent.Start(); err != nil {
		return nil, err
	}
	rd := bufio.NewReader(stdout)
	if l, err := rd.ReadString('\n'); l != "ready\n" {
		_ = agent.Wait()
		return nil, fmt.Errorf("client: %w: %s", err, stderr.String())
	}
	name := c.id + "-server"
	args := []string{"run", "-d", "--name", name, "--label", "hsload=" + c.id, "--network", "container:" + c.id, "--pid", "container:" + c.id,
		"--cpus", strconv.Itoa(c.cpus), "--memory", c.memory, "--memory-swap", c.memory, "-v", filepath.Join(c.work, "bin") + ":/bench:ro"}
	if c.serverSet != "" {
		args = append(args, "--cpuset-cpus", c.serverSet)
	}
	env := maps.Clone(c.res.Env)
	maps.Copy(env, s.Extra)
	for _, k := range slices.Sorted(maps.Keys(env)) {
		args = append(args, "-e", k+"="+env[k])
	}
	defer func() { _, _ = c.docker(context.Background(), "rm", "-fv", name) }()
	if _, err := c.docker(ctx, append(args, "--entrypoint", "/bench/hsload", s.Image, "launch", s.Cmd)...); err != nil {
		_ = agent.Process.Kill()
		_ = agent.Wait()
		return nil, err
	}
	b, err := io.ReadAll(rd)
	if werr := agent.Wait(); werr != nil || err != nil {
		log, _ := c.docker(ctx, "logs", "--tail", "60", name)
		return nil, fmt.Errorf("client: %w: %s\nserver log:\n%s", errors.Join(werr, err), stderr.String(), log)
	}
	out := &serverRun{}
	if err := json.Unmarshal(b, out); err != nil {
		return nil, err
	}
	out.Server = s.Name
	if err := before(); err != nil {
		return nil, err
	}
	_, err = c.docker(ctx, "stop", "-t", "40", name)
	return out, err
}

// cpuSets splits the CPUs into the server's and the others'. The server gets whole cores where that
// is possible, so that no other container runs on the second thread of its core.
func cpuSets(siblings string, cpus, ncpu int) (server, others string) {
	var set []string
	if lo, hi, ok := strings.Cut(siblings, "-"); ok {
		a, _ := strconv.Atoi(lo)
		b, _ := strconv.Atoi(hi)
		for ; a <= b; a++ {
			set = append(set, strconv.Itoa(a))
		}
	} else {
		set = strings.Split(siblings, ",")
	}
	if len(set) != cpus {
		set = nil
	}
	var rest []string
	for i := range ncpu {
		switch s := strconv.Itoa(i); {
		case slices.Contains(set, s):
		case len(set) < cpus:
			set = append(set, s)
		default:
			rest = append(rest, s)
		}
	}
	return strings.Join(set, ","), strings.Join(rest, ",")
}

func overlaps(rounds []*serverRun) []overlap {
	var out []overlap
	pair := func(a, b *serverRun, an, bn string) {
		for i, p := range a.Phases {
			q := b.Phases[i]
			if len(p.Answers) == 0 {
				continue
			}
			o := overlap{A: an, B: bn, Kind: p.Kind, Conc: p.Conc, N: len(p.Answers)}
			for j := range p.Answers {
				if p.Answers[j] == q.Answers[j] {
					o.Identical++
				}
			}
			for j := range p.Results {
				x, y := p.Results[j], q.Results[j]
				v, common, same := jaccard(x, y)
				if j == 0 || v < o.Worst {
					o.Worst = v
				}
				o.Jaccard += v / float64(o.N)
				o.Common, o.SameScore = o.Common+common, o.SameScore+same
				v, _, _ = jaccard(x[:min(10, len(x))], y[:min(10, len(y))])
				o.Top10 += v / float64(o.N)
			}
			o.Jaccard, o.Worst, o.Top10 = round3(o.Jaccard), round3(o.Worst), round3(o.Top10)
			out = append(out, o)
		}
	}
	var prev *serverRun
	for _, r := range rounds {
		if r.Server != "python" {
			continue
		}
		for _, s := range rounds {
			if s.Round == r.Round && s != r {
				pair(r, s, fmt.Sprintf("python #%d", r.Round), fmt.Sprintf("%s #%d", s.Server, s.Round))
			}
		}
		if prev != nil {
			pair(prev, r, fmt.Sprintf("python #%d", prev.Round), fmt.Sprintf("python #%d", r.Round))
		}
		prev = r
	}
	for _, r := range rounds {
		for _, p := range r.Phases {
			p.Results = nil
		}
	}
	return out
}

// jaccard is the share of the memories of a and b that are in both, how many those are, and how many
// of them have the same semantic and keyword score.
func jaccard(a, b []result) (v float64, common, sameScore int) {
	in := map[string]string{}
	for _, x := range a {
		in[x.ID] = x.Scores
	}
	for _, x := range b {
		if s, ok := in[x.ID]; ok {
			common++
			if s == x.Scores {
				sameScore++
			}
		}
	}
	if len(a)+len(b) == 0 {
		return 1, 0, 0
	}
	return float64(common) / float64(len(a)+len(b)-common), common, sameScore
}

func (c *compare) disk(ctx context.Context) error {
	c.res.Disk, c.res.DiskNotes = map[string]int64{}, map[string]string{}
	st, err := os.Stat(filepath.Join(c.work, "image", "linux", c.arch, "hindsight-api"))
	if err != nil {
		return err
	}
	c.res.Disk["go_binary"] = st.Size()
	du, err := c.docker(ctx, "run", "--rm", "--label", "hsload="+c.id, "--entrypoint", "du", pythonImage, "-sb", "/venv")
	if err != nil {
		return err
	}
	c.res.Disk["python_venv"], _ = strconv.ParseInt(strings.Fields(du)[0], 10, 64)
	for name, ref := range map[string]string{"python_published_slim": publishedPy, "python_published_full": publishedFull, "go_published": publishedGo} {
		size, digest, err := c.compressed(ctx, ref)
		if err != nil {
			return err
		}
		c.res.Disk[name+"_image_compressed"], c.res.DiskNotes[name] = size, ref+"@"+digest
		if ref == publishedFull {
			continue // 'compressed' is enough for an image that size
		}
		if _, err := c.docker(ctx, "pull", "-q", ref); err != nil {
			return err
		}
		if c.res.Disk[name+"_image_files"], err = c.files(ctx, ref); err != nil {
			return err
		}
	}
	for name, ref := range map[string]string{"python_measured": pythonImage, "go_measured": goImage} {
		if c.res.Disk[name+"_image_files"], err = c.files(ctx, ref); err != nil {
			return err
		}
	}
	return nil
}

// compressed is the sum of an image's layers as its registry lists them.
func (c *compare) compressed(ctx context.Context, ref string) (int64, string, error) {
	var index struct {
		Manifests []struct {
			Digest   string
			Platform struct{ Architecture string }
		}
	}
	var manifest struct{ Layers []struct{ Size int64 } }
	inspect := func(ref string, v any) error {
		b, err := exec.CommandContext(ctx, "docker", "buildx", "imagetools", "inspect", "--raw", ref).Output()
		if err != nil {
			return fmt.Errorf("inspect %s: %w", ref, err)
		}
		return json.Unmarshal(b, v)
	}
	if err := inspect(ref, &index); err != nil {
		return 0, "", err
	}
	for _, m := range index.Manifests {
		if m.Platform.Architecture != c.arch {
			continue
		}
		repo := ref[:strings.LastIndex(ref, ":")]
		if err := inspect(repo+"@"+m.Digest, &manifest); err != nil {
			return 0, "", err
		}
		var n int64
		for _, l := range manifest.Layers {
			n += l.Size
		}
		return n, m.Digest, nil
	}
	return 0, "", fmt.Errorf("%s: no linux/%s image", ref, c.arch)
}

// files is the size of an image's filesystem, as a tar stream.
func (c *compare) files(ctx context.Context, ref string) (int64, error) {
	id, err := c.docker(ctx, "create", "--label", "hsload="+c.id, ref, "none")
	if err != nil {
		return 0, err
	}
	cmd := exec.CommandContext(ctx, "docker", "export", id)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	n, err := io.Copy(io.Discard, out)
	return n, errors.Join(err, cmd.Wait())
}

func (c *compare) write() error {
	b, err := json.Marshal(c.res)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(c.out, "raw.json"), append(b, '\n'), 0o644); err != nil {
		return err
	}
	md := tables(&c.res)
	fmt.Print("\n", md)
	c.logf("wrote %s", c.out)
	return os.WriteFile(filepath.Join(c.out, "tables.md"), []byte(md), 0o644)
}

func brief(r *serverRun) string {
	var b strings.Builder
	for _, p := range r.Phases {
		if p.Conc == 1 {
			fmt.Fprintf(&b, "%s %.1f ms  ", p.Kind, quantile(p.MS, 0.5))
		}
	}
	return b.String()
}
