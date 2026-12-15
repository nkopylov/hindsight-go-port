// Command schemagate is the schema gate G1.3 (plan phase 1 §5) on a throwaway PG 18.7 cluster:
//
//	(а) {py, go} × {384, 1536} × {public, public then tenant_a} × {no bank, 1 bank, bank created
//	    and deleted}: canonical dumps of the two sides are equal;
//	(б) the reference started on every port-built database applies no revision, reports no
//	    dimension or text-search mismatch and leaves the dump unchanged;
//	(в), (г), (и), familyclaw fingerprint: the internal/db/schema integration tests;
//	(д) reference and port started together on an empty database, 10 runs: both succeed, exactly
//	    one creates the schema, the result is the reference schema;
//	(е) 50 banks created and deleted in parallel by the port: no error escapes, no index is left;
//	    per-bank index definitions equal the reference's;
//	(ж) the session settings test of internal/db/pool;
//	(з) exact, exact-mock and p1-ref-noindex profiles: the port starts, a new bank gets no index
//	    and no vector_index_maintenance row, as in the reference; VECTOR_INDEX_MIN_ROWS=1000 is
//	    refused.
//
//	go run ./tools/schemagate [-matrix full|quick] [-keep] [-run-dir DIR]
//
// With -rehearse-overlay FROM..TO it instead rehearses the migration overlay (rehearse.go).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/schemadump"
	"github.com/nkopylov/hindsight-go-port/internal/harness/schemaref"
)

const (
	tenant   = "tenant_a"
	gateBank = "gate'bank"
	profile  = "p1-ref"
)

type gate struct {
	root, runDir, pgBin string
	srv                 *pgctl.Server
	r                   *schemaref.Runner
	mu                  sync.Mutex
	failed              []string
	passed              int
}

func main() {
	matrix := flag.String("matrix", "full", "full or quick (1536, public, 1 bank; 2 concurrent runs)")
	keep := flag.Bool("keep", false, "keep the run directory")
	runDir := flag.String("run-dir", "runs/schemagate", "scratch directory (removed first)")
	rehearse := flag.String("rehearse-overlay", "", "FROM..TO: rehearse the overlay in testdata/schema/rehearsal-FROM (e.g. v1.2.1..v1.3.0)")
	flag.Parse()
	if *matrix != "full" && *matrix != "quick" {
		fmt.Fprintln(os.Stderr, "schemagate: -matrix must be full or quick")
		os.Exit(2)
	}
	g := &gate{}
	var err error
	if *rehearse != "" {
		err = g.rehearseOverlay(*rehearse, *runDir)
	} else {
		err = g.run(*matrix == "full", *runDir)
	}
	if err == nil && !*keep && len(g.failed) == 0 {
		_ = os.RemoveAll(g.runDir)
	} else if g.runDir != "" {
		fmt.Printf("schemagate: run directory kept: %s\n", g.runDir)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "schemagate:", err)
		os.Exit(1)
	}
	fmt.Printf("schemagate: %d checks passed, %d failed\n", g.passed, len(g.failed))
	for _, f := range g.failed {
		fmt.Println("  FAIL", f)
	}
	if len(g.failed) > 0 {
		os.Exit(1)
	}
}

func (g *gate) check(cell string, ok bool, format string, args ...any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	msg := cell + ": " + fmt.Sprintf(format, args...)
	if ok {
		g.passed++
		fmt.Println("ok  ", msg)
		return
	}
	g.failed = append(g.failed, msg)
	fmt.Println("FAIL", msg)
}

