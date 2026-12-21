package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/dump"
	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
	"github.com/nkopylov/hindsight-go-port/internal/harness/invariants"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
	"github.com/nkopylov/hindsight-go-port/internal/harness/scenario"
)

// run, repeat and compare: scenario runs on the harness clock and their comparison (plan P0.8).

type runFlags struct {
	profile, server, scenarios, out, mode, recordings, corpus, upstream, keyEnv, replyOrder, locale string
	hashSeed, permuteInsert, budgetLedger, queries, reverseUnordered, goBin, frontBin, seed         string
	hybridClaim                                                                                     string
	delay, timeout                                                                                  time.Duration
	budgetUSD                                                                                       float64
	dropPGData, invEachStep, hybridPyWorker, normalizeTimes, onlyEventDate, observationOrder        bool
}

func (f *runFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.profile, "profile", "exact-mock", "env profile in harness/profiles")
	fs.StringVar(&f.server, "server", "python", "server under test: python | go | hybrid (hsfront -> Go, 501 -> Python; both workers)")
	fs.StringVar(&f.goBin, "go-bin", "", "--server go or hybrid: the server binary (default: go build ./cmd/hindsight-api)")
	fs.StringVar(&f.frontBin, "front-bin", "", "--server hybrid: the hsfront binary (default: go build ./cmd/hsfront)")
	fs.StringVar(&f.hybridClaim, "hybrid-go-claim", claimPorted, "--server hybrid: the Go worker claims worker.PortedOnly (ported) or every type it executes, consolidation included (executable: --go-bin built with -tags hsstress)")
	fs.BoolVar(&f.hybridPyWorker, "hybrid-python-worker", true, "--server hybrid: run the Python worker too; false leaves every task to the Go worker's claim")
	fs.StringVar(&f.seed, "seed", "", "pg_dump -Fc archive restored into each run's database before the first server start")
	fs.StringVar(&f.scenarios, "scenario", "", "scenario files or corpus names (S13 or S13-...), comma-separated (required)")
	fs.StringVar(&f.out, "out", "", "output directory, recreated (required)")
	fs.StringVar(&f.mode, "mode", "", "proxy mode: record | replay | replay-or-record (default: record for a MockLLM or fake-upstream profile, else replay)")
	fs.StringVar(&f.recordings, "recordings", "", "fixture root (default: <out>/fixtures for a MockLLM or fake-upstream profile, else recordings)")
	fs.StringVar(&f.corpus, "corpus", "", "fixture corpus under the root (default: the scenario's corpus, else smoke)")
	fs.StringVar(&f.upstream, "upstream", "", "upstream for record modes: fake (in-process hsfakellm), devstub or an OpenAI-compatible base URL (default: the profile's HSRUN_UPSTREAM, devstub for a MockLLM profile, else https://openrouter.ai/api/v1)")
	fs.StringVar(&f.keyEnv, "upstream-key-env", "OPENROUTER_API_KEY", "env var with the upstream API key")
	budget, _ := strconv.ParseFloat(os.Getenv("HSRUN_BUDGET_USD"), 64)
	fs.Float64Var(&f.budgetUSD, "budget-usd", budget, "record modes against a paid (non-loopback) upstream: spend cap in USD, required (default $HSRUN_BUDGET_USD)")
	fs.StringVar(&f.budgetLedger, "budget-ledger", replay.DefaultLedgerPath(), "spend ledger shared by all paid runs")
	fs.DurationVar(&f.delay, "llm-reply-delay", 150*time.Millisecond, "hsreplay chat reply delay (H-4)")
	fs.StringVar(&f.replyOrder, "reply-order", "", "hsreplay: reverse | perm:<seed>")
	fs.DurationVar(&f.timeout, "quiesce-timeout", 10*time.Minute, "limit of one quiescence wait (monotonic clock)")
	fs.StringVar(&f.locale, "pg-locale", "en_US.UTF-8", "initdb locale")
	fs.StringVar(&f.hashSeed, "python-hash-seed", "", "refpatch proof only: PYTHONHASHSEED for the reference instead of the profile's (RP-1)")
	fs.StringVar(&f.permuteInsert, "permute-insert-order", "", "refpatch proof only: reverse | perm:<seed> row order of every memory_units and memory_links insert batch")
	fs.StringVar(&f.reverseUnordered, "reverse-unordered", "", "refpatch proof only: comma list of spreading (rows of recall's temporal spreading query) | obs-sources (each observation's source ids as recall reads them), handed to the reference reversed")
	fs.StringVar(&f.queries, "queries", "", "recall query sets (corpus/queries/*.yaml, corpus/private/queries.yaml), comma-separated: their queries of each scenario run as extra steps at its end")
	fs.BoolVar(&f.dropPGData, "drop-pgdata", false, "delete each run's pgdata/ after its final dump (comparisons read only run.json, steps and dumps)")
	fs.BoolVar(&f.normalizeTimes, "normalize-times", false, "real-clock profiles: a replayed chat request may differ from its recording in instants of the running clock (14 §7.3)")
	fs.BoolVar(&f.onlyEventDate, "only-explicit-event-date", false, "leave out scenarios with a retain without an explicit event_date: their prompts carry the current time (G2.6)")
	fs.BoolVar(&f.invEachStep, "invariants-each-step", false, "also run the invariants after every step that ends quiescent (G4.6)")
}

