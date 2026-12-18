package dump

import (
	"context"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/schema"

	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
)

var update = flag.Bool("update", false, "rewrite testdata/fixture.golden")

const schemaFile = "../../../docs/research/03-schema-public-1.3.0-dim1536.sql"

var (
	pg     *pgctl.Server
	pgSkip string
	dbSeq  int
)

func TestMain(m *testing.M) {
	flag.Parse()
	os.Exit(runMain(m))
}

func runMain(m *testing.M) int {
	bin, err := pgctl.FindBinDir()
	if err != nil {
		pgSkip = err.Error()
		return m.Run()
	}
	dir, err := os.MkdirTemp("", "hsdump-test-")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	port, err := pgctl.FreePort()
	if err != nil {
		panic(err)
	}
	conf, _ := filepath.Abs("../../../harness/pg/postgresql.exact.conf")
	cfg := pgctl.Config{BinDir: bin, DataDir: filepath.Join(dir, "data"), ConfFile: conf, Port: port, LogPath: filepath.Join(dir, "pg.log")}
	ctx := context.Background()
	if err := pgctl.Initdb(ctx, cfg); err != nil {
		panic(err)
	}
	if pg, err = pgctl.Start(ctx, cfg); err != nil {
		panic(err)
	}
	defer func() { _ = pg.Stop() }()
	return m.Run()
}