func (g *gate) run(full bool, runDir string) (err error) {
	ctx := context.Background()
	if err := g.setup(ctx, runDir); err != nil {
		return err
	}
	defer func() { _ = g.srv.Stop() }()

	dims, cells, banks, runs := []int{384, 1536}, [][]string{{"public"}, {"public", tenant}}, []string{"none", "one", "deleted"}, 10
	if !full {
		dims, cells, banks, runs = []int{1536}, [][]string{{"public"}}, []string{"one"}, 2
	}
	steps := []struct {
		name string
		fn   func(context.Context) error
	}{
		{"(а)(б) dump matrix and rollback", func(ctx context.Context) error { return g.matrix(ctx, dims, cells, banks) }},
		{"(в)(г)(и) schema package tests", g.packageTests},
		{"(д) concurrent start", func(ctx context.Context) error { return g.concurrent(ctx, runs) }},
		{"(е) parallel bank create/delete", g.parallelBanks},
		{"(ж) session settings", g.sessionSettings},
		{"(з) profiles without per-bank indexes", g.noIndexProfiles},
	}
	for _, s := range steps {
		fmt.Println("==", s.name)
		start := clock.MonoNow()
		if err := s.fn(ctx); err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
		fmt.Printf("== %s: %.1fs\n", s.name, clock.Since(start).Seconds())
	}
	return nil
}

// setup starts a throwaway cluster in a fresh run directory.
func (g *gate) setup(ctx context.Context, runDir string) (err error) {
	if g.root, err = os.Getwd(); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(g.root, "go.mod")); err != nil {
		return fmt.Errorf("run from the repository root: %w", err)
	}
	if g.pgBin, err = pgctl.FindBinDir(); err != nil {
		return err
	}
	g.runDir = filepath.Join(g.root, runDir)
	if err := os.RemoveAll(g.runDir); err != nil {
		return err
	}
	g.r = &schemaref.Runner{Py: schemaref.RefPython(g.root), Dir: filepath.Join(g.runDir, "py")}
	port, err := pgctl.FreePort()
	if err != nil {
		return err
	}
	cfg := pgctl.Config{BinDir: g.pgBin, DataDir: filepath.Join(g.runDir, "pgdata"), Port: port,
		ConfFile: filepath.Join(g.root, "harness", "pg", "postgresql.exact.conf"), LogPath: filepath.Join(g.runDir, "postgres.log")}
	if err := pgctl.Initdb(ctx, cfg); err != nil {
		return err
	}
	g.srv, err = pgctl.Start(ctx, cfg)
	return err
}

var dbSeq struct {
	sync.Mutex
	n int
}

// db creates an empty database named after its purpose and returns its URL.
func (g *gate) db(ctx context.Context, purpose string) (string, error) {
	dbSeq.Lock()
	dbSeq.n++
	name := fmt.Sprintf("g%03d_%s", dbSeq.n, strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, strings.ToLower(purpose)))
	dbSeq.Unlock()
	if len(name) > 63 {
		name = name[:63]
	}
	conn, err := pgx.Connect(ctx, g.srv.URL("postgres"))
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		return "", err
	}
	return g.srv.URL(name), nil
}

func (g *gate) env(dbURL, profileName string) (schemaref.Env, error) {
	return schemaref.LoadEnv(g.root, profileName, dbURL, filepath.Join(g.runDir, "flashrank"))
}

func (g *gate) canonical(ctx context.Context, dbURL string) (string, error) {
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close(ctx) }()
	banks, err := schemadump.LoadBankNames(ctx, conn)
	if err != nil {
		return "", err
	}
	raw, err := schemadump.Run(ctx, g.pgBin, dbURL)
	if err != nil {
		return "", err
	}
	out, err := schemadump.Canonical(raw, banks)
	return string(out), err
}

func (g *gate) save(name, text string) string {
	path := filepath.Join(g.runDir, name)
	_ = os.WriteFile(path, []byte(text), 0o644)
	return path
}

// build runs one side's startup for each schema, then the bank step on the last schema.
func (g *gate) build(ctx context.Context, side schemaref.Side, dbURL string, dim int, schemas []string, bank string) error {
	env, err := g.env(dbURL, profile)
	if err != nil {
		return err
	}
	for _, s := range schemas {
		if _, err := g.r.Start(ctx, side, env, dbURL, s, dim); err != nil {
			return fmt.Errorf("%s start %s: %w", side, s, err)
		}
	}
	target := schemas[len(schemas)-1]
	if bank == "none" {
		return nil
	}
	if err := g.r.CreateBank(ctx, side, env, dbURL, target, gateBank); err != nil {
		return err
	}
	if bank == "deleted" {
		return g.r.DeleteBank(ctx, side, env, dbURL, target, gateBank)
	}
	return nil
}