// perturbation is the server env of --python-hash-seed and --permute-insert-order (P0.21, G0.10).
func (f *runFlags) perturbation(root string) (map[string]string, error) {
	env := map[string]string{}
	if f.hashSeed != "" {
		if _, err := strconv.ParseUint(f.hashSeed, 10, 32); err != nil {
			return nil, fmt.Errorf("--python-hash-seed %q: want 0..4294967295", f.hashSeed)
		}
		env["PYTHONHASHSEED"] = f.hashSeed
	}
	if f.permuteInsert != "" {
		if _, err := replay.ParseReplyOrder(f.permuteInsert); err != nil {
			return nil, fmt.Errorf("--permute-insert-order: %w", err)
		}
		env["HSRUN_PERMUTE_INSERT_ORDER"] = f.permuteInsert
		env["PYTHONPATH"] = filepath.Join(root, "harness", "refpatch", "perturb")
	}
	if f.reverseUnordered != "" {
		for _, x := range strings.Split(f.reverseUnordered, ",") {
			if x != "spreading" && x != "obs-sources" {
				return nil, fmt.Errorf("--reverse-unordered %q: want spreading and/or obs-sources", x)
			}
		}
		env["HSRUN_REVERSE_UNORDERED"] = f.reverseUnordered
		env["PYTHONPATH"] = filepath.Join(root, "harness", "refpatch", "perturb")
	}
	return env, nil
}

// session is what every run of one hsrun invocation shares.
type session struct {
	flags    runFlags
	tools    *tools
	profile  *proc.Profile
	mock     bool
	fakeUp   bool     // the upstream is the in-process hsfakellm (D13): keyless like mock, chat allowed
	real     bool     // a real-clock profile (prod.env): production mode, P0.24
	sqlLog   bool     // HSRUN_SQL_LOG=all: per-step statement capture into sql.jsonl
	lazyIdx  bool     // VECTOR_INDEX_MIN_ROWS >= 1e9
	eagerIdx bool     // a real-clock profile that sets VECTOR_INDEX_MIN_ROWS=0 (G4.9)
	held     []string // HSRUN_HOLD_OPS: operation types no worker may claim (H-37)
	mode     replay.Mode
	store    replay.Store
	upstream replay.Upstream
	order    replay.ReplyOrder
	perturb  map[string]string
	dumpCfg  *dump.Config
	suite    *invariants.Suite
	schema   string
	devstub  *proc.Process
	fake     *fakellm.Running
	shared   *pgCluster // set: every scenario runs in this cluster (snapshot build)
	goBin    string
	frontBin string
	outDir   string
	scens    []*scenario.Scenario
	scenPath []string
	tmpls    map[string]*scenario.Template
}

