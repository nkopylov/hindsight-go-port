package pg

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
)

const (
	planDim       = 1536
	planBank      = "p36-bank"
	planBankRows  = 30000
	planOtherRows = 20000
	planOthers    = 4
	planApp       = "hs-go-p36"
)

func planAdminURL(t *testing.T) string {
	t.Helper()
	u := os.Getenv("HS_PG_URL")
	if u == "" {
		t.Skip("HS_PG_URL=<postgres URL> runs the recall plan and exec-mode tests")
	}
	return u
}

// planDB creates a fresh database next to admin, brings schemas to the 1.3.0 layout at planDim and
// returns its URL; the database is dropped at cleanup.
func planDB(t *testing.T, admin, name string, schemas []string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	ident := pgx.Identifier{name}.Sanitize()
	for _, sql := range []string{"DROP DATABASE IF EXISTS " + ident + " WITH (FORCE)", "CREATE DATABASE " + ident} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if c, err := pgx.Connect(context.Background(), admin); err == nil {
			_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)")
			_ = c.Close(context.Background())
		}
	})
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	if _, err := schema.Startup(ctx, u.String(), schema.Options{Schemas: schemas, Configured: schemas[0], Dim: planDim, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	return u.String()
}

// planFill inserts n world facts with seeded random embeddings into bank (creating the bank row),
// builds the bank's per-bank HNSW indexes and returns its internal id.
func planFill(t *testing.T, ctx context.Context, c *tx.Conn, bank string, n int, seed float64) string {
	t.Helper()
	var internalID string
	if err := c.QueryRow(ctx, "INSERT INTO public.banks (bank_id) VALUES ($1) RETURNING internal_id::text", bank).Scan(&internalID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, "SET maintenance_work_mem = '512MB'"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, "SELECT setseed($1)", seed); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, fmt.Sprintf(`INSERT INTO public.memory_units (bank_id, text, fact_type, embedding, occurred_start, mentioned_at)
SELECT $1, 'fact ' || g || ' alpha beta gamma', 'world',
       (SELECT array_agg(random()::real - 0.5) FROM generate_series(1, %d) d WHERE g > 0)::vector,
       timestamptz '2024-01-01' + g * interval '1 hour', timestamptz '2024-01-01' + g * interval '1 hour'
FROM generate_series(1, $2::int) g`, planDim), bank, n); err != nil {
		t.Fatal(err)
	}
	if err := c.Transaction(ctx, func(ctx context.Context) error {
		return schema.CreateBankVectorIndexes(ctx, c, "public", bank, internalID)
	}); err != nil {
		t.Fatal(err)
	}
	return internalID
}