var rollbackRe = []string{"Running upgrade", "Embedding dimension mismatch", "Text search mismatch"}

func (g *gate) matrix(ctx context.Context, dims []int, cells [][]string, banks []string) error {
	type job struct {
		dim     int
		schemas []string
		bank    string
	}
	var jobs []job
	for _, d := range dims {
		for _, c := range cells {
			for _, b := range banks {
				jobs = append(jobs, job{d, c, b})
			}
		}
	}
	sem := make(chan struct{}, 4)
	errs := make([]error, len(jobs))
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			errs[i] = g.matrixCell(ctx, j.dim, j.schemas, j.bank)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (g *gate) matrixCell(ctx context.Context, dim int, schemas []string, bank string) error {
	cell := fmt.Sprintf("%d/%s/%s", dim, strings.Join(schemas, "+"), bank)
	dumps := map[schemaref.Side]string{}
	urls := map[schemaref.Side]string{}
	for _, side := range []schemaref.Side{schemaref.Py, schemaref.Go} {
		u, err := g.db(ctx, fmt.Sprintf("a_%s_%s", side, cell))
		if err != nil {
			return err
		}
		urls[side] = u
		if err := g.build(ctx, side, u, dim, schemas, bank); err != nil {
			return fmt.Errorf("%s: %w", cell, err)
		}
		if dumps[side], err = g.canonical(ctx, u); err != nil {
			return err
		}
	}
	same := dumps[schemaref.Py] == dumps[schemaref.Go]
	if !same {
		tag := strings.NewReplacer("/", "_", "+", "_").Replace(cell)
		g.check("(а) "+cell, false, "dumps differ: diff -u %s %s", g.save("py-"+tag+".sql", dumps[schemaref.Py]), g.save("go-"+tag+".sql", dumps[schemaref.Go]))
	} else {
		g.check("(а) "+cell, true, "py and go dumps equal (%d bytes)", len(dumps[schemaref.Go]))
	}
	env, err := g.env(urls[schemaref.Go], profile)
	if err != nil {
		return err
	}
	var bad []string
	for _, s := range schemas {
		res, err := g.r.Start(ctx, schemaref.Py, env, urls[schemaref.Go], s, dim)
		if err != nil {
			bad = append(bad, fmt.Sprintf("reference start on %s failed: %v", s, err))
		}
		for _, needle := range rollbackRe {
			if n := strings.Count(res.Log, needle); n > 0 {
				bad = append(bad, fmt.Sprintf("%s: %d × %q", s, n, needle))
			}
		}
	}
	after, err := g.canonical(ctx, urls[schemaref.Go])
	if err != nil {
		return err
	}
	if after != dumps[schemaref.Go] {
		bad = append(bad, "dump changed")
	}
	g.check("(б) "+cell, len(bad) == 0, "reference on the port's database: %s", orNone(bad))
	return nil
}

func orNone(s []string) string {
	if len(s) == 0 {
		return "0 revisions, no mismatch, dump unchanged"
	}
	return strings.Join(s, "; ")
}

// goTest runs integration tests of one package against the gate's cluster.
func (g *gate) goTest(ctx context.Context, cell, pkg, run string) {
	cmd := exec.CommandContext(ctx, "go", "test", "-count=1", "-tags", "integration", "-run", run, "-v", pkg)
	cmd.Dir = g.root
	cmd.Env = append(os.Environ(), "HS_PG_URL="+g.srv.URL("postgres"))
	out, err := cmd.CombinedOutput()
	var lines []string
	for _, l := range strings.Split(string(out), "\n") {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "--- ") {
			lines = append(lines, t)
		}
	}
	g.check(cell, err == nil, "go test -run '%s' %s: %d results\n      %s", run, pkg, len(lines), strings.Join(lines, "\n      "))
	if err != nil {
		g.save(strings.NewReplacer(" ", "_", "(", "", ")", "").Replace(cell)+".log", string(out))
	}
}