func newSession(f runFlags) (*session, error) {
	if err := checkRunKind(f.server); err != nil {
		return nil, err
	}
	if err := checkHybridClaim(f.hybridClaim); err != nil {
		return nil, err
	}
	if f.scenarios == "" || f.out == "" {
		return nil, errors.New("--scenario and --out are required")
	}
	if v := os.Getenv("HSRUN_BUDGET_USD"); v != "" {
		if _, err := strconv.ParseFloat(v, 64); err != nil {
			return nil, fmt.Errorf("HSRUN_BUDGET_USD=%q: %w", v, err)
		}
	}
	tl, errs := findTools()
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	s := &session{flags: f, tools: tl}
	var err error
	if s.profile, err = proc.LoadProfile(filepath.Join(tl.Root, "harness", "profiles"), f.profile); err != nil {
		return nil, err
	}
	switch s.profile.Meta("CLOCK") {
	case "file":
	case "real":
		s.real = true
	default:
		return nil, fmt.Errorf("profile %s: HSRUN_CLOCK must be file or real", f.profile)
	}
	if f.normalizeTimes && !s.real {
		return nil, fmt.Errorf("--normalize-times needs a real-clock profile, %s runs on the clock file", f.profile)
	}
	s.mock = s.profile.Vals["HINDSIGHT_API_LLM_PROVIDER"] == "mock"
	if f.upstream == "" {
		f.upstream = s.profile.Meta("UPSTREAM")
		s.flags.upstream = f.upstream
	}
	s.fakeUp = f.upstream == "fake"
	switch v := s.profile.Meta("SQL_LOG"); v {
	case "":
	case "all":
		s.sqlLog = true
	default:
		return nil, fmt.Errorf("profile %s: HSRUN_SQL_LOG=%q, want all or unset", f.profile, v)
	}
	for _, t := range strings.Split(s.profile.Meta("HOLD_OPS"), ",") {
		if t = strings.TrimSpace(t); t != "" {
			s.held = append(s.held, t)
		}
	}
	if len(s.held) > 0 && s.real {
		return nil, fmt.Errorf("profile %s: HSRUN_HOLD_OPS needs a frozen clock (HSRUN_CLOCK=file)", f.profile)
	}
	if n, err := strconv.ParseInt(s.profile.Vals["HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS"], 10, 64); err == nil && n >= 1_000_000_000 {
		s.lazyIdx = true
	} else if err == nil && n == 0 && s.real {
		s.eagerIdx = true
	}
	s.schema = s.profile.Vals["HINDSIGHT_API_DATABASE_SCHEMA"]
	if s.schema == "" {
		s.schema = "public"
	}
	if s.outDir, err = filepath.Abs(f.out); err != nil {
		return nil, err
	}
	for _, ref := range strings.Split(f.scenarios, ",") {
		p, err := scenario.FindScenario(filepath.Join(tl.Root, "corpus"), strings.TrimSpace(ref))
		if err != nil {
			return nil, err
		}
		sc, err := scenario.Load(p)
		if err != nil {
			return nil, err
		}
		if f.onlyEventDate && !sc.ExplicitEventDates() {
			fmt.Printf("left out (a retain without event_date): %s\n", sc.Name)
			continue
		}
		s.scens = append(s.scens, sc)
		s.scenPath = append(s.scenPath, p)
	}
	if len(s.scens) == 0 {
		return nil, errors.New("no scenario left to run")
	}
	for _, qp := range strings.Split(f.queries, ",") {
		if qp = strings.TrimSpace(qp); qp == "" {
			continue
		}
		set, err := scenario.LoadRecallSet(qp)
		if err != nil {
			return nil, err
		}
		for _, sc := range s.scens {
			steps, err := set.Steps(sc.Name, len(sc.Steps)+1)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", qp, err)
			}
			sc.Steps = append(sc.Steps, steps...)
		}
	}
	if s.tmpls, err = scenario.LoadTemplates(filepath.Join(tl.Root, "corpus", "sdk-bodies")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	mode := f.mode
	if mode == "" {
		mode = string(replay.ModeReplay)
		if s.mock || s.fakeUp {
			mode = string(replay.ModeRecord)
		}
	}
	if s.mode, err = replay.ParseMode(mode); err != nil {
		return nil, err
	}
	root := f.recordings
	if root == "" {
		root = filepath.Join(tl.Root, "recordings")
		if s.mock || s.fakeUp {
			root = filepath.Join(s.outDir, "fixtures")
		}
	}
	s.store = replay.Store{Root: root, Corpus: f.corpus}
	if s.order, err = replay.ParseReplyOrder(f.replyOrder); err != nil {
		return nil, err
	}
	s.order.Window, s.order.Gap = 200*time.Millisecond, 50*time.Millisecond
	if s.perturb, err = f.perturbation(tl.Root); err != nil {
		return nil, err
	}
	if s.dumpCfg, err = dump.LoadConfig(filepath.Join(tl.Root, "harness", "dump", "tables.yaml")); err != nil {
		return nil, err
	}
	if s.suite, err = invariants.LoadSuite(filepath.Join(tl.Root, "harness", "sql")); err != nil {
		return nil, err
	}
	return s, nil
}

