package schema_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema/ddl"
)

// The probe migrations change data and rebuild an index with its own definition, so the catalog
// still verifies; a second run of 0001 would fail on the bank's primary key.
var probeFS = fstest.MapFS{
	"m/README.md":       {Data: []byte("ignored")},
	"m/0003_probe3.sql": {Data: []byte("UPDATE {{.Schema}}.banks SET name = name || '+' WHERE bank_id = 'overlay-probe';\n")},
	"m/0001_probe1.sql": {Data: []byte("SELECT pg_sleep(1);\nINSERT INTO {{.Schema}}.banks (bank_id, name) VALUES ('overlay-probe', 'p');\n")},
	"m/0002_probe2.sql": {Data: []byte(schema.NoTransactionMarker + "\n" +
		"DROP INDEX CONCURRENTLY IF EXISTS {{.Schema}}.idx_chunks_bank_id;\n" +
		"-- same definition; ';' in a comment\n" +
		"CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_chunks_bank_id ON {{.Schema}}.chunks USING btree (bank_id);\n")},
}

func probeOverlay(t testing.TB) *schema.Overlay {
	t.Helper()
	o, err := schema.LoadOverlay(probeFS, "m", ddl.Head)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// baseOverlay is an empty chain: a start with it leaves a schema at the bootstrap revision.
func baseOverlay(t testing.TB) *schema.Overlay {
	t.Helper()
	o, err := schema.LoadOverlay(fstest.MapFS{"m/README.md": {}}, "m", ddl.Head)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestOverlayLoad(t *testing.T) {
	o := probeOverlay(t)
	var files []string
	for _, m := range o.Migrations {
		files = append(files, fmt.Sprintf("%s/%v", m.File, m.NoTransaction))
	}
	if want := []string{"0001_probe1.sql/false", "0002_probe2.sql/true", "0003_probe3.sql/false"}; !slices.Equal(files, want) {
		t.Errorf("order: %v, want %v", files, want)
	}
	if o.Head() != "probe3" {
		t.Errorf("head %s", o.Head())
	}
	for v, want := range map[string]int{ddl.Head: 3, "probe1": 2, "probe3": 0} {
		if ms, ok := o.Pending(v); !ok || len(ms) != want {
			t.Errorf("Pending(%s) = %d, %v; want %d", v, len(ms), ok, want)
		}
	}
	if _, ok := o.Pending("05867433a58c"); ok {
		t.Error("a revision outside the chain is pending")
	}
	for name, fsys := range map[string]fstest.MapFS{
		"gap":       {"m/0001_a.sql": {}, "m/0003_b.sql": {}},
		"dup seq":   {"m/0001_a.sql": {}, "m/0001_b.sql": {}},
		"dup rev":   {"m/0001_a.sql": {}, "m/0002_a.sql": {}},
		"base rev":  {"m/0001_" + ddl.Head + ".sql": {}},
		"bad name":  {"m/1_a.sql": {}},
		"no number": {"m/a.sql": {}},
	} {
		if _, err := schema.LoadOverlay(fsys, "m", ddl.Head); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
	def, err := schema.DefaultOverlay()
	if err != nil || def.Head() != "987888d4c7fa" || len(def.Migrations) != 8 {
		t.Fatalf("embedded chain: %v, %v", def, err)
	}
	for _, m := range def.Migrations {
		if sql, err := ddl.Render(m.Text, ddl.Params{Schema: `"Tenant B"`, Dim: 384}); err != nil || m.NoTransaction ||
			strings.Count(sql, `"Tenant B".`) == 0 || strings.Contains(sql, "{{") {
			t.Errorf("%s: transaction %v, render error %v", m.File, !m.NoTransaction, err)
		}
	}
	reh, err := schema.LoadOverlay(os.DirFS(filepath.Join(dbtest.RepoRoot(), "testdata", "schema", "rehearsal-1.2.1")), "migrations", "05867433a58c")
	if err != nil || reh.Head() != ddl.Head || len(reh.Migrations) != 3 {
		t.Errorf("rehearsal chain: %v, %v", reh, err)
	}
}

func TestOverlaySplitStatements(t *testing.T) {
	for in, want := range map[string][]string{
		"SELECT 1; SELECT 2;":                         {"SELECT 1", "SELECT 2"},
		"SELECT ';'; SELECT \"a;b\" FROM t":           {"SELECT ';'", "SELECT \"a;b\" FROM t"},
		"SELECT 'it''s; x';":                          {"SELECT 'it''s; x'"},
		"-- a; b\nSELECT 1; /* c; d */ SELECT 2;\n":   {"-- a; b\nSELECT 1", "/* c; d */ SELECT 2"},
		"DO $$ BEGIN PERFORM 1; END $$; SELECT $1;":   {"DO $$ BEGIN PERFORM 1; END $$", "SELECT $1"},
		"CREATE FUNCTION f() AS $fn$ a; $x$ b; $fn$;": {"CREATE FUNCTION f() AS $fn$ a; $x$ b; $fn$"},
		"\n-- only a comment;\n;\n":                   nil,
	} {
		if got := schema.SplitStatements(in); !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

type overlayDB struct {
	t     *testing.T
	admin string
}

func (d overlayDB) create(name string) string {
	d.t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, d.admin)
	if err != nil {
		d.t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)"); err != nil {
		d.t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+ident); err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() {
		if c, err := pgx.Connect(context.Background(), d.admin); err == nil {
			_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)")
			_ = c.Close(context.Background())
		}
	})
	u, err := url.Parse(d.admin)
	if err != nil {
		d.t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func query(t testing.TB, dbURL, sql string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var out string
	if err := conn.QueryRow(ctx, sql).Scan(&out); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return out
}

func fingerprint(t testing.TB, dbURL string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	fp, _, err := catalog.Fingerprint(ctx, conn, "public")
	if err != nil {
		t.Fatal(err)
	}
	return fp
}

const probeState = `SELECT (SELECT version_num FROM public.alembic_version) || ' ' ||
	coalesce((SELECT string_agg(name, ',') FROM public.banks WHERE bank_id = 'overlay-probe'), '-')`

func startOverlay(dbURL string, o *schema.Overlay) ([]schema.Action, []string, error) {
	var applied []string
	a, err := schema.Startup(context.Background(), dbURL, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 1536,
		RunMigrations: true, Overlay: o, OnApply: func(_, file string) { applied = append(applied, file) }})
	return a, applied, err
}

func TestOverlayApply(t *testing.T) {
	d := overlayDB{t, dbtest.URL(t)}
	o := probeOverlay(t)
	check := func(name, u string, wantAction string, wantFiles []string, wantState string) {
		t.Helper()
		a, files, err := startOverlay(u, o)
		if err != nil || fmt.Sprint(a) != wantAction || !slices.Equal(files, wantFiles) {
			t.Fatalf("%s: %v %v %v, want %s %v", name, a, files, err, wantAction, wantFiles)
		}
		if got := query(t, u, probeState); got != wantState {
			t.Fatalf("%s: state %q, want %q", name, got, wantState)
		}
	}

	u := d.create("overlay_apply")
	if _, _, err := startOverlay(u, baseOverlay(t)); err != nil {
		t.Fatal(err)
	}
	baseFP := fingerprint(t, u)
	oid := query(t, u, "SELECT 'public.idx_chunks_bank_id'::regclass::oid::text")
	check("upgrade", u, "[upgrade]", []string{"0001_probe1.sql", "0002_probe2.sql", "0003_probe3.sql"}, "probe3 p+")
	if query(t, u, "SELECT 'public.idx_chunks_bank_id'::regclass::oid::text") == oid {
		t.Error("the no-transaction migration did not rebuild the index")
	}
	if fingerprint(t, u) != baseFP {
		t.Error("probe migrations changed the catalog")
	}
	check("restart", u, "[verify]", nil, "probe3 p+")
	if a, err := schema.Startup(context.Background(), u, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 1536, Overlay: o}); err != nil || fmt.Sprint(a) != "[verify]" {
		t.Errorf("verify-only at the chain head: %v %v", a, err)
	}

	execSQL(t, u, "UPDATE public.alembic_version SET version_num = 'probe1'")
	check("resume", u, "[upgrade]", []string{"0002_probe2.sql", "0003_probe3.sql"}, "probe3 p++")

	fresh := d.create("overlay_bootstrap")
	check("bootstrap", fresh, "[bootstrap]", []string{"0001_probe1.sql", "0002_probe2.sql", "0003_probe3.sql"}, "probe3 p+")

	// Consecutive transactional files share one transaction, as alembic runs them: the failure of
	// the second rolls back the first.
	inTx := fstest.MapFS{
		"m/0001_ok.sql": probeFS["m/0001_probe1.sql"],
		"m/0002_tx.sql": {Data: []byte("CREATE INDEX CONCURRENTLY idx_overlay_tx ON {{.Schema}}.chunks (bank_id);\n")},
	}
	bad := d.create("overlay_failure")
	if _, _, err := startOverlay(bad, baseOverlay(t)); err != nil {
		t.Fatal(err)
	}
	ov, err := schema.LoadOverlay(inTx, "m", ddl.Head)
	if err != nil {
		t.Fatal(err)
	}
	if _, files, err := startOverlay(bad, ov); err == nil || !strings.Contains(err.Error(), "0002_tx.sql") || len(files) != 0 {
		t.Errorf("CONCURRENTLY inside a transaction: %v %v, want an error naming the file and nothing applied", files, err)
	}
	if got := query(t, bad, probeState); got != ddl.Head+" -" {
		t.Errorf("after a failed chain: %q, want the base revision and no probe bank", got)
	}
}

func execSQL(t testing.TB, dbURL, sql string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func TestOverlayRefusesForeignHead(t *testing.T) {
	d := overlayDB{t, dbtest.URL(t)}
	o := probeOverlay(t)
	u := d.create("overlay_foreign")
	if _, _, err := startOverlay(u, baseOverlay(t)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		version string
		older   bool
	}{{"ffff00001111", false}, {"05867433a58c", true}} {
		execSQL(t, u, "UPDATE public.alembic_version SET version_num = '"+c.version+"'")
		before := fingerprint(t, u)
		_, files, err := startOverlay(u, o)
		var re *schema.RevisionError
		if !errors.As(err, &re) || re.Head != "probe3" || re.Older() != c.older || len(files) != 0 {
			t.Errorf("%s: %v %v, want a RevisionError (head probe3, older=%v)", c.version, files, err, c.older)
		}
		if fingerprint(t, u) != before || query(t, u, probeState) != c.version+" -" {
			t.Errorf("%s: a refused start changed the database", c.version)
		}
	}
	execSQL(t, u, "UPDATE public.alembic_version SET version_num = 'probe2'")
	var re *schema.RevisionError
	if _, err := schema.Startup(context.Background(), u, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 1536, Overlay: o}); !errors.As(err, &re) || !re.Pending {
		t.Errorf("verify-only start on a pending chain revision: %v, want a RevisionError marked pending", err)
	}
}

const helperEnv = "HS_OVERLAY_HELPER_DB"

// TestOverlayHelperProcess is one server start in a child process of TestOverlayConcurrentStart.
func TestOverlayHelperProcess(t *testing.T) {
	u := os.Getenv(helperEnv)
	if u == "" {
		t.Skip("child process of TestOverlayConcurrentStart")
	}
	a, files, err := startOverlay(u, probeOverlay(t))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"actions": a, "files": files})
	fmt.Println("RESULT " + string(b))
}