// newDB creates a database with the 1.3.0 schema from research note 03, migrates it with the
// port's chain and returns a connection to it.
func newDB(t *testing.T) *pgx.Conn {
	t.Helper()
	if pg == nil {
		t.Skip(pgSkip)
	}
	ctx := context.Background()
	dbSeq++
	name := fmt.Sprintf("dump_%d", dbSeq)
	admin, err := pgx.Connect(ctx, pg.URL("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	ddl, err := os.ReadFile(schemaFile)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, pg.URL(name))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, string(ddl)+";\nINSERT INTO public.alembic_version VALUES ('kbtok1a2b3c4')"); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close(ctx)
	if _, err := schema.Startup(ctx, pg.URL(name), schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	if conn, err = pgx.Connect(ctx, pg.URL(name)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	return conn
}

func loadFixture(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	sql, err := os.ReadFile("testdata/fixture.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(context.Background(), string(sql)); err != nil {
		t.Fatal(err)
	}
}

func repoConfig(t *testing.T) *Config {
	t.Helper()
	cfg, err := LoadConfig("../../../harness/dump/tables.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// render concatenates a dump into one reviewable text: every file of Write in a fixed order.
func render(t *testing.T, res *Result) string {
	t.Helper()
	dir := t.TempDir()
	if err := res.Write(dir); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if f.Name() == "vectors.jsonl" || f.Name() == "labels.json" {
			fmt.Fprintf(&b, "== %s: %d bytes\n", f.Name(), len(data)) // labels.json keys and vector bytes are live values
			continue
		}
		fmt.Fprintf(&b, "== %s\n%s", f.Name(), data)
	}
	return b.String()
}

func TestLabelGoldenFixture(t *testing.T) {
	cfg := repoConfig(t)
	ctx := context.Background()
	var outs []string
	var results []*Result
	for range 2 {
		conn := newDB(t)
		loadFixture(t, conn)
		res, err := Dump(ctx, conn, Options{Schema: "public", T0: testT0, Config: cfg})
		if err != nil {
			t.Fatal(err)
		}
		results = append(results, res)
		outs = append(outs, render(t, res))
	}
	if outs[0] != outs[1] {
		t.Errorf("two loads with different random ids dump differently: %s", firstDiff(outs[0], outs[1]))
	}
	if *update {
		if err := os.WriteFile("testdata/fixture.golden", []byte(outs[0]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	golden, err := os.ReadFile("testdata/fixture.golden")
	if err != nil {
		t.Fatal(err)
	}
	if outs[0] != string(golden) {
		t.Errorf("dump differs from testdata/fixture.golden (run with -update and review): %s", firstDiff(string(golden), outs[0]))
	}

	res := results[0]
	if !slices.ContainsFunc(res.Groups, func(g []string) bool { return slices.Equal(g, []string{"MU6", "MU7"}) }) {
		t.Errorf("groups %v, want the identical pair MU6, MU7", res.Groups)
	}
	if len(res.Groups) != 1 {
		t.Errorf("groups %v: only MU6/MU7 are identical up to ids", res.Groups)
	}
	for _, lines := range res.Tables {
		for _, l := range lines {
			if m := idPattern.FindString(l); m != "" {
				t.Errorf("live id %s left in %s", m, l)
			}
		}
	}
	if _, ok := res.Tables["audit_log"]; ok {
		t.Error("excluded table dumped")
	}
	if len(res.Vectors) != 4 {
		t.Errorf("%d distinct vectors, want 4", len(res.Vectors))
	}
}

func TestPolicyCompletenessDB(t *testing.T) {
	cfg := repoConfig(t)
	conn := newDB(t)
	ctx := context.Background()
	rows, err := conn.Query(ctx, "SELECT tablename::text FROM pg_tables WHERE schemaname = 'public' ORDER BY 1")
	if err != nil {
		t.Fatal(err)
	}
	present, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := slices.Sorted(maps.Keys(cfg.Tables)); !slices.Equal(present, want) {
		t.Fatalf("pg_tables(public) = %v\ntables.yaml = %v", present, want)
	}
	dump := func() error {
		_, err := Dump(ctx, conn, Options{Schema: "public", T0: testT0, Config: cfg})
		return err
	}
	if err := dump(); err != nil {
		t.Fatalf("empty schema: %v", err)
	}
	// the harness schema of P0.9 lives next to the profile schema and is never dumped
	if _, err := conn.Exec(ctx, "CREATE SCHEMA harness; CREATE TABLE harness._status_log (id int)"); err != nil {
		t.Fatal(err)
	}
	if err := dump(); err != nil {
		t.Fatalf("with harness schema: %v", err)
	}
	if _, err := conn.Exec(ctx, "CREATE TABLE public.extra (id int)"); err != nil {
		t.Fatal(err)
	}
	if err := dump(); err == nil || !strings.Contains(err.Error(), `table "extra" is not listed`) {
		t.Fatalf("unlisted table: %v", err)
	}
	if _, err := conn.Exec(ctx, "DROP TABLE public.extra; DROP TABLE public.audit_log"); err != nil {
		t.Fatal(err)
	}
	if err := dump(); err == nil || !strings.Contains(err.Error(), `table "audit_log" from tables.yaml is missing`) {
		t.Fatalf("missing table: %v", err)
	}
	bad := *cfg
	bad.Tables = maps.Clone(cfg.Tables)
	delete(bad.Tables, "audit_log")
	llm := *cfg.Tables["llm_requests"]
	llm.Columns = append(slices.Clone(llm.Columns), "no_such_column")
	bad.Tables["llm_requests"] = &llm
	if _, err := Dump(ctx, conn, Options{Schema: "public", T0: testT0, Config: &bad}); err == nil || !strings.Contains(err.Error(), `"no_such_column" does not exist`) {
		t.Fatalf("unknown policy column: %v", err)
	}
}

func TestPolicyReadOnly(t *testing.T) {
	conn := newDB(t)
	loadFixture(t, conn)
	ctx := context.Background()
	var before, after int64
	_ = conn.QueryRow(ctx, "SELECT txid_current()").Scan(&before)
	if _, err := Dump(ctx, conn, Options{Schema: "public", T0: testT0, Config: repoConfig(t)}); err != nil {
		t.Fatal(err)
	}
	_ = conn.QueryRow(ctx, "SELECT txid_current()").Scan(&after)
	if after != before+1 {
		t.Errorf("dump consumed %d transaction ids; a read-only dump allocates none", after-before-1)
	}
}

func firstDiff(a, b string) string {
	al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := range min(len(al), len(bl)) {
		if al[i] != bl[i] {
			return fmt.Sprintf("line %d:\n- %s\n+ %s", i+1, al[i], bl[i])
		}
	}
	return fmt.Sprintf("%d lines vs %d lines", len(al), len(bl))
}