// prepare recreates the output directory and starts devstub when a record mode needs it.
func (s *session) prepare(ctx context.Context) error {
	if err := os.RemoveAll(s.outDir); err != nil {
		return err
	}
	if err := os.MkdirAll(s.outDir, 0o755); err != nil {
		return err
	}
	if s.flags.server == kindGo || s.flags.server == kindHybrid {
		var err error
		if s.goBin, err = s.tools.goBinary(ctx, s.flags.goBin); err != nil {
			return err
		}
	}
	if s.flags.server == kindHybrid {
		var err error
		if s.frontBin, err = s.tools.frontBinary(ctx, s.flags.frontBin); err != nil {
			return err
		}
	}
	if s.mode == replay.ModeReplay {
		return nil
	}
	up := s.flags.upstream
	if up == "" {
		up = "https://openrouter.ai/api/v1"
		if s.mock {
			up = "devstub"
		}
	}
	switch up {
	case "devstub":
		var err error
		if up, err = s.startDevstub(ctx); err != nil {
			return err
		}
	case "fake":
		var err error
		if s.fake, err = fakellm.Start(fakellm.Options{}, 0); err != nil {
			return err
		}
		up = s.fake.URL
		fmt.Printf("hsfakellm (in-process) on %s\n", up)
	}
	s.upstream = &replay.HTTPUpstream{BaseURL: up, APIKey: os.Getenv(s.flags.keyEnv),
		Client: &http.Client{Timeout: 20 * time.Minute}, MaxAttempts: 5, Backoff: 2 * time.Second}
	if replay.IsLoopbackURL(up) {
		return nil
	}
	if s.flags.budgetUSD <= 0 {
		return fmt.Errorf("mode %s against %s needs a spend cap: --budget-usd or HSRUN_BUDGET_USD", s.mode, up)
	}
	run := "hsrun/" + filepath.Base(s.outDir)
	s.upstream = &replay.BudgetUpstream{Inner: s.upstream, CapUSD: s.flags.budgetUSD,
		Ledger: &replay.Ledger{Path: s.flags.budgetLedger}, Run: run}
	fmt.Printf("spend cap $%.2f, ledger %s, run %s\n", s.flags.budgetUSD, s.flags.budgetLedger, run)
	return nil
}

func (s *session) startDevstub(ctx context.Context) (string, error) {
	p, url, err := s.tools.startDevstub(ctx, s.outDir)
	s.devstub = p
	return url, err
}

func (s *session) close() {
	if s.devstub != nil {
		_ = s.devstub.Stop(syscall.SIGTERM, 5*time.Second)
	}
	if s.fake != nil {
		_ = s.fake.Close()
	}
}