func TestOverlayConcurrentStart(t *testing.T) {
	d := overlayDB{t, dbtest.URL(t)}
	u := d.create("overlay_concurrent")
	if _, _, err := startOverlay(u, baseOverlay(t)); err != nil {
		t.Fatal(err)
	}
	type result struct {
		Actions []string `json:"actions"`
		Files   []string `json:"files"`
	}
	results := make([]result, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestOverlayHelperProcess$", "-test.count=1", "-test.v")
			cmd.Env = append(os.Environ(), helperEnv+"="+u)
			out, err := cmd.CombinedOutput()
			if err != nil {
				errs[i] = fmt.Errorf("%v\n%s", err, out)
				return
			}
			for _, l := range strings.Split(string(out), "\n") {
				if s, ok := strings.CutPrefix(l, "RESULT "); ok {
					errs[i] = json.Unmarshal([]byte(s), &results[i])
					return
				}
			}
			errs[i] = fmt.Errorf("no result\n%s", out)
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	var upgrades, applied int
	for _, r := range results {
		if slices.Equal(r.Actions, []string{"upgrade"}) {
			upgrades++
		}
		applied += len(r.Files)
	}
	if upgrades != 1 || applied != 3 {
		t.Errorf("results %+v: want one upgrade applying 3 files and one verify", results)
	}
	if got := query(t, u, probeState); got != "probe3 p+" {
		t.Errorf("state %q, want each migration applied once", got)
	}
}