func (g *gate) packageTests(ctx context.Context) error {
	g.goTest(ctx, "(в)(г)(и) schema", "./internal/db/schema", "TestRevisionGuard|TestDimReconcile|TestVerifyOnly|TestVerifyRebuildsIndexes|TestFamilyclawFingerprint")
	return nil
}

func (g *gate) sessionSettings(ctx context.Context) error {
	g.goTest(ctx, "(ж) GUCs", "./internal/db/pool", "TestSessionSettingsVsPython")
	return nil
}

func (g *gate) concurrent(ctx context.Context, runs int) error {
	want, err := os.ReadFile(filepath.Join(g.root, "testdata", "schema", "py-1536.canon.sql"))
	if err != nil {
		return err
	}
	byGo, byPy := 0, 0
	for i := range runs {
		u, err := g.db(ctx, fmt.Sprintf("d_concurrent_%d", i))
		if err != nil {
			return err
		}
		env, err := g.env(u, profile)
		if err != nil {
			return err
		}
		// even runs start both at once; odd runs start the port while the reference migrates
		delay := time.Duration(i%2*(i/2+1)) * 300 * time.Millisecond
		var wg sync.WaitGroup
		var pyRes schemaref.Result
		var pyErr, goErr error
		var goRes schemaref.Result
		wg.Add(2)
		go func() {
			defer wg.Done()
			pyRes, pyErr = g.r.Start(ctx, schemaref.Py, env, u, "public", 1536)
		}()
		go func() {
			defer wg.Done()
			t := time.NewTimer(delay)
			<-t.C
			goRes, goErr = g.r.Start(ctx, schemaref.Go, env, u, "public", 1536)
		}()
		wg.Wait()
		pyMigrated := strings.Contains(pyRes.Log, "Running upgrade")
		goBoot := goRes.Log == "[bootstrap]"
		if goBoot {
			byGo++
		}
		if pyMigrated {
			byPy++
		}
		got, err := g.canonical(ctx, u)
		if err != nil {
			return err
		}
		g.check(fmt.Sprintf("(д) run %d (go +%v)", i+1, delay), pyErr == nil && goErr == nil && goBoot != pyMigrated && got == string(want),
			"py err=%v, go err=%v, created by go=%v py=%v, schema equals py-1536=%v", pyErr, goErr, goBoot, pyMigrated, got == string(want))
	}
	fmt.Printf("     (д) schema created by the port in %d runs, by the reference in %d\n", byGo, byPy)
	return nil
}

const bankIndexDefs = `SELECT regexp_replace(pg_get_indexdef(c.oid), 'idx_mu_emb_([a-z]{4})_[0-9a-f]{16}', 'idx_mu_emb_\1_<uid>')
	FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
	WHERE n.nspname = 'public' AND c.relkind = 'i' AND c.relname LIKE 'idx\_mu\_emb\_%' ORDER BY 1`