// execute runs one scenario into dir in mode and writes dir/run.json.
func (s *session) execute(ctx context.Context, sc *scenario.Scenario, dir string, mode replay.Mode) *scenario.RunFile {
	rf := &scenario.RunFile{Profile: s.flags.profile, Server: s.flags.server, Mode: string(mode), Perturbation: s.perturb}
	rf.Scenario, rf.Corpus = sc.Name, sc.Corpus
	fmt.Printf("== %s (%s, %s)\n", dir, sc.Name, mode)
	res, proxy, err := s.executeInner(ctx, sc, dir, mode)
	if res != nil {
		rf.Result = *res
	}
	if proxy != nil {
		st := proxy.Stats()
		rf.Proxy = &st
		rf.Misses = len(proxy.Misses())
		err = errors.Join(err, proxy.Close())
	}
	if err != nil {
		rf.Error = err.Error()
		fmt.Printf("   FAILED: %v\n", err)
	}
	if s.flags.dropPGData {
		if err := os.RemoveAll(filepath.Join(dir, "pgdata")); err != nil {
			rf.Error = errors.Join(errors.New(rf.Error), err).Error()
		}
	}
	if err := writeFile(filepath.Join(dir, "run.json"), rf); err != nil {
		rf.Error = errors.Join(errors.New(rf.Error), err).Error()
	}
	return rf
}

func (s *session) executeInner(ctx context.Context, sc *scenario.Scenario, dir string, mode replay.Mode) (*scenario.Result, *replay.Proxy, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, err
	}
	store := s.store
	if store.Corpus == "" {
		store.Corpus = sc.Corpus
	}
	if store.Corpus == "" {
		store.Corpus = "smoke"
	}
	proxy, err := replay.New(replay.Options{Store: store, Mode: mode, Upstream: s.upstream, RunDir: dir,
		ReplyDelay: s.flags.delay, ReplyOrder: s.order, DenyChat: s.mock,
		NormalizeTimes: s.flags.normalizeTimes, ObservationOrder: s.flags.observationOrder})
	if err != nil {
		return nil, nil, err
	}
	if err := proxy.StartSession(sc.Name, mode); err != nil {
		return nil, proxy, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, proxy, err
	}
	hs := &http.Server{Handler: proxy.Handler()}
	go func() { _ = hs.Serve(ln) }()
	defer func() { _ = hs.Close() }()

	recv, err := scenario.StartReceiver()
	if err != nil {
		return nil, proxy, err
	}
	defer func() { _ = recv.Close() }()

	var pc *pgCluster
	if s.shared != nil {
		pc = s.shared
		if err := clock.WriteFile(pc.clockFile, sc.T0); err != nil {
			return nil, proxy, err
		}
		if err := pc.pg.VerifyClock(ctx, pc.clockFile); err != nil {
			return nil, proxy, err
		}
	} else {
		if pc, err = s.startPG(ctx, dir, sc.T0); err != nil {
			return nil, proxy, err
		}
		defer pc.close()
		if err := s.restoreSeed(ctx, pc, dir); err != nil {
			return nil, proxy, err
		}
	}
	pg, db, pre, clockFile := pc.pg, pc.db, pc.pre, pc.clockFile

	srv := &harnessServer{s: s, dir: dir, pre: pre, pg: pg, db: db, proxy: proxy, proxyURL: "http://" + ln.Addr().String(), clockFile: clockFile}
	r := &scenario.Runner{Scenario: sc, Dir: dir, DB: db, Schema: s.schema, ClockFile: clockFile, Server: srv,
		Proxy: proxy, Receiver: recv, DumpConfig: s.dumpCfg, Invariants: s.suite, Dims: 1536, Timeout: s.flags.timeout,
		Templates: s.tmpls, RealClock: s.real, SQLMarkers: s.sqlLog, LazyVectorIndexes: s.lazyIdx, VectorIndexes: s.eagerIdx, Held: s.held,
		Log: func(format string, a ...any) { fmt.Printf("   "+format+"\n", a...) }}
	r.InvariantsEachStep = s.flags.invEachStep
	res, err := r.Run(ctx)
	if s.sqlLog {
		err = errors.Join(err, s.writeSQL(ctx, db, dir))
	}
	return res, proxy, err
}

// pgCluster is the Postgres of a run: its own per scenario, or one shared by a snapshot build.
type pgCluster struct {
	pg        *pgctl.Server
	db        *pgx.Conn
	pre       *proc.Preload
	clockFile string
}

