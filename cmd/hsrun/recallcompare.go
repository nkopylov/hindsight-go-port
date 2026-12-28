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
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/harness/recallcmp"
	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
	"github.com/nkopylov/hindsight-go-port/internal/harness/runcache"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
	"github.com/nkopylov/hindsight-go-port/internal/temporal/dateparse"
)

// recall-compare (plan phase 3 P3.9): a snapshot restored into one fresh cluster under
// postgresql.exact.conf, two servers on it at once (Python and Go; --self two Python processes;
// --go-self two Go processes) on one clock file, hsreplay replaying query embeddings, each request
// sent to A then B after a marker statement, the statement log split per request and server, and
// the responses, SQL, analyzer windows and llm_requests rows compared (internal/harness/recallcmp).

type recallSide struct {
	kind, app string
	srv       *proc.Server
}

// recallTablesStats are the tables recall reads, whose n_mod_since_analyze must not move during a run.
var recallTablesStats = []string{"memory_units", "memory_links", "unit_entities", "entities", "chunks",
	"documents", "banks", "bank_aliases", "attachments"}

func recallCompareCmd(args []string) error {
	fs := flag.NewFlagSet("recall-compare", flag.ExitOnError)
	profile := fs.String("profile", "recall-E1", "env profile in harness/profiles (both servers)")
	snapshot := fs.String("snapshot", "public-noindex", "snapshot name in the lock")
	lockPath := fs.String("lock", defaultSnapshotLock, "snapshot lock file")
	cache := fs.String("cache", "", "snapshot archive directory (default $HSRUN_SNAPSHOT_DIR or runs/cache/snapshots)")
	queries := fs.String("queries", "testdata/recall/queries/public.jsonl", "query corpus")
	out := fs.String("out", "", "output directory, recreated (required)")
	self := fs.Bool("self", false, "compare two separate Python processes (hs-py, hs-py-b)")
	goSelf := fs.Bool("go-self", false, "compare two separate Go processes (hs-go-a, hs-go-b)")
	goBin := fs.String("go-bin", "", "the Go server binary (default: go build ./cmd/hindsight-api)")
	recordings := fs.String("recordings", "testdata/recall/fixtures", "hsreplay fixture root of the query embeddings")
	corpus := fs.String("corpus", "public", "fixture corpus under the root")
	session := fs.String("session", "queries", "fixture scenario of the query embeddings")
	t0 := fs.String("t0", "", "clock-file time (default: the snapshot's t0)")
	dropIdx := fs.Bool("drop-vector-indexes", false, "drop the per-bank idx_mu_emb_* indexes after the restore (*-noindex variants)")
	bytesMode := fs.Bool("bytes", false, "also compare the response bytes, after float normalisation (G3-E)")
	cross := fs.Bool("cross-platform", false, "the sides ran on different platforms: scores.* within 1e-6 absolute (H-31)")
	noSQL := fs.Bool("no-sql", false, "do not compare the SQL statements")
	record := fs.String("record-http", "", "write side A's answers as recall HTTP goldens to this file")
	golden := fs.String("golden", "", "replay a recall HTTP golden file against the Go server (its profile, snapshot, t0 and env)")
	limit := fs.Int("limit", 0, "send only the first N selected rows")
	accepted := fs.String("accepted", "testdata/temporal/accepted.jsonl", "accepted analyzer windows (G3-C)")
	volatilePath := fs.String("volatile", "harness/recall/volatile.yaml", "response keys left out of the JSON comparison")
	oracleProcs := fs.Int("oracle-procs", 4, "Python oracle processes for the analyzer windows")
	locale := fs.String("pg-locale", "en_US.UTF-8", "initdb locale")
	var include, exclude stringsFlag
	fs.Var(&include, "filter", "keep rows matching a|b|key=value (repeatable, all must match)")
	fs.Var(&exclude, "exclude", "drop rows matching a|b|key=value (repeatable)")
	sets := setFlag{}
	fs.Var(sets, "set", "server env override KEY=VALUE for both sides (repeatable; empty value removes the key)")
	var cf cacheFlags
	fs.StringVar(&cf.dir, "run-cache", "", "--self: result cache directory (INF.2), off when empty; scripts/p3/gate.sh passes "+runcache.DefaultDir())
	fs.BoolVar(&cf.off, "no-cache", false, "bypass the result cache (also HS_NO_CACHE=1)")
	fs.IntVar(&cf.verify, "cache-verify", 0, "on a cache hit, N > 0 also runs it fresh and fails unless report.json, extra aside, is equal")
	fs.BoolVar(&cf.keyOnly, "cache-key", false, "print the cache key and its inputs as JSON and exit")
	_ = fs.Parse(args)
	if *out == "" {
		return errors.New("usage: hsrun recall-compare --out DIR [--self|--go-self] [flags]")
	}
	if *self && *goSelf {
		return errors.New("--self and --go-self are exclusive")
	}
	var gold *RecallGolden
	if *golden != "" {
		if *self || *goSelf || *record != "" {
			return errors.New("--golden excludes --self, --go-self and --record-http")
		}
		var err error
		if gold, err = loadGolden(*golden); err != nil {
			return err
		}
		*profile, *snapshot, *t0, *bytesMode = gold.Profile, gold.Snapshot, gold.T0, true
	}
	mode, sides := recallcmp.ModePythonGo, []*recallSide{{kind: kindPython, app: "hs-py"}, {kind: kindGo, app: "hs-go"}}
	switch {
	case *self:
		mode, sides = recallcmp.ModeSelf, []*recallSide{{kind: kindPython, app: "hs-py"}, {kind: kindPython, app: "hs-py-b"}}
	case *goSelf:
		mode, sides = recallcmp.ModeGoSelf, []*recallSide{{kind: kindGo, app: "hs-go-a"}, {kind: kindGo, app: "hs-go-b"}}
	case gold != nil:
		mode, sides = recallcmp.ModeGolden, []*recallSide{{kind: kindGolden, app: "golden"}, {kind: kindGo, app: "hs-go"}}
	}
	var inc, exc []recallcmp.Filter
	for _, s := range include {
		f, err := recallcmp.ParseFilter(s)
		if err != nil {
			return err
		}
		inc = append(inc, f)
	}
	for _, s := range exclude {
		f, err := recallcmp.ParseFilter(s)
		if err != nil {
			return err
		}
		exc = append(exc, f)
	}
	tl, errs := findTools()
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	prof, err := proc.LoadProfile(filepath.Join(tl.Root, "harness", "profiles"), *profile)
	if err != nil {
		return err
	}
	if prof.Meta("CLOCK") != "file" {
		return fmt.Errorf("profile %s: recall-compare runs on the harness clock (HSRUN_CLOCK=file)", *profile)
	}
	lock, err := readSnapshotLock(*lockPath)
	if err != nil {
		return err
	}
	entry := lock.Snapshots[*snapshot]
	if entry == nil {
		return fmt.Errorf("%s: no snapshot %q", *lockPath, *snapshot)
	}
	archive := filepath.Join(snapshotCache(tl.Root, *cache), entry.File)
	if sum, _, err := fileSHA256(archive); err != nil {
		return fmt.Errorf("%w (build it: hsrun snapshot build --spec %s --name %s)", err, entry.Spec, *snapshot)
	} else if sum != entry.DumpSHA256 {
		return fmt.Errorf("%s: dump_sha256 %s, lock %s", archive, sum, entry.DumpSHA256)
	}
	if *t0 == "" {
		*t0 = entry.T0
	}
	start, err := clock.Parse(*t0)
	if err != nil {
		return fmt.Errorf("t0: %w", err)
	}
	vol, err := recallcmp.LoadVolatile(*volatilePath)
	if err != nil {
		return err
	}
	acc, err := recallcmp.LoadAccepted(*accepted)
	if err != nil {
		return err
	}
	var rows []*recallcmp.Row
	if gold != nil {
		rows, *queries = gold.rows(), *golden
		for k, v := range gold.Set {
			if _, ok := sets[k]; !ok {
				sets[k] = v
			}
		}
	} else if rows, err = recallcmp.LoadRows(*queries); err != nil {
		return err
	}
	outDir, err := filepath.Abs(*out)
	if err != nil {
		return err
	}
	why := ""
	switch {
	case !*self || gold != nil || *record != "":
		why = "only recall-compare --self without --record-http is cached"
	case slices.ContainsFunc([]string{*snapshot, *queries, *corpus, *recordings}, func(v string) bool { return strings.Contains(v, "private") }):
		why = "private input"
	}
	rc, err := openResultCache(cf, why, func() (*runcache.Key, error) {
		ej, err := json.Marshal(entry)
		if err != nil {
			return nil, err
		}
		return recallCacheKey(tl, prof, map[string]any{"snapshot": *snapshot, "lock_entry": string(ej), "t0": clock.Format(start),
			"corpus": *corpus, "session": *session, "drop_vector_indexes": *dropIdx, "bytes": *bytesMode, "limit": *limit,
			"pg_locale": *locale, "oracle_procs": *oracleProcs, "filter": include, "exclude": exclude, "set": sets},
			map[string]string{"queries": *queries, "accepted": *accepted, "volatile": *volatilePath},
			map[string]string{"recordings/session": filepath.Join(*recordings, *corpus, *session),
				"recordings/startup": filepath.Join(*recordings, *corpus, replay.StartupScenario)})
	})
	if err != nil {
		return err
	}
	if rc != nil {
		if cf.keyOnly {
			return rc.printKey()
		}
		if hit, err := rc.restore(outDir); err != nil || hit {
			return errors.Join(err, rc.recallHit(outDir, args))
		}
	}
	if err := os.RemoveAll(outDir); err != nil {
		return err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	began := clock.MonoNow()

	env := prof.Vals
	temporalOn := !strings.EqualFold(env["HINDSIGHT_API_ENABLE_TEMPORAL_RETRIEVAL"], "false")
	langs := strings.Split(env["HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES"], ",")
	var temps map[string]*recallcmp.Temporal
	if gold != nil {
		temps = gold.temporals()
	} else {
		fmt.Printf("recall-compare: analyzer windows of %d rows (oracle, %d procs)\n", len(rows), *oracleProcs)
		if temps, err = analyzerWindows(ctx, rows, start, temporalOn, langs, mode == recallcmp.ModePythonGo, acc, *oracleProcs); err != nil {
			return err
		}
	}
	sel := recallcmp.Select(rows, inc, exc)
	if *limit > 0 && len(sel) > *limit {
		sel = sel[:*limit]
	}
	if err := writeExpectedDeviated(filepath.Join(outDir, "deviated-expected.jsonl"), sel, temps); err != nil {
		return err
	}

	rep := recallcmp.NewReport(mode, []string{sides[0].app, sides[1].app})
	rep.Profile, rep.Snapshot, rep.Queries = *profile, *snapshot, *queries
	rep.Extra["t0"] = clock.Format(start)
	rep.Extra["filters"] = map[string][]string{"filter": include, "exclude": exclude}
	if *cross {
		rep.Extra["cross_platform"] = true
	}
	if *noSQL {
		rep.Extra["no_sql"] = true
	}
	runErr := recallCompareInner(ctx, tl, prof, rep, sides, sel, temps, archive, outDir, start, *goBin,
		*recordings, *corpus, *session, *locale, *dropIdx, sets, recallcmp.Options{Volatile: vol, Bytes: *bytesMode, CrossPlatform: *cross, NoSQL: *noSQL}, *record, gold)
	rep.Extra["seconds"] = clock.Since(began).Seconds()
	if runErr != nil {
		rep.Extra["error"] = runErr.Error()
	}
	rep.Finish()
	if err := writeFile(filepath.Join(outDir, "report.json"), rep); err != nil {
		runErr = errors.Join(runErr, err)
	}
	fmt.Print(rep.Text())
	fmt.Printf("report: %s\n", filepath.Join(outDir, "report.json"))
	if runErr != nil {
		return runErr
	}
	if f := rep.Failures(); len(f) > 0 {
		return fmt.Errorf("recall-compare: %s", strings.Join(f, ", "))
	}
	if rc != nil {
		rc.store(outDir, "postgres-sql.json")
	}
	return nil
}

type analyzeStaged struct {
	Path   string   `json:"path"`
	Window []string `json:"window"`
}

type extractPeriodOut struct {
	Chinese bool `json:"chinese"`
}

// analyzerWindows runs the reference analyzer stages (oracle temporal.analyze_staged) on every row
// where recall runs the analyzer, sets Row.AnalyzerPath, and, for the Python-vs-Go mode, adds the
// port's window and the accepted-class flags.
func analyzerWindows(ctx context.Context, rows []*recallcmp.Row, now time.Time, temporalOn bool, langs []string,
	withGo bool, acc *recallcmp.Accepted, procs int) (map[string]*recallcmp.Temporal, error) {
	temps := map[string]*recallcmp.Temporal{}
	type job struct {
		row *recallcmp.Row
		t   *recallcmp.Temporal
	}
	var jobs []job
	var calls []oracle.BatchCall
	nowRef := pyfmt.Isoformat(now.UTC().In(pyfmt.Naive))
	for _, r := range rows {
		r.AnalyzerPath = "none"
		b := r.ParseBody()
		if !temporalOn || r.ExpectStatus != 200 || r.EmbedText == nil || b.TemporalWindow {
			continue
		}
		t := &recallcmp.Temporal{Ran: true, Ref: nowRef}
		if b.QueryTimestamp != nil && *b.QueryTimestamp != "" {
			t.Ref = *b.QueryTimestamp
		}
		temps[r.ID] = t
		jobs = append(jobs, job{r, t})
		calls = append(calls, oracle.BatchCall{Fn: "temporal.analyze_staged",
			Args: map[string]any{"query": *r.EmbedText, "ref": t.Ref, "languages": langs}})
	}
	if len(calls) == 0 {
		return temps, nil
	}
	pool, err := oracle.Start(oracle.Options{Procs: procs, Timeout: 10 * time.Minute, Env: []string{"HS_ORACLE_NAMESPACES=" + recallOracleNamespaces}})
	if err != nil {
		return nil, err
	}
	defer pool.Close()
	res, err := pool.CallMany(ctx, calls, 50)
	if err != nil {
		return nil, err
	}
	info, err := pool.Call(ctx, "_ctl.info", map[string]any{})
	if err != nil {
		return nil, err
	}
	if err := checkOracleSources(info); err != nil {
		return nil, err
	}
	var an *temporal.Analyzer
	if withGo {
		if an, err = temporal.NewAnalyzer(langs, dateparse.Searcher{}); err != nil {
			return nil, err
		}
	}
	var cjk []oracle.BatchCall
	var cjkJobs []job
	for i, j := range jobs {
		if res[i].Err != nil {
			return nil, fmt.Errorf("%s: %w", j.row.ID, res[i].Err)
		}
		var st analyzeStaged
		if err := json.Unmarshal(res[i].Raw, &st); err != nil {
			return nil, fmt.Errorf("%s: %w", j.row.ID, err)
		}
		j.row.AnalyzerPath = st.Path
		j.t.PyWindow = st.Window
		if !withGo {
			continue
		}
		ref, err := pyiso.FromISOFormat(j.t.Ref)
		if err != nil {
			return nil, fmt.Errorf("%s: ref %q: %w", j.row.ID, j.t.Ref, err)
		}
		a := an.Analyze(*j.row.EmbedText, ref.Time())
		if a.Window != nil {
			j.t.GoWindow = []string{pyfmt.Isoformat(a.Window.Start), pyfmt.Isoformat(a.Window.End)}
		}
		j.t.Accepted = acc.Has(*j.row.EmbedText, j.t.Ref)
		if temporal.HasCJK(*j.row.EmbedText) {
			cjkJobs = append(cjkJobs, j)
			cjk = append(cjk, oracle.BatchCall{Fn: "temporal.extract_period",
				Args: map[string]any{"query": pyfmt.Lower(*j.row.EmbedText), "ref": j.t.Ref}})
		}
	}
	if len(cjk) > 0 {
		res, err := pool.CallMany(ctx, cjk, 50)
		if err != nil {
			return nil, err
		}
		for i, j := range cjkJobs {
			if res[i].Err != nil {
				return nil, fmt.Errorf("%s: %w", j.row.ID, res[i].Err)
			}
			var ep extractPeriodOut
			if err := json.Unmarshal(res[i].Raw, &ep); err != nil {
				return nil, fmt.Errorf("%s: extract_period: %w", j.row.ID, err)
			}
			j.t.Chinese = ep.Chinese
		}
	}
	return temps, nil
}

func writeExpectedDeviated(path string, rows []*recallcmp.Row, temps map[string]*recallcmp.Temporal) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	for _, r := range rows {
		if t := temps[r.ID]; t.ExpectedDeviated() {
			if err := enc.Encode(map[string]any{"id": r.ID, "query": r.EmbedText, "ref": t.Ref,
				"accepted": t.Accepted, "chinese": t.Chinese}); err != nil {
				return err
			}
		}
	}
	return os.WriteFile(path, b.Bytes(), 0o644)
}

