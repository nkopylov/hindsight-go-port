package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/dump"
	"github.com/nkopylov/hindsight-go-port/internal/harness/invariants"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
	"github.com/nkopylov/hindsight-go-port/internal/harness/scenario"
	"github.com/nkopylov/hindsight-go-port/internal/retain/drivertest"
)

// drive: the engine driver (plan P2.21b). A steps file of engine operations runs on side A and
// (optionally) side B, each a driver process (Python: tools/pyoracle/drivers/retain.py; Go: this
// binary's drive-go) on its own Postgres under the harness clock and the hsreplay proxy; the
// sides are compared like scenario runs (dumps, proxy request multisets) plus step results and
// per-step SQL texts.

const driveKind = "drive"

type driveFlags struct {
	runFlags
	a, b, steps string
	stepTimeout time.Duration
	sqlCompare  bool
}

func driveCmd(args []string) error {
	fs := flag.NewFlagSet("drive", flag.ExitOnError)
	var f driveFlags
	fs.StringVar(&f.a, "a", "python", "side A: python | go")
	fs.StringVar(&f.b, "b", "", "side B: python | go (empty: side A only)")
	fs.StringVar(&f.steps, "steps", "", "steps file (testdata/drive/**/*.json), required")
	fs.StringVar(&f.profile, "profile", "exact-retain-mock", "env profile in harness/profiles")
	fs.StringVar(&f.out, "out", "", "output directory, recreated (default runs/drive/<steps name>)")
	fs.StringVar(&f.mode, "mode", "", "side A proxy mode: record | replay | replay-or-record (default: record for a MockLLM or fake-upstream profile, else replay); side B replays what A used, recording on a loopback upstream only what A never asked")
	fs.StringVar(&f.recordings, "recordings", "", "fixture root (default: <out>/fixtures for a MockLLM or fake-upstream profile, else recordings)")
	fs.StringVar(&f.corpus, "corpus", "drive", "fixture corpus under the root")
	fs.StringVar(&f.upstream, "upstream", "", "upstream for record modes: fake | devstub | an OpenAI-compatible base URL (default as hsrun run)")
	fs.StringVar(&f.keyEnv, "upstream-key-env", "OPENROUTER_API_KEY", "env var with the upstream API key")
	budget, _ := strconv.ParseFloat(os.Getenv("HSRUN_BUDGET_USD"), 64)
	fs.Float64Var(&f.budgetUSD, "budget-usd", budget, "record modes against a paid upstream: spend cap in USD")
	fs.StringVar(&f.budgetLedger, "budget-ledger", replay.DefaultLedgerPath(), "spend ledger shared by all paid runs")
	fs.DurationVar(&f.delay, "llm-reply-delay", 150*time.Millisecond, "hsreplay chat reply delay (H-4)")
	fs.StringVar(&f.locale, "pg-locale", "en_US.UTF-8", "initdb locale")
	fs.DurationVar(&f.stepTimeout, "step-timeout", 30*time.Minute, "limit of one driver step (monotonic clock)")
	fs.BoolVar(&f.sqlCompare, "compare-sql", true, "compare the per-step multisets of SQL texts (profiles with HSRUN_SQL_LOG=all)")
	_ = fs.Parse(args)
	if f.steps == "" {
		return errors.New("drive: --steps is required")
	}
	kinds := []string{f.a}
	if f.b != "" {
		kinds = append(kinds, f.b)
	}
	for _, k := range kinds {
		if err := checkKind(k); err != nil {
			return err
		}
	}
	file, err := drivertest.Load(f.steps)
	if err != nil {
		return err
	}
	tl, errs := findTools()
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if f.out == "" {
		f.out = filepath.Join(tl.Root, "runs", "drive", file.Name)
	}
	s := &session{flags: f.runFlags, tools: tl}
	s.flags.server = kindPython
	if s.profile, err = proc.LoadProfile(filepath.Join(tl.Root, "harness", "profiles"), f.profile); err != nil {
		return err
	}
	if s.profile.Meta("CLOCK") != "file" {
		return fmt.Errorf("profile %s: drive needs HSRUN_CLOCK=file", f.profile)
	}
	s.mock = s.profile.Vals["HINDSIGHT_API_LLM_PROVIDER"] == "mock"
	if s.flags.upstream == "" {
		s.flags.upstream = s.profile.Meta("UPSTREAM")
	}
	s.fakeUp = s.flags.upstream == "fake"
	s.sqlLog = s.profile.Meta("SQL_LOG") == "all"
	if n, err := strconv.ParseInt(s.profile.Vals["HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS"], 10, 64); err == nil && n >= 1_000_000_000 {
		s.lazyIdx = true
	}
	if s.schema = s.profile.Vals["HINDSIGHT_API_DATABASE_SCHEMA"]; s.schema == "" {
		s.schema = "public"
	}
	if s.outDir, err = filepath.Abs(f.out); err != nil {
		return err
	}
	mode := f.mode
	if mode == "" {
		mode = string(replay.ModeReplay)
		if s.mock || s.fakeUp {
			mode = string(replay.ModeRecord)
		}
	}
	if s.mode, err = replay.ParseMode(mode); err != nil {
		return err
	}
	root := f.recordings
	if root == "" {
		root = filepath.Join(tl.Root, "recordings")
		if s.mock || s.fakeUp {
			root = filepath.Join(s.outDir, "fixtures")
		}
	}
	s.store = replay.Store{Root: root, Corpus: f.corpus}
	if s.dumpCfg, err = dump.LoadConfig(filepath.Join(tl.Root, "harness", "dump", "tables.yaml")); err != nil {
		return err
	}
	if s.suite, err = invariants.LoadSuite(filepath.Join(tl.Root, "harness", "sql")); err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	defer s.close()
	if err := s.prepare(ctx); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	sum := &scenario.Summary{}
	var dirs []string
	for i, kind := range kinds {
		m := s.mode
		if i > 0 && s.mode != replay.ModeReplay {
			m = replay.ModeReplay
			if s.mock || s.fakeUp {
				m = replay.ModeReplayOrRecord
			}
		}
		dir := filepath.Join(s.outDir, fmt.Sprintf("%c-%s", 'a'+i, kind))
		d := &driveSide{s: s, f: &f, file: file, kind: kind, dir: dir, mode: m, self: self}
		rf := d.run(ctx)
		dirs = append(dirs, dir)
		sum.Runs = append(sum.Runs, dir)
		sum.Misses += rf.Misses
		if rf.Error != "" {
			sum.Errors = append(sum.Errors, dir+": "+rf.Error)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if len(dirs) == 2 {
		p, err := compareDrive(dirs[0], dirs[1], s.dumpCfg, f.sqlCompare)
		if err != nil {
			return err
		}
		sum.Pairs = append(sum.Pairs, p)
		sum.Identical = len(sum.Errors) == 0 && sum.Misses == 0 && p.Identical
	}
	printStatuses(dirs)
	return finish(s.outDir, sum)
}

// driveSide is one side of a drive run.
type driveSide struct {
	s    *session
	f    *driveFlags
	file *drivertest.File
	kind string
	dir  string
	mode replay.Mode
	self string

	proxy   *replay.Proxy
	db      *pgx.Conn
	pg      *pgctl.Server
	clock   string
	t0      time.Time
	drv     *proc.Process
	in      *os.File
	lines   chan []byte
	vars    map[string]any
	pending []*driveResult
}

// driveResult is steps/<name>/result.json.
type driveResult struct {
	name       string
	Op         string          `json:"op"`
	Status     string          `json:"status"`
	Expect     string          `json:"expect,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
	ErrorClass string          `json:"error_class,omitempty"`
	ErrorMsg   string          `json:"error_msg,omitempty"`
	Normalized any             `json:"normalized_result,omitempty"`
}

func (d *driveSide) run(ctx context.Context) *scenario.RunFile {
	rf := &scenario.RunFile{Profile: d.f.profile, Server: d.kind, Mode: string(d.mode)}
	rf.Scenario, rf.Corpus = d.file.Name, d.s.store.Corpus
	fmt.Printf("== %s (%s, %s, %s)\n", d.dir, d.file.Name, d.kind, d.mode)
	res, err := d.runInner(ctx)
	if res != nil {
		rf.Result = *res
	}
	if d.proxy != nil {
		st := d.proxy.Stats()
		rf.Proxy = &st
		rf.Misses = len(d.proxy.Misses())
		err = errors.Join(err, d.proxy.Close())
	}
	if err != nil {
		rf.Error = err.Error()
		fmt.Printf("   FAILED: %v\n", err)
	}
	if err := os.RemoveAll(filepath.Join(d.dir, "pgdata")); err != nil {
		rf.Error = errors.Join(errors.New(rf.Error), err).Error()
	}
	if err := writeFile(filepath.Join(d.dir, "run.json"), rf); err != nil {
		rf.Error = errors.Join(errors.New(rf.Error), err).Error()
	}
	return rf
}

func (d *driveSide) runInner(ctx context.Context) (res *scenario.Result, err error) {
	t0s := d.file.T0
	if t0s == "" {
		t0s = scenario.DefaultT0
	}
	if d.t0, err = clock.Parse(t0s); err != nil {
		return nil, fmt.Errorf("t0: %w", err)
	}
	res = &scenario.Result{Scenario: d.file.Name, Corpus: d.s.store.Corpus, T0: clock.Format(d.t0)}
	if err := os.MkdirAll(filepath.Join(d.dir, "steps"), 0o755); err != nil {
		return res, err
	}
	d.proxy, err = replay.New(replay.Options{Store: d.s.store, Mode: d.mode, Upstream: d.s.upstream, RunDir: d.dir,
		ReplyDelay: d.f.delay, DenyChat: d.s.mock})
	if err != nil {
		return res, err
	}
	if err := d.proxy.StartSession(d.file.SessionName(), d.mode); err != nil {
		return res, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return res, err
	}
	hs := &http.Server{Handler: d.proxy.Handler()}
	go func() { _ = hs.Serve(ln) }()
	defer func() { _ = hs.Close() }()

	d.clock = filepath.Join(d.dir, "clock.txt")
	if err := clock.WriteFile(d.clock, d.t0); err != nil {
		return res, err
	}
	pre := &proc.Preload{Lib: d.s.tools.Faketime, Shim: d.s.tools.Shim, ClockFile: d.clock}
	pgPort, err := pgctl.FreePort()
	if err != nil {
		return res, err
	}
	pgCfg := pgctl.Config{BinDir: d.s.tools.PGBin, DataDir: filepath.Join(d.dir, "pgdata"),
		ConfFile: filepath.Join(d.s.tools.Root, "harness", "pg", "postgresql.exact.conf"),
		Port:     pgPort, Locale: d.f.locale, LogPath: filepath.Join(d.dir, "postgres.log"), Preload: pre}
	if d.s.sqlLog {
		pgCfg.Settings = scenario.SQLLogSettings(d.dir)
	}
	if err := pgctl.Initdb(ctx, pgCfg); err != nil {
		return res, err
	}
	if d.pg, err = pgctl.Start(ctx, pgCfg); err != nil {
		return res, err
	}
	defer func() { _ = d.pg.Stop() }()
	if d.db, err = pgx.Connect(ctx, d.pg.DatabaseURL()+"?application_name="+scenario.HarnessAppName); err != nil {
		return res, err
	}
	defer func() { _ = d.db.Close(context.Background()) }()

	if err := d.announce(ctx, scenario.StepBoot); err != nil {
		return res, err
	}
	d.proxy.ServerStart()
	if err := d.startDriver(ctx, "http://"+ln.Addr().String(), pre); err != nil {
		return res, err
	}
	defer func() { err = errors.Join(err, d.stopDriver()) }()
	if err := d.announce(ctx, scenario.StepBoot); err != nil {
		return res, err
	}
	d.vars = map[string]any{}
	for _, st := range d.file.Steps {
		sr := &scenario.StepResult{Name: st.Name, Kind: driveKind, Endpoint: st.Op}
		res.Steps = append(res.Steps, sr)
		if err := d.announce(ctx, st.Name); err != nil {
			return res, err
		}
		fmt.Printf("   %s: %s\n", st.Name, st.Op)
		if err := os.MkdirAll(filepath.Join(d.dir, "steps", st.Name), 0o755); err != nil {
			return res, err
		}
		if err := d.step(ctx, st, sr); err != nil {
			return res, fmt.Errorf("step %s: %w", st.Name, err)
		}
	}
	if err := d.announce(ctx, scenario.StepFinal); err != nil {
		return res, err
	}
	res.FinalDump = "final-dump"
	if err := d.flush(ctx, filepath.Join(d.dir, res.FinalDump)); err != nil {
		return res, err
	}
	if err := d.stopDriver(); err != nil {
		return res, err
	}
	if d.s.sqlLog {
		return res, writeSQLLog(ctx, d.db, d.dir, d.s.schema)
	}
	return res, nil
}

func (d *driveSide) announce(ctx context.Context, step string) error {
	d.proxy.SetStep(step)
	if !d.s.sqlLog {
		return nil
	}
	if _, err := d.db.Exec(ctx, scenario.StepMarkerSQL(step)); err != nil {
		return fmt.Errorf("sql step marker: %w", err)
	}
	return nil
}

func (d *driveSide) startDriver(ctx context.Context, proxyURL string, pre *proc.Preload) error {
	port, err := pgctl.FreePort()
	if err != nil {
		return err
	}
	cache, err := d.s.tools.flashrankCache()
	if err != nil {
		return err
	}
	env, err := d.s.profile.Expand(map[string]string{
		"HSRUN_PORT": strconv.Itoa(port), "HSRUN_DATABASE_URL": d.pg.DatabaseURL(), "HSRUN_PROXY_URL": proxyURL,
		"HSRUN_FLASHRANK_CACHE": cache,
	})
	if err != nil {
		return err
	}
	env = slices.DeleteFunc(applyOverrides(env, d.file.Env), func(kv string) bool {
		k, v, _ := strings.Cut(kv, "=")
		_, overridden := d.file.Env[k]
		return overridden && v == ""
	})
	work := filepath.Join(d.dir, d.kind+"-cwd")
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(work, ".env"), nil, 0o644); err != nil {
		return err
	}
	spec := proc.Spec{Name: "driver-" + d.kind, Env: append(baseEnv(), env...), Dir: work,
		LogPath: filepath.Join(d.dir, "driver-"+d.kind+".log")}
	switch d.kind {
	case kindPython:
		spec.Path, spec.Preload = d.s.tools.RefPy, pre
		// -s -P rather than -I: -I also ignores the profile's PYTHONHASHSEED (RP-1).
		spec.Args = []string{"-s", "-P", filepath.Join(d.s.tools.Root, "tools", "pyoracle", "drivers", "retain.py")}
	case kindGo:
		spec.Path, spec.Args = d.self, []string{"drive-go"}
		spec.Env = append(spec.Env, clock.EnvFile+"="+d.clock, "TZ=UTC")
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return err
	}
	spec.Stdin, spec.Stdout = inR, outW
	d.drv, err = proc.Start(spec)
	_ = inR.Close()
	_ = outW.Close()
	if err != nil {
		_ = inW.Close()
		_ = outR.Close()
		return err
	}
	d.in = inW
	d.lines = make(chan []byte)
	go func() {
		defer close(d.lines)
		defer func() { _ = outR.Close() }()
		br := bufio.NewReaderSize(outR, 1<<20)
		for {
			line, err := br.ReadBytes('\n')
			if len(line) > 0 {
				d.lines <- line
			}
			if err != nil {
				return
			}
		}
	}()
	line, err := d.recv(ctx, 10*time.Minute)
	if err != nil {
		return fmt.Errorf("driver start: %w", err)
	}
	var rd drivertest.Ready
	if err := json.Unmarshal(line, &rd); err != nil {
		return fmt.Errorf("driver start: %w: %q", err, line)
	}
	if !rd.Ready {
		return fmt.Errorf("driver start: %s (see %s)", rd.Error, spec.LogPath)
	}
	return nil
}

func (d *driveSide) recv(ctx context.Context, timeout time.Duration) ([]byte, error) {
	select {
	case line, ok := <-d.lines:
		if !ok {
			<-d.drv.Done()
			return nil, fmt.Errorf("driver closed its output: %v (see %s)", d.drv.ExitErr(), filepath.Join(d.dir, "driver-"+d.kind+".log"))
		}
		return line, nil
	case <-time.After(timeout):
		return nil, fmt.Errorf("no driver answer within %s", timeout)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (d *driveSide) call(ctx context.Context, req *drivertest.Request) (*drivertest.Response, error) {
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if _, err := d.in.Write(append(b, '\n')); err != nil {
		return nil, fmt.Errorf("driver input: %w", err)
	}
	line, err := d.recv(ctx, d.f.stepTimeout)
	if err != nil {
		return nil, err
	}
	var resp drivertest.Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, fmt.Errorf("driver answer %q: %w", line, err)
	}
	return &resp, nil
}

func (d *driveSide) stopDriver() error {
	if d.drv == nil {
		return nil
	}
	_ = d.in.Close()
	var err error
	select {
	case <-d.drv.Done():
		if e := d.drv.ExitErr(); e != nil && !strings.HasSuffix(e.Error(), " exited") {
			err = e
		}
	case <-time.After(60 * time.Second):
		err = errors.Join(errors.New("driver did not exit after its input closed"), d.drv.Stop(syscall.SIGTERM, 10*time.Second))
	}
	d.drv = nil
	return err
}

func (d *driveSide) step(ctx context.Context, st *drivertest.Step, sr *scenario.StepResult) error {
	switch st.Op {
	case drivertest.OpAdvanceClock:
		return d.advance(ctx, st)
	case drivertest.OpSQL:
		q, _ := st.Args["sql"].(string)
		if q == "" {
			return errors.New("sql: args.sql is empty")
		}
		_, err := d.db.Exec(ctx, q)
		return err
	case drivertest.OpDump:
		sr.Dump = filepath.Join("steps", st.Name, "dump")
		return d.flush(ctx, filepath.Join(d.dir, sr.Dump))
	case drivertest.OpInvariants:
		return d.invariants(ctx, st)
	}
	req, subErr := d.request(st)
	var resp *drivertest.Response
	if subErr != nil {
		resp = &drivertest.Response{Status: drivertest.StatusError, ErrorClass: "DriveMissingVariable", ErrorMsg: subErr.Error()}
	} else {
		var err error
		if resp, err = d.call(ctx, req); err != nil {
			return err
		}
	}
	sr.Status = map[string]int{drivertest.StatusOK: 200, drivertest.StatusError: 500, drivertest.StatusNotImplemented: 501}[resp.Status]
	r := &driveResult{name: st.Name, Op: st.Op, Status: resp.Status, Expect: st.Expect, Result: resp.Result, ErrorClass: resp.ErrorClass, ErrorMsg: resp.ErrorMsg}
	d.pending = append(d.pending, r)
	if err := writeFile(filepath.Join(d.dir, "steps", st.Name, "result.json"), r); err != nil {
		return err
	}
	fmt.Printf("     %s %s\n", resp.Status, resp.ErrorClass)
	want := st.Expect
	if want == "" {
		want = drivertest.StatusOK
	}
	if d.kind == kindPython && resp.Status != want {
		return fmt.Errorf("reference answered %s, the steps file expects %s: %s %s", resp.Status, want, resp.ErrorClass, resp.ErrorMsg)
	}
	if resp.Status == drivertest.StatusOK && len(st.Capture) > 0 {
		var v any
		dec := json.NewDecoder(strings.NewReader(string(resp.Result)))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			return err
		}
		for name, path := range st.Capture {
			x, err := drivertest.Extract(v, path)
			if err != nil {
				return fmt.Errorf("capture %s: %w", name, err)
			}
			d.vars[name] = x
		}
	}
	if st.Dump {
		sr.Dump = filepath.Join("steps", st.Name, "dump")
		return d.flush(ctx, filepath.Join(d.dir, sr.Dump))
	}
	return nil
}

// request substitutes the captured variables; a variable an earlier failed step did not capture is
// the step's own error, so the run goes on.
func (d *driveSide) request(st *drivertest.Step) (*drivertest.Request, error) {
	req := &drivertest.Request{Step: st.Name, Op: st.Op, Tx: st.Tx}
	if st.Args != nil {
		a, err := drivertest.Substitute(st.Args, d.vars)
		if err != nil {
			return nil, err
		}
		req.Args = a.(map[string]any)
	}
	for _, c := range st.Calls {
		a, err := drivertest.Substitute(c.Args, d.vars)
		if err != nil {
			return nil, err
		}
		am, _ := a.(map[string]any)
		req.Calls = append(req.Calls, drivertest.Call{Op: c.Op, Args: am})
	}
	return req, nil
}

func (d *driveSide) advance(ctx context.Context, st *drivertest.Step) error {
	ck, err := clock.NewFile(d.clock)
	if err != nil {
		return err
	}
	cur, err := ck.Read()
	if err != nil {
		return err
	}
	next := cur
	if by, _ := st.Args["by"].(string); by != "" {
		dur, err := scenario.ParseDuration(by)
		if err != nil {
			return err
		}
		next = cur.Add(dur)
	} else if to, _ := st.Args["to"].(string); to != "" {
		if next, err = clock.Parse(to); err != nil {
			return err
		}
	}
	if !next.After(cur) {
		return fmt.Errorf("clock would not move forward: %s -> %s", clock.Format(cur), clock.Format(next))
	}
	fmt.Printf("     clock -> %s\n", clock.Format(next))
	if err := clock.WriteFile(d.clock, next); err != nil {
		return err
	}
	if err := d.pg.VerifyClock(ctx, d.clock); err != nil {
		return err
	}
	start := clock.MonoNow()
	for {
		resp, err := d.call(ctx, &drivertest.Request{Step: st.Name, Op: drivertest.OpClockNow})
		if err != nil {
			return err
		}
		var s string
		if resp.Status == drivertest.StatusOK && json.Unmarshal(resp.Result, &s) == nil {
			if t, err := time.Parse(time.RFC3339Nano, s); err == nil && t.Truncate(time.Second).Equal(next.Truncate(time.Second)) {
				return nil
			}
		}
		if clock.Since(start) > 5*time.Second {
			return fmt.Errorf("driver clock %q (%s) did not reach %s", s, resp.Status, clock.Format(next))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// invariants runs harness/sql/invariants after quiescence (G2.5); a failed invariant fails the side.
func (d *driveSide) invariants(ctx context.Context, st *drivertest.Step) error {
	now, err := clock.NewFile(d.clock)
	if err != nil {
		return err
	}
	t, err := now.Read()
	if err != nil {
		return err
	}
	rep, err := invariants.Run(ctx, d.db, d.s.suite, invariants.Options{Phase: invariants.PhaseAfterQuiescence, Now: t,
		Schemas: []string{d.s.schema}, LazyVectorIndexes: d.s.lazyIdx})
	if err != nil {
		return err
	}
	if err := writeFile(filepath.Join(d.dir, "steps", st.Name, "invariants.json"), rep); err != nil {
		return err
	}
	for _, r := range rep.Results {
		if r.Status() == "FAIL" {
			var b strings.Builder
			_ = rep.WriteText(&b)
			return fmt.Errorf("invariants violated:\n%s", b.String())
		}
	}
	fmt.Printf("     invariants: %d checked, none failed\n", len(rep.Results))
	return nil
}

// flush dumps the database (into dir) and normalises the pending step results with its label map.
func (d *driveSide) flush(ctx context.Context, dir string) error {
	res, err := dump.Dump(ctx, d.db, dump.Options{Schema: d.s.schema, T0: d.t0, Config: d.s.dumpCfg})
	if err != nil {
		return fmt.Errorf("dump: %w", err)
	}
	for name, p := range res.Policies {
		if p == dump.DrainedEmpty {
			res.Policies[name] = dump.Exact
		}
	}
	if err := res.Write(dir); err != nil {
		return err
	}
	for _, r := range d.pending {
		if len(r.Result) > 0 {
			if r.Normalized, err = dump.NormalizeResponse(r.Result, res.Labels, d.t0, d.s.dumpCfg); err != nil {
				return err
			}
		}
		if err := writeFile(filepath.Join(d.dir, "steps", r.name, "result.json"), r); err != nil {
			return err
		}
	}
	d.pending = nil
	return nil
}

// compareDrive is scenario.Compare plus the step results and the per-step SQL texts.
func compareDrive(a, b string, cfg *dump.Config, sqlCompare bool) (*scenario.PairReport, error) {
	rep, err := scenario.Compare(a, b, cfg)
	if err != nil {
		return nil, err
	}
	ra, err := scenario.LoadRun(a)
	if err != nil {
		return nil, err
	}
	add := func(step, what string, lines ...string) {
		if len(lines) > 0 {
			rep.Diffs = append(rep.Diffs, scenario.Diff{Step: step, What: what, Lines: lines})
		}
	}
	for _, st := range ra.Steps {
		if st.Kind != driveKind {
			continue
		}
		xa, erra := loadDriveResult(a, st.Name)
		xb, errb := loadDriveResult(b, st.Name)
		if erra != nil || errb != nil {
			if !errors.Is(erra, os.ErrNotExist) || !errors.Is(errb, os.ErrNotExist) {
				add(st.Name, "result", fmt.Sprintf("result missing: %v / %v", erra, errb))
			}
			continue
		}
		for _, x := range []struct {
			dir string
			r   *driveResult
		}{{a, xa}, {b, xb}} {
			if x.r.Status == drivertest.StatusNotImplemented && x.r.Expect != drivertest.StatusNotImplemented {
				add(st.Name, drivertest.StatusNotImplemented, fmt.Sprintf("%s: %s", filepath.Base(x.dir), x.r.ErrorMsg))
			}
		}
		if xa.Status == drivertest.StatusNotImplemented || xb.Status == drivertest.StatusNotImplemented {
			continue
		}
		if xa.Status != xb.Status {
			add(st.Name, "status", fmt.Sprintf("%s %s %s vs %s %s %s", xa.Status, xa.ErrorClass, xa.ErrorMsg, xb.Status, xb.ErrorClass, xb.ErrorMsg))
			continue
		}
		if xa.ErrorClass != xb.ErrorClass {
			add(st.Name, "status", fmt.Sprintf("error class %s vs %s", xa.ErrorClass, xb.ErrorClass))
		}
		add(st.Name, "result", dump.CompareResponses("DRIVE "+st.Endpoint, xa.Normalized, xb.Normalized, cfg)...)
	}
	if sqlCompare {
		ma, oka, err := sqlMultisets(a)
		if err != nil {
			return nil, err
		}
		mb, okb, err := sqlMultisets(b)
		if err != nil {
			return nil, err
		}
		if oka && okb {
			for _, step := range unionKeys(ma, mb) {
				var lines []string
				for _, q := range unionKeys(ma[step], mb[step]) {
					if !sqlCountsEqual(q, ma[step][q], mb[step][q]) {
						lines = append(lines, fmt.Sprintf("%d vs %d: %s", ma[step][q], mb[step][q], q))
					}
				}
				add(step, "sql", lines...)
			}
		}
	}
	rep.Identical = len(rep.Diffs) == 0
	return rep, nil
}

func loadDriveResult(dir, step string) (*driveResult, error) {
	b, err := os.ReadFile(filepath.Join(dir, "steps", step, "result.json"))
	if err != nil {
		return nil, err
	}
	var r driveResult
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	return &r, dec.Decode(&r)
}

// sqlMultisets reads sql.jsonl: step -> SQL text -> count, without the statements whose number
// depends on connection reuse rather than on the step (driver-independent noise).
func sqlMultisets(dir string) (map[string]map[string]int, bool, error) {
	f, err := os.Open(filepath.Join(dir, scenario.SQLFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	out := map[string]map[string]int{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<28)
	for sc.Scan() {
		var s scenario.SQLStatement
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			return nil, false, err
		}
		if s.Step == scenario.StepBoot || sqlNoise(s.SQL) {
			continue
		}
		if out[s.Step] == nil {
			out[s.Step] = map[string]int{}
		}
		out[s.Step][sqlCanon(s.SQL)]++
	}
	return out, true, sc.Err()
}

// sqlCanon writes transaction control the same way for asyncpg ("BEGIN;", "SAVEPOINT
// __asyncpg_savepoint_1__") and pgx ("begin", "savepoint sp_1"): savepoint names are dropped.
func sqlCanon(q string) string {
	u := strings.ToUpper(strings.TrimSuffix(strings.TrimSpace(q), ";"))
	for _, w := range []string{"BEGIN", "COMMIT", "ROLLBACK"} {
		if u == w {
			return u
		}
	}
	for _, w := range []string{"SAVEPOINT ", "RELEASE SAVEPOINT ", "ROLLBACK TO SAVEPOINT "} {
		if strings.HasPrefix(u, w) {
			return strings.TrimSpace(w)
		}
	}
	return q
}

var llmRequestsInsert = regexp.MustCompile(`(?i)^\s*INSERT\s+INTO\s+(?:\S+\.)?"?llm_requests"?\s`)

// sqlCountsEqual compares how often a step ran a statement. The llm_requests insert runs once per
// trace row, and the dump's sum_rows policy (P2-DV-2) owns the row count, so only its presence counts.
func sqlCountsEqual(q string, a, b int) bool {
	if a == b {
		return true
	}
	return a > 0 && b > 0 && llmRequestsInsert.MatchString(q)
}

func sqlNoise(q string) bool {
	if strings.Contains(q, "set_config(") || strings.TrimSpace(q) == "-- ping" {
		return true
	}
	u := strings.ToUpper(q)
	for _, p := range []string{"SET ", "RESET ", "SELECT SET_CONFIG(", "SHOW ", "DISCARD ", "CLOSE ALL", "UNLISTEN ", "SELECT PG_ADVISORY_UNLOCK_ALL"} {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	return strings.Contains(q, "pg_catalog.pg_type") || strings.Contains(q, "FROM pg_type")
}

func unionKeys[V any](a, b map[string]V) []string {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	out := make([]string, 0, len(keys))
	for k := range keys {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// printStatuses writes one line per driver step: the status on each side.
func printStatuses(dirs []string) {
	runs := make([]*scenario.RunFile, len(dirs))
	for i, d := range dirs {
		runs[i], _ = scenario.LoadRun(d)
	}
	if len(runs) == 0 || runs[0] == nil {
		return
	}
	fmt.Println("step statuses:")
	for _, st := range runs[0].Steps {
		if st.Kind != driveKind {
			continue
		}
		line := fmt.Sprintf("  %-28s %-48s", st.Name, st.Endpoint)
		for _, d := range dirs {
			s := "-"
			if r, err := loadDriveResult(d, st.Name); err == nil {
				s = r.Status
			}
			line += fmt.Sprintf(" %-16s", s)
		}
		fmt.Println(line)
	}
}

// driveGoCmd is the Go driver process hsrun drive starts (stdin/stdout protocol).
func driveGoCmd(_ []string) error {
	ctx, stop := signalContext()
	defer stop()
	return drivertest.Serve(ctx, os.Environ(), os.Stdin, os.Stdout)
}