func (c *pgCluster) close() {
	_ = c.db.Close(context.Background())
	_ = c.pg.Stop()
}

// startPG creates and starts a cluster in dir/pgdata, on the harness clock set to t0 unless the
// profile runs on the real clock.
func (s *session) startPG(ctx context.Context, dir string, t0 time.Time) (*pgCluster, error) {
	c := &pgCluster{clockFile: filepath.Join(dir, "clock.txt")}
	pgConf := "postgresql.prod.conf"
	if !s.real {
		if err := clock.WriteFile(c.clockFile, t0); err != nil {
			return nil, err
		}
		c.pre = &proc.Preload{Lib: s.tools.Faketime, Shim: s.tools.Shim, ClockFile: c.clockFile}
		pgConf = "postgresql.exact.conf"
	}
	pgPort, err := pgctl.FreePort()
	if err != nil {
		return nil, err
	}
	pgCfg := pgctl.Config{BinDir: s.tools.PGBin, DataDir: filepath.Join(dir, "pgdata"),
		ConfFile: filepath.Join(s.tools.Root, "harness", "pg", pgConf),
		Port:     pgPort, Locale: s.flags.locale, LogPath: filepath.Join(dir, "postgres.log"), Preload: c.pre}
	if s.sqlLog {
		pgCfg.Settings = scenario.SQLLogSettings(dir)
	}
	if err := pgctl.Initdb(ctx, pgCfg); err != nil {
		return nil, err
	}
	if c.pg, err = pgctl.Start(ctx, pgCfg); err != nil {
		return nil, err
	}
	if c.db, err = pgx.Connect(ctx, c.pg.DatabaseURL()+"?application_name="+scenario.HarnessAppName); err != nil {
		_ = c.pg.Stop()
		return nil, err
	}
	return c, nil
}

// writeSQL ends the statement log with the end marker and converts it to sql.jsonl once the log
// collector has written the marker; the raw log is removed after a successful conversion.
func (s *session) writeSQL(ctx context.Context, db *pgx.Conn, dir string) error {
	return writeSQLLog(ctx, db, dir, s.schema)
}