func recallCompareInner(ctx context.Context, tl *tools, prof *proc.Profile, rep *recallcmp.Report, sides []*recallSide,
	rows []*recallcmp.Row, temps map[string]*recallcmp.Temporal, archive, outDir string, start time.Time, goBinFlag,
	recordings, corpus, session, locale string, dropIdx bool, sets map[string]string, opts recallcmp.Options, record string,
	gold *RecallGolden) (err error) {
	clockFile := filepath.Join(outDir, "clock.txt")
	if err := clock.WriteFile(clockFile, start); err != nil {
		return err
	}
	pre := &proc.Preload{Lib: tl.Faketime, Shim: tl.Shim, ClockFile: clockFile}
	pgPort, err := pgctl.FreePort()
	if err != nil {
		return err
	}
	pgCfg := pgctl.Config{BinDir: tl.PGBin, DataDir: filepath.Join(outDir, "pgdata"),
		ConfFile: filepath.Join(tl.Root, "harness", "pg", "postgresql.exact.conf"), Port: pgPort, Locale: locale,
		LogPath: filepath.Join(outDir, "postgres.log"), Preload: pre, Settings: recallcmp.LogSettings(outDir)}
	if err := pgctl.Initdb(ctx, pgCfg); err != nil {
		return err
	}
	pg, err := pgctl.Start(ctx, pgCfg)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, pg.Stop(), os.RemoveAll(pgCfg.DataDir))
	}()
	if err := pgRestore(ctx, tl.PGBin, pg.DatabaseURL(), archive, filepath.Join(outDir, "pg_restore.log")); err != nil {
		return err
	}
	db, err := pgx.Connect(ctx, pg.DatabaseURL()+"?application_name="+recallcmp.MarkerApp)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close(context.Background()) }()
	schema := prof.Vals["HINDSIGHT_API_DATABASE_SCHEMA"]
	if schema == "" {
		schema = "public"
	}
	if dropIdx {
		n, err := dropVectorIndexes(ctx, db, schema)
		if err != nil {
			return err
		}
		rep.Extra["dropped_vector_indexes"] = n
	}
	if _, err := db.Exec(ctx, "ANALYZE"); err != nil {
		return fmt.Errorf("analyze: %w", err)
	}
	settings := map[string]string{}
	for _, s := range []string{"synchronize_seqscans", "max_parallel_workers_per_gather", "autovacuum", "jit", "log_statement"} {
		var v string
		if err := db.QueryRow(ctx, "SHOW "+s).Scan(&v); err != nil {
			return err
		}
		settings[s] = v
	}
	rep.Extra["pg_settings"] = settings
	nmod := map[string]map[string]int64{}
	if nmod["after_analyze"], err = nModSinceAnalyze(ctx, db, schema); err != nil {
		return err
	}
	rep.Extra["n_mod_since_analyze"] = nmod

	proxy, err := replay.New(replay.Options{Store: replay.Store{Root: recordings, Corpus: corpus}, Mode: replay.ModeReplay,
		RunDir: outDir})
	if err != nil {
		return err
	}
	defer func() {
		st := proxy.Stats()
		rep.Extra["proxy"] = st
		if n := len(proxy.Misses()); n > 0 {
			err = errors.Join(err, fmt.Errorf("hsreplay: %d misses (see %s)", n, filepath.Join(outDir, "misses.jsonl")))
		}
		err = errors.Join(err, proxy.Close())
	}()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	hs := &http.Server{Handler: proxy.Handler()}
	go func() { _ = hs.Serve(ln) }()
	defer func() { _ = hs.Close() }()
	proxyURL := "http://" + ln.Addr().String()

	var goBin, flash string
	for _, s := range sides {
		if s.kind == kindGo && goBin == "" {
			if goBin, err = tl.goBinary(ctx, goBinFlag); err != nil {
				return err
			}
		}
	}
	if flash, err = tl.flashrankCache(); err != nil {
		return err
	}
	for _, s := range sides {
		if s.kind == kindGolden {
			continue
		}
		port, err := pgctl.FreePort()
		if err != nil {
			return err
		}
		env, err := prof.Expand(map[string]string{
			"HSRUN_PORT": strconv.Itoa(port), "HSRUN_DATABASE_URL": pg.DatabaseURL() + "?application_name=" + s.app,
			"HSRUN_PROXY_URL": proxyURL, "HSRUN_FLASHRANK_CACHE": flash,
		})
		if err != nil {
			return err
		}
		env = applyOverrides(env, sets)
		proxy.ServerStart()
		if s.srv, err = tl.startSUT(ctx, sutSpec{Kind: s.kind, Name: s.app, Dir: outDir, Env: env, Port: port, Pre: pre,
			GoBin: goBin, Maintenance: prof.Meta("MAINTENANCE")}); err != nil {
			return fmt.Errorf("%s: %w", s.app, err)
		}
		fmt.Printf("recall-compare: %s (%s) on %s\n", s.app, s.kind, s.srv.BaseURL)
	}
	stopped := false
	stopServers := func() error {
		if stopped {
			return nil
		}
		stopped = true
		var errs []error
		for _, s := range sides {
			if s.srv != nil {
				errs = append(errs, s.srv.Stop())
			}
		}
		return errors.Join(errs...)
	}
	defer func() { err = errors.Join(err, stopServers()) }()
	if err := proxy.StartSession(session, replay.ModeReplay); err != nil {
		return err
	}
	if nmod["servers_started"], err = nModSinceAnalyze(ctx, db, schema); err != nil {
		return err
	}

	client := &http.Client{Timeout: 15 * time.Minute}
	results := make([][2]*recallcmp.Side, len(rows))
	progress := clock.MonoNow()
	for i, r := range rows {
		if err := execAll(ctx, db, r.Setup); err != nil {
			return fmt.Errorf("setup %s: %w", r.ID, err)
		}
		if _, err := db.Exec(ctx, recallcmp.MarkerSQL(r.ID)); err != nil {
			return fmt.Errorf("marker %s: %w", r.ID, err)
		}
		for k, s := range sides {
			if s.kind == kindGolden {
				results[i][k] = &recallcmp.Side{Resp: gold.response(r.ID)}
				continue
			}
			resp, err := sendRow(ctx, client, pg.DatabaseURL(), schema, filepath.Join(outDir, s.app+".log"), s.srv.BaseURL, r)
			if err != nil {
				return fmt.Errorf("%s %s: %w", s.app, r.ID, err)
			}
			results[i][k] = &recallcmp.Side{Resp: resp}
		}
		if err := execAll(ctx, db, r.Teardown); err != nil {
			return fmt.Errorf("teardown %s: %w", r.ID, err)
		}
		if clock.Since(progress) > 30*time.Second {
			fmt.Printf("recall-compare: %d/%d requests\n", i+1, len(rows))
			progress = clock.MonoNow()
		}
	}
	if nmod["after_requests"], err = nModSinceAnalyze(ctx, db, schema); err != nil {
		return err
	}
	for _, t := range recallTablesStats {
		if a, b := nmod["servers_started"][t], nmod["after_requests"][t]; a != b {
			rep.StatsMoved = append(rep.StatsMoved, fmt.Sprintf("%s %d -> %d", t, a, b))
		}
	}
	for k, s := range sides {
		if s.srv == nil {
			continue
		}
		if exit := s.srv.ExitErr(); exit != nil {
			return fmt.Errorf("side %d (%s) died during the run: %w", k, s.app, exit)
		}
	}
	if err := stopServers(); err != nil {
		return err
	}
	if _, err := db.Exec(ctx, recallcmp.MarkerSQL(recallcmp.EndMarker)); err != nil {
		return err
	}
	lg, err := waitRecallLog(ctx, filepath.Join(outDir, recallcmp.LogJSON), pgctl.DefaultDatabase, []string{sides[0].app, sides[1].app})
	if err != nil {
		return err
	}
	if err := writeRecallResults(outDir, rep, rows, results, lg, temps, sides, opts); err != nil {
		return err
	}
	if record != "" {
		return recordHTTP(record, RecallGolden{Profile: prof.Name, Snapshot: rep.Snapshot, T0: clock.Format(start), Set: sets},
			rows, results, temps)
	}
	return nil
}