func planVector(seed int) string {
	parts := make([]string, planDim)
	x := uint64(seed)*2862933555777941757 + 3037000493
	for i := range parts {
		x = x*6364136223846793005 + 1442695040888963407
		parts[i] = fmt.Sprintf("%.6f", float64(x>>40)/float64(1<<24)-0.5)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// planPool is the server's pool on dbURL, its connections named planApp.
func planPool(t *testing.T, dbURL string) (*pool.Pool, *config.StaticConfig) {
	t.Helper()
	cfg, err := config.Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("application_name", planApp)
	u.RawQuery = q.Encode()
	opts := pool.OptionsFromConfig(&cfg.Static, u.String(), "p36-model")
	opts.MinSize, opts.MaxSize = 1, 4
	p, err := pool.Open(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p, &cfg.Static
}

func semanticStatement(t *testing.T, ctx context.Context, bank string) Statement {
	t.Helper()
	st, err := New(fq.Names{Configured: "public"}).SemanticBM25SQL(ctx, SemanticBM25Query{
		QueryEmbedding: planVector(1),
		BankID:         bank,
		FactTypes:      []string{"world"},
		Limit:          20,
		MinSimilarity:  0.3,
		SemanticFetch:  20,
	})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestRecallUsesPerBankIndex(t *testing.T) {
	admin := planAdminURL(t)
	ctx := context.Background()
	dbURL := planDB(t, admin, "hs_p36_plan", []string{"public"})
	raw, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close(ctx) }()
	c := tx.New(raw, 0)
	internalID := planFill(t, ctx, c, planBank, planBankRows, 0.36)
	for i := range planOthers {
		planFill(t, ctx, c, fmt.Sprintf("p36-other-%d", i), planOtherRows/planOthers, 0.1*float64(i+1))
	}
	if _, err := c.Exec(ctx, "ANALYZE public.memory_units"); err != nil {
		t.Fatal(err)
	}
	index := schema.BankIndexName("worl", internalID)
	st := semanticStatement(t, ctx, planBank)

	p, _ := planPool(t, dbURL)
	pc, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Release()
	rows, err := queryRecall(ctx, pc.Conn, Statement{SQL: "EXPLAIN (FORMAT JSON) " + st.SQL, Args: st.Args})
	if err != nil {
		t.Fatal(err)
	}
	nodes, indexes, err := explainPlan(rows)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(indexes, index) {
		t.Errorf("recall exec mode: the semantic arm plan (%v, indexes %v) does not use %s", nodes, indexes, index)
	}

	if _, err := raw.Exec(ctx, "PREPARE p36_generic AS "+st.SQL, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(ctx, "SET plan_cache_mode = force_generic_plan", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	generic := fmt.Sprintf("EXPLAIN (FORMAT JSON) EXECUTE p36_generic('%s', '%s')", st.Args[0], st.Args[1])
	rows, err = raw.Query(ctx, generic, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		t.Fatal(err)
	}
	genericNodes, genericIndexes, err := explainPlan(rows)
	if err != nil {
		t.Fatal(err)
	}
	if len(genericNodes) == 0 || slices.Contains(genericIndexes, index) {
		t.Errorf("negative control: the generic plan (%v, indexes %v) also uses %s, so the test cannot tell custom from generic plans", genericNodes, genericIndexes, index)
	}
	t.Logf("custom plan %v uses %s; generic plan %v uses %v", nodes, index, genericNodes, genericIndexes)
}

// explainPlan reads one EXPLAIN (FORMAT JSON) result: the node types in depth-first order and the
// indexes the plan scans.
func explainPlan(rows pgx.Rows) (nodes, indexes []string, err error) {
	defer rows.Close()
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			if n, ok := x["Node Type"].(string); ok {
				nodes = append(nodes, n)
			}
			if n, ok := x["Index Name"].(string); ok {
				indexes = append(indexes, n)
			}
			walk(x["Plan"])
			walk(x["Plans"])
		}
	}
	for rows.Next() {
		var v any
		if err := rows.Scan(&v); err != nil {
			return nil, nil, err
		}
		walk(v)
	}
	return nodes, indexes, rows.Err()
}

func TestRecallSessionGUCs(t *testing.T) {
	admin := planAdminURL(t)
	ctx := context.Background()
	dbURL := planDB(t, admin, "hs_p36_gucs", []string{"public"})
	p, _ := planPool(t, dbURL)
	want := [][2]string{
		{"hnsw.ef_search", "200"},
		{"hnsw.iterative_scan", "strict_order"},
		{"hnsw.max_scan_tuples", "4000"},
		{"jit", "off"},
	}
	for round := range 2 {
		pc, err := p.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fetchRecall(ctx, pc.Conn, semanticStatement(t, ctx, planBank)); err != nil {
			t.Fatal(err)
		}
		for _, w := range want {
			var got string
			if err := pc.QueryRow(ctx, "SHOW "+w[0]).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != w[1] {
				t.Errorf("acquire %d: SHOW %s = %q, want %q", round, w[0], got, w[1])
			}
		}
		pc.Release()
	}
}

// logEntry is one line of the server's jsonlog output.
type logEntry struct {
	App     string `json:"application_name"`
	Message string `json:"message"`
}

func TestRecallUnnamedStatements(t *testing.T) {
	planAdminURL(t)
	bin, err := pgctl.FindBinDir()
	if err != nil {
		t.Fatal(err)
	}
	port, err := pgctl.FreePort()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	logDir := filepath.Join(dir, "log")
	cfg := pgctl.Config{BinDir: bin, DataDir: filepath.Join(dir, "data"), Port: port, LogPath: filepath.Join(dir, "postgres.log"),
		ConfFile: filepath.Join(dbtest.RepoRoot(), "harness", "pg", "postgresql.exact.conf"),
		Settings: []string{"logging_collector=on", "log_destination=jsonlog", "log_directory=" + logDir,
			"log_filename=sql.log", "log_rotation_age=0", "log_rotation_size=0", "log_statement=all", "log_parameter_max_length=-1"}}
	ctx := context.Background()
	if err := pgctl.Initdb(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	srv, err := pgctl.Start(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Stop() })
	dbURL := planDB(t, srv.DatabaseURL(), "hs_p36_log", []string{"public"})

	raw, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	c := tx.New(raw, 0)
	planFill(t, ctx, c, planBank, 300, 0.36)
	if _, err := c.Exec(ctx, "ANALYZE public.memory_units"); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close(ctx)

	p, st := planPool(t, dbURL)
	words := make([]string, 40)
	for i := range words {
		words[i] = fmt.Sprintf("word%02d", i)
	}
	words[0], words[1] = "alpha", "beta"
	window := &temporal.Window{Start: time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC), End: time.Date(2024, 1, 9, 0, 0, 0, 0, time.UTC)}
	q := recall.UnifiedQuery{
		BankID:                    planBank,
		FactTypes:                 []string{"world", "experience"},
		QueryEmbedding:            planVector(2),
		QueryText:                 strings.Join(words, " "),
		Limit:                     50,
		TemporalWindow:            window,
		TemporalSemanticThreshold: -1,
		EnableTextSearch:          true,
	}
	if _, err := New(fq.Names{Configured: "public"}).RecallUnified(ctx, recall.NewBudgetedPool(p, recall.DefaultConnectionBudget), st, q, nil); err != nil {
		t.Fatal(err)
	}
	pc, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pc.Exec(ctx, "SELECT 'p36-end'"); err != nil {
		t.Fatal(err)
	}
	pc.Release()

	entries := readJSONLog(t, filepath.Join(logDir, "sql.json"), "p36-end")
	recallStmts, named := 0, 0
	kinds := map[string]int{}
	for _, e := range entries {
		if e.App != planApp {
			continue
		}
		m := e.Message
		isRecall := strings.Contains(m, "memory_units") || strings.Contains(m, "pg_stats")
		if strings.HasPrefix(m, "execute ") && !strings.HasPrefix(m, "execute <unnamed>: ") {
			named++
			t.Errorf("named statement: %.200s", m)
		}
		if !isRecall || strings.HasPrefix(m, "statement: INSERT") || strings.Contains(m, "INSERT INTO public.memory_units") {
			continue
		}
		recallStmts++
		if !strings.HasPrefix(m, "execute <unnamed>: ") {
			t.Errorf("recall statement not sent as an unnamed extended-protocol statement: %.200s", m)
			continue
		}
		switch body := strings.TrimPrefix(m, "execute <unnamed>: "); {
		case strings.Contains(body, "pg_stats"):
			kinds["term_df"]++
		case strings.Contains(body, "'bm25' AS source"):
			kinds["semantic_bm25"]++
		case strings.Contains(body, "'semantic' AS source"):
			kinds["semantic"]++
		default:
			kinds["temporal"]++
		}
	}
	for _, k := range []string{"term_df", "semantic_bm25", "temporal"} {
		if kinds[k] == 0 {
			t.Errorf("no %s statement in the log (kinds %v): the test did not exercise that path", k, kinds)
		}
	}
	t.Logf("%d recall statements, all execute <unnamed> (%v); %d named", recallStmts, kinds, named)
}

// readJSONLog waits until the collector has written a line containing marker and returns all lines.
func readJSONLog(t *testing.T, path, marker string) []logEntry {
	t.Helper()
	for range 100 {
		raw, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(raw), marker) {
			var out []logEntry
			sc := bufio.NewScanner(strings.NewReader(string(raw)))
			sc.Buffer(make([]byte, 1<<20), 1<<26)
			for sc.Scan() {
				var e logEntry
				if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
					t.Fatalf("%s: %v", path, err)
				}
				out = append(out, e)
			}
			if err := sc.Err(); err != nil {
				t.Fatal(err)
			}
			return out
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s: marker %q not written within 10 s", path, marker)
	return nil
}

func goldenStatementSQL(t *testing.T) []string {
	t.Helper()
	seen := map[string]bool{}
	var out []string
	for _, g := range goldenGrids {
		files, err := filepath.Glob(filepath.Join(goldenSQLDir, g.name, "*.json"))
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(files)
		for _, f := range files {
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			var chunk []goldenCase
			if err := json.Unmarshal(raw, &chunk); err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			for _, c := range chunk {
				for _, s := range c.Statements {
					if !seen[s.SQL] {
						seen[s.SQL] = true
						out = append(out, s.SQL)
					}
				}
			}
		}
	}
	return out
}

func TestRecallParamOIDs(t *testing.T) {
	admin := planAdminURL(t)
	ctx := context.Background()
	dbURL := planDB(t, admin, "hs_p36_oids", []string{"public", "tenant_a", "hs_t2"})
	sqls := goldenStatementSQL(t)
	if len(sqls) < 1000 {
		t.Fatalf("only %d distinct golden statements", len(sqls))
	}
	raw, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close(ctx) }()
	goOIDs := make([][]uint32, len(sqls))
	for i, sql := range sqls {
		sd, err := raw.PgConn().Prepare(ctx, "", sql, nil)
		if err != nil {
			t.Fatalf("prepare golden statement %d: %v\n%.300s", i, err, sql)
		}
		goOIDs[i] = sd.ParamOIDs
	}

	orc := oracletest.Pool(t, oracle.Options{Procs: 1, Timeout: 10 * time.Minute})
	const batch = 500
	mismatches := 0
	params := 0
	for start := 0; start < len(sqls); start += batch {
		end := min(start+batch, len(sqls))
		var py [][]uint32
		if err := orc.CallInto(ctx, "recall.param_oids", map[string]any{"dsn": dbURL, "sqls": sqls[start:end]}, &py); err != nil {
			t.Fatal(err)
		}
		for i, want := range py {
			got := goOIDs[start+i]
			params += len(got)
			if !slices.Equal(got, want) {
				mismatches++
				if mismatches <= 10 {
					t.Errorf("statement %d: go %v, asyncpg %v\n%.300s", start+i, got, want, sqls[start+i])
				}
			}
		}
	}
	t.Logf("%d distinct golden statements, %d parameters, %d mismatches", len(sqls), params, mismatches)
}