func queryStrings(ctx context.Context, dbURL, sql string) ([]string, error) {
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (g *gate) parallelBanks(ctx context.Context) error {
	defs := map[schemaref.Side][]string{}
	for _, side := range []schemaref.Side{schemaref.Py, schemaref.Go} {
		u, err := g.db(ctx, "e_indexdef_"+string(side))
		if err != nil {
			return err
		}
		if err := g.build(ctx, side, u, 1536, []string{"public"}, "one"); err != nil {
			return err
		}
		if defs[side], err = queryStrings(ctx, u, bankIndexDefs); err != nil {
			return err
		}
	}
	g.check("(е) pg_get_indexdef", len(defs[schemaref.Go]) == 3 && slices.Equal(defs[schemaref.Py], defs[schemaref.Go]),
		"py %d / go %d per-bank index definitions, equal=%v", len(defs[schemaref.Py]), len(defs[schemaref.Go]), slices.Equal(defs[schemaref.Py], defs[schemaref.Go]))

	u, err := g.db(ctx, "e_parallel")
	if err != nil {
		return err
	}
	if _, err := schema.Startup(ctx, u, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 1536, RunMigrations: true}); err != nil {
		return err
	}
	p, err := pool.Open(ctx, pool.Options{URL: u, MinSize: 1, MaxSize: 60})
	if err != nil {
		return err
	}
	defer p.Close()
	const n = 50
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bank := fmt.Sprintf("par-%02d", i)
			if errs[i] = schemaref.GoCreateBank(ctx, p, "public", bank, 0); errs[i] == nil {
				errs[i] = schemaref.GoDeleteBank(ctx, p, "public", bank)
			}
		}()
	}
	wg.Wait()
	var failed []string
	for i, e := range errs {
		if e != nil {
			failed = append(failed, fmt.Sprintf("par-%02d: %v", i, e))
		}
	}
	left, err := queryStrings(ctx, u, bankIndexDefs)
	if err != nil {
		return err
	}
	rows, err := queryStrings(ctx, u, "SELECT bank_id FROM public.banks")
	if err != nil {
		return err
	}
	g.check("(е) 50 parallel create+delete", len(failed) == 0 && len(left) == 0 && len(rows) == 0,
		"%d errors escaped %v, %d per-bank indexes and %d banks left", len(failed), failed, len(left), len(rows))
	return nil
}

func (g *gate) noIndexProfiles(ctx context.Context) error {
	const counts = `SELECT (SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relname LIKE 'idx\_mu\_emb\_%')::text || ' indexes, ' ||
		(SELECT count(*) FROM public.async_operations WHERE operation_type = 'vector_index_maintenance')::text || ' vector_index_maintenance rows'`
	for _, prof := range []string{"exact", "exact-mock", "p1-ref-noindex"} {
		got := map[schemaref.Side]string{}
		for _, side := range []schemaref.Side{schemaref.Py, schemaref.Go} {
			u, err := g.db(ctx, fmt.Sprintf("z_%s_%s", side, prof))
			if err != nil {
				return err
			}
			env, err := g.env(u, prof)
			if err != nil {
				return err
			}
			if side == schemaref.Go {
				cfg, err := schemaref.GoConfig(env, "public")
				if err != nil {
					g.check("(з) "+prof, false, "the port refuses the profile: %v", err)
					continue
				}
				if schema.PerBankIndexesEager(cfg.Static.VectorIndexMinRows) {
					g.check("(з) "+prof, false, "VECTOR_INDEX_MIN_ROWS=%d is eager", cfg.Static.VectorIndexMinRows)
				}
			}
			if _, err := g.r.Start(ctx, side, env, u, "public", 1536); err != nil {
				return fmt.Errorf("%s %s: %w", side, prof, err)
			}
			if err := g.r.CreateBank(ctx, side, env, u, "public", gateBank); err != nil {
				return err
			}
			c, err := queryStrings(ctx, u, counts)
			if err != nil {
				return err
			}
			got[side] = c[0]
		}
		want := "0 indexes, 0 vector_index_maintenance rows"
		g.check("(з) "+prof, got[schemaref.Py] == want && got[schemaref.Go] == want, "py: %s; go: %s", got[schemaref.Py], got[schemaref.Go])
	}
	u, err := g.db(ctx, "z_lazy")
	if err != nil {
		return err
	}
	env, err := g.env(u, profile)
	if err != nil {
		return err
	}
	_, err = schemaref.GoConfig(env.With("HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS=1000"), "public")
	var unsupported *config.UnsupportedError
	g.check("(з) VECTOR_INDEX_MIN_ROWS=1000", errors.As(err, &unsupported), "port startup: %v", err)
	return nil
}