func writeRecallResults(outDir string, rep *recallcmp.Report, rows []*recallcmp.Row, results [][2]*recallcmp.Side,
	lg *recallcmp.Log, temps map[string]*recallcmp.Temporal, sides []*recallSide, opts recallcmp.Options) error {
	f, err := os.Create(filepath.Join(outDir, "requests.jsonl"))
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	diffDir := filepath.Join(outDir, "diffs")
	for i, r := range rows {
		a, b := results[i][0], results[i][1]
		if rep.Mode != recallcmp.ModeGolden {
			a.SQL = lg.Requests[r.ID][sides[0].app]
			b.SQL = lg.Requests[r.ID][sides[1].app]
		}
		found := rep.Add(r, a, b, temps[r.ID], opts)
		if err := enc.Encode(map[string]any{"id": r.ID, "status": [2]int{a.Resp.Status, b.Resp.Status},
			"sql": [2]int{len(a.SQL), len(b.SQL)}, "analyzer_path": r.AnalyzerPath, "temporal": temps[r.ID],
			"findings": found}); err != nil {
			_ = f.Close()
			return err
		}
		if recallcmp.Differs(found) {
			if err := writeDiff(diffDir, r.ID, a, b); err != nil {
				_ = f.Close()
				return err
			}
		}
	}
	if rep.Mode != recallcmp.ModeGolden {
		rep.AddLLM(lg.LLMRows[sides[0].app], lg.LLMRows[sides[1].app])
	}
	if err := w.Flush(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func writeDiff(dir, id string, a, b *recallcmp.Side) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	name := strings.NewReplacer("/", "_", string(os.PathSeparator), "_").Replace(id)
	for k, s := range []*recallcmp.Side{a, b} {
		v := map[string]any{"status": s.Resp.Status, "body": string(s.Resp.Body), "sql": s.SQL}
		if err := writeFile(filepath.Join(dir, name+"."+string(rune('a'+k))+".json"), v); err != nil {
			return err
		}
	}
	return nil
}

func postRecall(ctx context.Context, c *http.Client, url, body string) (recallcmp.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return recallcmp.Response{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return recallcmp.Response{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return recallcmp.Response{Status: resp.StatusCode, Body: b}, err
}

func dropVectorIndexes(ctx context.Context, db *pgx.Conn, schema string) (int, error) {
	rows, err := db.Query(ctx, "SELECT indexname FROM pg_indexes WHERE schemaname = $1 AND indexname LIKE 'idx_mu_emb_%' ORDER BY indexname", schema)
	if err != nil {
		return 0, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	for _, n := range names {
		if _, err := db.Exec(ctx, "DROP INDEX "+pgx.Identifier{schema, n}.Sanitize()); err != nil {
			return 0, err
		}
	}
	return len(names), nil
}

func nModSinceAnalyze(ctx context.Context, db *pgx.Conn, schema string) (map[string]int64, error) {
	rows, err := db.Query(ctx, "SELECT relname, n_mod_since_analyze FROM pg_stat_user_tables WHERE schemaname = $1 AND relname = ANY($2) ORDER BY relname",
		schema, recallTablesStats)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var name string
		var n int64
		if err := rows.Scan(&name, &n); err != nil {
			return nil, err
		}
		out[name] = n
	}
	return out, rows.Err()
}

func waitRecallLog(ctx context.Context, path, database string, apps []string) (*recallcmp.Log, error) {
	deadline := clock.MonoNow().Add(60 * time.Second)
	for {
		lg, err := recallcmp.ParseLog(path, database, apps)
		if err == nil {
			return lg, nil
		}
		if !errors.Is(err, recallcmp.ErrNoEndMarker) || clock.Since(deadline) > 0 {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}