func writeSQLLog(ctx context.Context, db *pgx.Conn, dir, schema string) error {
	if _, err := db.Exec(ctx, scenario.StepMarkerSQL(scenario.SQLEndStep)); err != nil {
		return fmt.Errorf("sql end marker: %w", err)
	}
	raw := filepath.Join(dir, scenario.SQLLogJSON)
	deadline := clock.MonoNow().Add(30 * time.Second)
	for {
		n, err := scenario.ConvertSQLLog(raw, filepath.Join(dir, scenario.SQLFile), pgctl.DefaultDatabase, schema)
		if err == nil {
			fmt.Printf("   sql.jsonl: %d statements\n", n)
			return os.Remove(raw)
		}
		if !errors.Is(err, scenario.ErrNoEndMarker) || clock.Since(deadline) > 0 {
			return fmt.Errorf("sql log: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// harnessServer starts the server under test on the harness clock (scenario.Server).
type harnessServer struct {
	s         *session
	dir       string
	pre       *proc.Preload
	pg        *pgctl.Server
	db        *pgx.Conn
	proxy     *replay.Proxy
	proxyURL  string
	clockFile string

	srv       *proc.Server
	hybrid    []*proc.Server // --server hybrid: Python, Go, hsfront
	starts    int
	statusLog bool
}

func (p *harnessServer) Start(ctx context.Context, overrides map[string]string) (string, error) {
	port, err := pgctl.FreePort()
	if err != nil {
		return "", err
	}
	cache, err := p.s.tools.flashrankCache()
	if err != nil {
		return "", err
	}
	env, err := p.s.profile.Expand(map[string]string{
		"HSRUN_PORT": strconv.Itoa(port), "HSRUN_DATABASE_URL": p.pg.DatabaseURL(), "HSRUN_PROXY_URL": p.proxyURL,
		"HSRUN_FLASHRANK_CACHE": cache,
	})
	if err != nil {
		return "", err
	}
	env = applyOverrides(applyOverrides(env, p.s.perturb), overrides)
	p.starts++
	var base string
	if p.s.flags.server == kindHybrid {
		if base, err = p.startHybrid(ctx, env, port); err != nil {
			return "", err
		}
	} else {
		name := fmt.Sprintf("%s-%d", p.s.flags.server, p.starts)
		p.proxy.ServerStart()
		p.srv, err = p.s.tools.startSUT(ctx, sutSpec{Kind: p.s.flags.server, Name: name, Dir: p.dir, Env: env,
			Port: port, Pre: p.pre, GoBin: p.s.goBin, Maintenance: p.s.profile.Meta("MAINTENANCE")})
		if err != nil {
			return "", err
		}
		base = p.srv.BaseURL
	}
	// H-16: the global mental-model HNSW index is rebuilt on every start and is not exact (18 §C20).
	// Production mode keeps it, as prod does.
	if !p.s.real {
		if _, err := p.db.Exec(ctx, "DROP INDEX IF EXISTS "+pgx.Identifier{p.s.schema, "idx_mental_models_embedding_hnsw"}.Sanitize()); err != nil {
			return "", fmt.Errorf("drop mental-model HNSW index: %w", err)
		}
	}
	if !p.statusLog {
		if err := invariants.InstallStatusLog(ctx, p.db, p.s.suite); err != nil {
			return "", fmt.Errorf("status log: %w", err)
		}
		p.statusLog = true
	}
	return base, nil
}

func (p *harnessServer) Stop() error {
	if p.hybrid != nil {
		return p.stopHybrid()
	}
	if p.srv == nil {
		return nil
	}
	err := p.srv.Stop()
	p.srv = nil
	return err
}

func (p *harnessServer) ClockChanged(ctx context.Context) error {
	if err := p.pg.VerifyClock(ctx, p.clockFile); err != nil {
		return err
	}
	for i, srv := range p.hybrid {
		if i < 2 {
			if err := srv.VerifyClock(ctx, p.clockFile, 5*time.Second); err != nil {
				return err
			}
		}
	}
	if p.srv == nil {
		return nil
	}
	return p.srv.VerifyClock(ctx, p.clockFile, 5*time.Second)
}

// applyOverrides replaces or appends KEY=value entries.
func applyOverrides(env []string, overrides map[string]string) []string {
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		kv := k + "=" + overrides[k]
		i := slices.IndexFunc(env, func(e string) bool { return strings.HasPrefix(e, k+"=") })
		if i >= 0 {
			env[i] = kv
		} else {
			env = append(env, kv)
		}
	}
	return env
}

func writeFile(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// runCmd: hsrun run — each scenario once into <out>/<scenario>.
func runCmd(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	var f runFlags
	f.register(fs)
	var cf cacheFlags
	cf.register(fs)
	_ = fs.Parse(args)
	s, err := newSession(f)
	if err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	defer s.close()
	rc, err := s.openCache(ctx, cf, "run")
	if err != nil {
		return err
	}
	if done, err := s.cachedRun(ctx, rc, 0); done || err != nil {
		return err
	}
	if err := s.prepare(ctx); err != nil {
		return err
	}
	sum := &scenario.Summary{Identical: true}
	for _, sc := range s.scens {
		dir := filepath.Join(s.outDir, sc.Name)
		rf := s.execute(ctx, sc, dir, s.mode)
		sum.Runs = append(sum.Runs, dir)
		sum.Misses += rf.Misses
		if rf.Error != "" {
			sum.Errors = append(sum.Errors, dir+": "+rf.Error)
		}
	}
	return finishStore(s.outDir, sum, rc)
}

// repeatCmd: hsrun repeat --runs N — run k of every scenario into <out>/run-NN/<scenario>, then
// every pair of runs compared. A record mode records in run 1 only; later runs replay it.
func repeatCmd(args []string) error {
	fs := flag.NewFlagSet("repeat", flag.ExitOnError)
	var f runFlags
	f.register(fs)
	runs := fs.Int("runs", 2, "number of runs (>= 2)")
	var cf cacheFlags
	cf.register(fs)
	_ = fs.Parse(args)
	if *runs < 2 {
		return errors.New("--runs must be >= 2")
	}
	s, err := newSession(f)
	if err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	defer s.close()
	rc, err := s.openCache(ctx, cf, fmt.Sprintf("repeat --runs %d", *runs))
	if err != nil {
		return err
	}
	if done, err := s.cachedRun(ctx, rc, *runs); done || err != nil {
		return err
	}
	if err := s.prepare(ctx); err != nil {
		return err
	}
	sum := &scenario.Summary{}
	dirs := map[string][]string{}
	for k := 1; k <= *runs; k++ {
		mode := s.mode
		if k > 1 {
			mode = replay.ModeReplay
		}
		for _, sc := range s.scens {
			dir := filepath.Join(s.outDir, fmt.Sprintf("run-%02d", k), sc.Name)
			rf := s.execute(ctx, sc, dir, mode)
			dirs[sc.Name] = append(dirs[sc.Name], dir)
			sum.Runs = append(sum.Runs, dir)
			sum.Misses += rf.Misses
			if rf.Error != "" {
				sum.Errors = append(sum.Errors, dir+": "+rf.Error)
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
	}
	for _, sc := range s.scens {
		d := dirs[sc.Name]
		for i := range d {
			for j := i + 1; j < len(d); j++ {
				p, err := scenario.Compare(d[i], d[j], s.dumpCfg)
				if err != nil {
					return err
				}
				sum.Pairs = append(sum.Pairs, p)
			}
		}
	}
	sum.Identical = len(sum.Errors) == 0 && sum.Misses == 0
	for _, p := range sum.Pairs {
		sum.Identical = sum.Identical && p.Identical
	}
	return finishStore(s.outDir, sum, rc)
}

// compareCmd: hsrun compare A B — two scenario run directories.
func compareCmd(args []string) error {
	fs := flag.NewFlagSet("compare", flag.ExitOnError)
	tables := fs.String("tables", "harness/dump/tables.yaml", "table and response policies")
	out := fs.String("out", "", "write the report as JSON to this file")
	cross := fs.Bool("cross-platform", false, "runs from different platforms: pgvector floats within 1e-6 absolute (D-XPLAT)")
	sqlCompare := fs.Bool("compare-sql", true, "compare the per-step multisets of SQL texts (profiles with HSRUN_SQL_LOG=all)")
	_ = fs.Parse(args)
	if fs.NArg() != 2 {
		return errors.New("compare: two scenario run directories required")
	}
	cfg, err := dump.LoadConfig(*tables)
	if err != nil {
		return err
	}
	cfg.CrossPlatform = *cross
	p, err := scenario.Compare(fs.Arg(0), fs.Arg(1), cfg)
	if err != nil {
		return err
	}
	if *sqlCompare {
		if err := scenario.CompareSQL(p, fs.Arg(0), fs.Arg(1)); err != nil {
			return err
		}
	}
	sum := &scenario.Summary{Runs: []string{fs.Arg(0), fs.Arg(1)}, Pairs: []*scenario.PairReport{p}}
	for _, d := range sum.Runs {
		if rf, err := scenario.LoadRun(d); err == nil {
			sum.Misses += rf.Misses
		}
	}
	sum.Identical = p.Identical && sum.Misses == 0
	fmt.Print(sum.Text())
	if *out != "" {
		if err := writeFile(*out, sum); err != nil {
			return err
		}
	}
	if !sum.Identical {
		return errors.New("runs differ")
	}
	return nil
}

func finish(outDir string, sum *scenario.Summary) error {
	if len(sum.Pairs) == 0 {
		sum.Identical = len(sum.Errors) == 0 && sum.Misses == 0
	}
	if err := writeFile(filepath.Join(outDir, "report.json"), sum); err != nil {
		return err
	}
	fmt.Print(sum.Text())
	fmt.Printf("report: %s\n", filepath.Join(outDir, "report.json"))
	if len(sum.Errors) > 0 || sum.Misses > 0 || !sum.Identical {
		return errors.New("not ok")
	}
	return nil
}
