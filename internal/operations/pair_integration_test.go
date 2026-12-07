//go:build integration

package operations_test

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/harness/dump"
	"github.com/nkopylov/hindsight-go-port/internal/harness/httpdiff"
	"github.com/nkopylov/hindsight-go-port/internal/harness/invariants"
)

var obsDir = flag.String("obs", "", "write every replayed exchange to this directory for specdiff")

// pairEnv is a test's view of the two servers hsrun pair started: Python on side A, Go on B,
// each with its own database under one clock file.
type pairEnv struct {
	a, b       *httpdiff.Side
	dbA, dbB   string
	clockFile  string
	t0         time.Time
	dumpCfg    *dump.Config
	suite      *invariants.Suite
	rules      []httpdiff.Rule
	httpClient *http.Client
	obs        httpdiff.Report
}

func newPairEnv(t *testing.T) *pairEnv {
	t.Helper()
	for _, k := range []string{"HSRUN_A_URL", "HSRUN_B_URL", "HSRUN_A_DATABASE_URL", "HSRUN_B_DATABASE_URL", "HSRUN_T0"} {
		if os.Getenv(k) == "" {
			t.Skipf("%s unset: run under hsrun pair", k)
		}
	}
	if os.Getenv("HSRUN_A_KIND") != "python" {
		t.Skip("side A must be the Python reference")
	}
	t0, err := clock.Parse(os.Getenv("HSRUN_T0"))
	if err != nil {
		t.Fatal(err)
	}
	root := dbtest.RepoRoot()
	cfg, err := dump.LoadConfig(filepath.Join(root, "harness", "dump", "tables.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	suite, err := invariants.LoadSuite(filepath.Join(root, "harness", "sql"))
	if err != nil {
		t.Fatal(err)
	}
	rules, err := httpdiff.LoadRules(filepath.Join(root, "docs", "unstable-orders.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	p := &pairEnv{
		a:         &httpdiff.Side{Name: "A", Kind: os.Getenv("HSRUN_A_KIND"), BaseURL: os.Getenv("HSRUN_A_URL")},
		b:         &httpdiff.Side{Name: "B", Kind: os.Getenv("HSRUN_B_KIND"), BaseURL: os.Getenv("HSRUN_B_URL")},
		dbA:       os.Getenv("HSRUN_A_DATABASE_URL"),
		dbB:       os.Getenv("HSRUN_B_DATABASE_URL"),
		clockFile: os.Getenv("HSRUN_CLOCK_FILE"),
		t0:        t0, dumpCfg: cfg, suite: suite, rules: rules,
		httpClient: httpdiff.NewClient(),
	}
	if *obsDir != "" {
		t.Cleanup(func() {
			if err := p.obs.Write(filepath.Join(*obsDir, t.Name())); err != nil {
				t.Error(err)
			}
		})
	}
	return p
}

func (p *pairEnv) advance(t *testing.T, step int) {
	t.Helper()
	if p.clockFile == "" {
		return
	}
	if err := clock.WriteFile(p.clockFile, p.t0.Add(time.Duration(step)*time.Minute)); err != nil {
		t.Fatal(err)
	}
}

type testEntry struct {
	id, method, path, body string
	headers                map[string]string
	ignore                 []string
}

func te(id, method, path, body string) *testEntry {
	return &testEntry{id: id, method: method, path: path, body: body}
}

func (p *pairEnv) replay(t *testing.T, ctx context.Context, step string, entries ...*testEntry) {
	t.Helper()
	es := make([]*httpdiff.Entry, len(entries))
	for i, e := range entries {
		es[i] = &httpdiff.Entry{ID: step + "-" + e.id, Method: e.method, Path: e.path, Headers: e.headers, Ignore: e.ignore,
			Source: "scenario:" + step + "-" + e.id}
		if e.body != "" {
			es[i].JSON = json.RawMessage(e.body)
		}
	}
	rep, err := httpdiff.Run(ctx, &httpdiff.Config{A: p.a, B: p.b, Entries: es, T0: p.t0, Rules: p.rules, Client: p.httpClient})
	if err != nil {
		t.Fatal(err)
	}
	p.obs.Requests += rep.Requests
	p.obs.Observations = append(p.obs.Observations, rep.Observations...)
	if rep.Differing > 0 {
		t.Fatalf("%s: %d of %d responses differ\n%s", step, rep.Differing, rep.Requests, rep.Text())
	}
}

// send is one request to one side; it returns the status and body.
func (p *pairEnv) send(t *testing.T, ctx context.Context, base, method, path, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.httpClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (p *pairEnv) connect(t *testing.T, ctx context.Context, url string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func (p *pairEnv) exec(t *testing.T, ctx context.Context, sql string, args ...any) {
	t.Helper()
	for _, u := range []string{p.dbA, p.dbB} {
		conn, err := pgx.Connect(ctx, u)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(ctx, sql, args...)
		_ = conn.Close(ctx)
		if err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
}

// copyOperations replaces side B's async_operations rows of the banks with side A's.
func (p *pairEnv) copyOperations(t *testing.T, ctx context.Context, banks ...string) {
	t.Helper()
	a, b := p.connect(t, ctx, p.dbA), p.connect(t, ctx, p.dbB)
	var buf bytes.Buffer
	quoted := "'" + strings.Join(banks, "','") + "'"
	if _, err := a.PgConn().CopyTo(ctx, &buf, "COPY (SELECT * FROM public.async_operations WHERE bank_id IN ("+quoted+")) TO STDOUT"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Exec(ctx, "DELETE FROM public.async_operations WHERE bank_id IN ("+quoted+")"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.PgConn().CopyFrom(ctx, &buf, "COPY public.async_operations FROM STDIN"); err != nil {
		t.Fatal(err)
	}
}

func (p *pairEnv) dump(t *testing.T, ctx context.Context, url string) *dump.Result {
	t.Helper()
	d, err := dump.Dump(ctx, p.connect(t, ctx, url), dump.Options{Schema: "public", T0: p.t0, Config: p.dumpCfg})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// check compares both databases (hsdump) and runs the invariants on each side.
func (p *pairEnv) check(t *testing.T, ctx context.Context, step string) {
	t.Helper()
	rep, err := dump.Diff(p.dump(t, ctx, p.dbA), p.dump(t, ctx, p.dbB), p.dumpCfg)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Empty() {
		t.Fatalf("%s: dumps differ\n%s", step, rep.String())
	}
	var indexes int
	if err := p.connect(t, ctx, p.dbA).QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname = 'public' AND indexname LIKE 'idx\_mu\_emb\_%'`).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	for _, side := range []struct{ name, url string }{{"A", p.dbA}, {"B", p.dbB}} {
		ir, err := invariants.Run(ctx, p.connect(t, ctx, side.url), p.suite, invariants.Options{VectorIndexes: indexes > 0, Schemas: []string{"public"}})
		if err != nil {
			t.Fatal(err)
		}
		if !ir.OK {
			var b bytes.Buffer
			_ = ir.WriteText(&b)
			t.Fatalf("%s: invariants on %s:\n%s", step, side.name, b.String())
		}
	}
}
