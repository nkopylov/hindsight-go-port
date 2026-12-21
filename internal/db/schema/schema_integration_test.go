//go:build integration

package schema_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/schemadump"
	"github.com/nkopylov/hindsight-go-port/internal/harness/schemaref"
)

type fixture struct {
	t      *testing.T
	admin  string
	pgBin  string
	runner *schemaref.Runner
}

func newFixture(t *testing.T, needPy bool) *fixture {
	t.Helper()
	f := &fixture{t: t, admin: dbtest.URL(t), runner: &schemaref.Runner{Py: schemaref.RefPython(dbtest.RepoRoot()), Dir: t.TempDir()}}
	if needPy {
		if _, err := os.Stat(f.runner.Py); err != nil {
			t.Skipf("reference python: %v", err)
		}
	}
	var err error
	if f.pgBin, err = pgctl.FindBinDir(); err != nil {
		t.Skip(err)
	}
	return f
}

// db creates an empty database and returns its URL; it is dropped at cleanup.
func (f *fixture) db(name string) string {
	f.t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, f.admin)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)"); err != nil {
		f.t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+ident); err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), f.admin)
		if err == nil {
			_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)")
			_ = c.Close(context.Background())
		}
	})
	u, err := url.Parse(f.admin)
	if err != nil {
		f.t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func (f *fixture) env(dbURL string) schemaref.Env {
	f.t.Helper()
	env, err := schemaref.LoadEnv(dbtest.RepoRoot(), "p1-ref", dbURL, f.t.TempDir())
	if err != nil {
		f.t.Fatal(err)
	}
	return env
}

func (f *fixture) exec(dbURL, sql string) {
	f.t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, sql); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

func (f *fixture) canonical(dbURL string) string {
	f.t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	banks, err := schemadump.LoadBankNames(ctx, conn)
	if err != nil {
		f.t.Fatal(err)
	}
	raw, err := schemadump.Run(ctx, f.pgBin, dbURL)
	if err != nil {
		f.t.Fatal(err)
	}
	out, err := schemadump.Canonical(raw, banks)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(out)
}

func goStart(dbURL string, dim int) ([]schema.Action, error) {
	return schema.Startup(context.Background(), dbURL, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: dim, RunMigrations: true})
}

func TestRevisionGuard(t *testing.T) {
	f := newFixture(t, false)
	u := f.db("schema_revision_guard")
	if a, err := goStart(u, 1536); err != nil || fmt.Sprint(a) != "[bootstrap]" {
		t.Fatalf("missing alembic_version: %v %v, want bootstrap", a, err)
	}
	if a, err := goStart(u, 1536); err != nil || fmt.Sprint(a) != "[verify]" {
		t.Fatalf("head: %v %v, want verify", a, err)
	}
	for _, c := range []struct {
		name, sql string
		older     bool
		want      string
	}{
		{"older", "UPDATE public.alembic_version SET version_num = 'b6d2f8a4c1e7'", true, "run hindsight-api 1.3.0 once"},
		{"unknown", "UPDATE public.alembic_version SET version_num = 'ffff00001111'", false, "does not know"},
		{"two rows", "UPDATE public.alembic_version SET version_num = 'kbtok1a2b3c4'; INSERT INTO public.alembic_version VALUES ('ext0head0001')", false, "has 2 rows"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f.exec(u, c.sql)
			before := f.canonical(u)
			_, err := goStart(u, 1536)
			var re *schema.RevisionError
			if !errors.As(err, &re) || re.Older() != c.older || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want a RevisionError (older=%v) containing %q", err, c.older, c.want)
			}
			if f.canonical(u) != before {
				t.Error("a refused start changed the schema")
			}
		})
	}
}

func TestVerifyOnly(t *testing.T) {
	f := newFixture(t, false)
	u := f.db("schema_verify_only")
	off := schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 1536}
	var nm *schema.NotMigratedError
	if _, err := schema.Startup(context.Background(), u, off); !errors.As(err, &nm) {
		t.Fatalf("empty database without migrations: %v, want NotMigratedError", err)
	}
	if _, err := goStart(u, 1536); err != nil {
		t.Fatal(err)
	}
	f.exec(u, `CREATE SCHEMA p112; CREATE FUNCTION p112.no_ddl() RETURNS event_trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'DDL during startup: %', tg_tag; END $$;
		CREATE EVENT TRIGGER p112_no_ddl ON ddl_command_start EXECUTE FUNCTION p112.no_ddl()`)
	if a, err := schema.Startup(context.Background(), u, off); err != nil || fmt.Sprint(a) != "[verify]" {
		t.Errorf("head without migrations: %v %v", a, err)
	}
	if a, err := goStart(u, 1536); err != nil || fmt.Sprint(a) != "[verify]" {
		t.Errorf("head with migrations issued DDL or failed: %v %v", a, err)
	}
	var rec *schema.ReconcileError
	if _, err := schema.Startup(context.Background(), u, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 384}); !errors.As(err, &rec) {
		t.Errorf("dimension change without migrations: %v, want ReconcileError", err)
	}
	f.exec(u, "DROP EVENT TRIGGER p112_no_ddl; DROP SCHEMA p112 CASCADE")
	f.exec(u, "ALTER TABLE public.banks ADD COLUMN p112 int")
	var ve *schema.VerifyError
	if _, err := goStart(u, 1536); !errors.As(err, &ve) || !strings.Contains(err.Error(), "+column\tbanks\tp112") {
		t.Errorf("extra column: %v, want VerifyError naming it", err)
	}
}

// Missing reconcilable indexes are rebuilt, and an existing database restored from the
// committed 1.3.0 dump takes the migration chain and verifies.
func TestVerifyRebuildsIndexes(t *testing.T) {
	f := newFixture(t, false)
	u := f.db("schema_verify_rebuild")
	if _, err := goStart(u, 1536); err != nil {
		t.Fatal(err)
	}
	want := f.canonical(u)
	f.exec(u, "DROP INDEX public.idx_mental_models_embedding_hnsw; DROP INDEX public.idx_memory_units_text_search; DROP INDEX public.idx_session_turns_text_search")
	if a, err := goStart(u, 1536); err != nil || fmt.Sprint(a) != "[verify]" {
		t.Fatalf("%v %v", a, err)
	}
	if f.canonical(u) != want {
		t.Error("rebuilt indexes differ from the bootstrap ones")
	}
	fc := f.db("schema_verify_familyclaw")
	dump, err := os.ReadFile(filepath.Join(dbtest.RepoRoot(), "docs", "research", "03-schema-public-1.3.0-dim1536.sql"))
	if err != nil {
		t.Fatal(err)
	}
	f.exec(fc, string(dump))
	f.exec(fc, "INSERT INTO public.alembic_version VALUES ('kbtok1a2b3c4')")
	if a, err := goStart(fc, 1536); err != nil || fmt.Sprint(a) != "[upgrade]" {
		var ve *schema.VerifyError
		if errors.As(err, &ve) {
			t.Log(strings.Join(ve.Diff, "\n"))
		}
		t.Fatalf("restored 03 dump: %v %v", a, err)
	}
}

// A schema that ran k7b1c2d3e4f5 before it made the staged-passage tables has neither of them;
// 987888d4c7fa creates them (upstream test_migration_kb_view_of_staged_tables.py).
func TestViewOfMigrationCreatesMissingStagedTables(t *testing.T) {
	f := newFixture(t, false)
	u := f.db("schema_view_of_staged")
	if _, err := goStart(u, 1536); err != nil {
		t.Fatal(err)
	}
	want := f.canonical(u)
	const back = `ALTER TABLE public.kb_passages DROP COLUMN view_of; UPDATE public.alembic_version SET version_num = 'd8f3b1a6c2e9';`
	for name, sql := range map[string]string{
		"tables present": "ALTER TABLE public.kb_staged_passages DROP COLUMN view_of",
		"tables missing": "DROP TABLE public.kb_staged_passage_vectors; DROP TABLE public.kb_staged_passages",
	} {
		t.Run(name, func(t *testing.T) {
			f.exec(u, back+sql)
			if a, err := goStart(u, 1536); err != nil || fmt.Sprint(a) != "[upgrade]" {
				t.Fatalf("%v %v", a, err)
			}
			if f.canonical(u) != want {
				t.Error("the upgraded schema differs from the bootstrap one")
			}
			if a, err := goStart(u, 1536); err != nil || fmt.Sprint(a) != "[verify]" {
				t.Errorf("at the head: %v %v", a, err)
			}
		})
	}
}

var updateFamilyclaw = flag.Bool("update-familyclaw", false, "rewrite testdata/schema/familyclaw.fingerprint from the 03 dump migrated by the port")

// familyclawIndexes are the per-bank indexes of the production schema (03 §3.4).
var familyclawIndexes = []string{
	`CREATE INDEX idx_mu_emb_expr_e6fe866115164bbc ON public.memory_units USING hnsw (embedding public.vector_cosine_ops) WHERE ((fact_type = 'experience'::text) AND (bank_id = 'family'::text))`,
	`CREATE INDEX idx_mu_emb_obsv_e6fe866115164bbc ON public.memory_units USING hnsw (embedding public.vector_cosine_ops) WHERE ((fact_type = 'observation'::text) AND (bank_id = 'family'::text))`,
	`CREATE INDEX idx_mu_emb_worl_e6fe866115164bbc ON public.memory_units USING hnsw (embedding public.vector_cosine_ops) WHERE ((fact_type = 'world'::text) AND (bank_id = 'family'::text))`,
}

func (f *fixture) fingerprintWithBanks(dbURL string) string {
	f.t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	text, _, err := catalog.FingerprintWithBanks(ctx, conn, "public")
	if err != nil {
		f.t.Fatal(err)
	}
	text = schema.FoldRestored(text)
	return fmt.Sprintf("%ssha256\t%x\n", text, sha256.Sum256([]byte(text)))
}

// The bootstrap schema with bank "family" has the catalog fingerprint (restore folded) of familyclaw after the
// port's migration chain: the 03 dump plus its three per-bank indexes, named after the bank, then the chain.
func TestFamilyclawFingerprint(t *testing.T) {
	f := newFixture(t, false)
	path := filepath.Join(dbtest.RepoRoot(), "testdata", "schema", "familyclaw.fingerprint")
	if *updateFamilyclaw {
		fc := f.db("schema_familyclaw_src")
		dump, err := os.ReadFile(filepath.Join(dbtest.RepoRoot(), "docs", "research", "03-schema-public-1.3.0-dim1536.sql"))
		if err != nil {
			t.Fatal(err)
		}
		f.exec(fc, string(dump))
		f.exec(fc, "INSERT INTO public.banks (bank_id, internal_id) VALUES ('family', 'e6fe8661-1516-4bbc-8000-000000000000')")
		f.exec(fc, strings.Join(familyclawIndexes, ";\n"))
		f.exec(fc, "INSERT INTO public.alembic_version VALUES ('kbtok1a2b3c4')")
		if a, err := goStart(fc, 1536); err != nil || fmt.Sprint(a) != "[upgrade]" {
			t.Fatalf("migrating the 03 dump: %v %v", a, err)
		}
		if err := os.WriteFile(path, []byte(f.fingerprintWithBanks(fc)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	u := f.db("schema_familyclaw_fp")
	if _, err := goStart(u, 1536); err != nil {
		t.Fatal(err)
	}
	if err := f.runner.CreateBank(context.Background(), schemaref.Go, f.env(u), u, "public", "family"); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.fingerprintWithBanks(u); got != string(want) {
		t.Errorf("fingerprint differs from testdata/schema/familyclaw.fingerprint:\n%s", got[strings.LastIndex(got, "sha256"):])
	}
}

func TestDimReconcile(t *testing.T) {
	f := newFixture(t, true)
	ctx := context.Background()
	const mmRow = `INSERT INTO public.banks (bank_id) VALUES ('b');
		INSERT INTO public.mental_models (bank_id, name, source_query, content, embedding) VALUES ('b', 'n', 'q', 'c', array_fill(0.5::real, ARRAY[1536])::vector)`
	const muRow = `INSERT INTO public.memory_units (bank_id, text, embedding) VALUES ('b', 't', array_fill(0.5::real, ARRAY[1536])::vector)`
	for _, c := range []struct {
		name      string
		base      int // 0: empty database
		prep      string
		dim       int
		wantError string
	}{
		{"memory_units rows", 1536, muRow, 384, "memory_units table contains 1 rows"},
		{"mental_models rows", 1536, mmRow, 384, "mental_models table contains 1 rows"},
		{"empty retype", 1536, "", 384, ""},
		{"over hnsw limit on empty database", 0, "", 3072, "exceeds pgvector HNSW index limit"},
		{"over hnsw limit on 1536", 1536, "", 3072, "exceeds pgvector HNSW index limit"},
	} {
		t.Run(c.name, func(t *testing.T) {
			name := strings.ReplaceAll(c.name, " ", "_")
			urls := map[schemaref.Side]string{schemaref.Py: f.db("dim_py_" + name), schemaref.Go: f.db("dim_go_" + name)}
			errs := map[schemaref.Side]string{}
			for _, side := range []schemaref.Side{schemaref.Py, schemaref.Go} {
				u := urls[side]
				env := f.env(u)
				if c.base > 0 {
					if _, err := f.runner.Start(ctx, schemaref.Py, env, u, "public", c.base); err != nil {
						t.Fatal(err)
					}
					if c.prep != "" {
						f.exec(u, c.prep)
					}
				}
				_, err := f.runner.Start(ctx, side, env, u, "public", c.dim)
				if err != nil {
					errs[side] = err.Error()
				}
			}
			if errs[schemaref.Py] != errs[schemaref.Go] {
				t.Errorf("error texts differ:\npy: %q\ngo: %q", errs[schemaref.Py], errs[schemaref.Go])
			} else {
				t.Logf("both: %q", errs[schemaref.Py])
			}
			if !strings.Contains(errs[schemaref.Py], c.wantError) || (c.wantError == "") != (errs[schemaref.Py] == "") {
				t.Errorf("reference error %q, want one containing %q", errs[schemaref.Py], c.wantError)
			}
			if f.canonical(urls[schemaref.Py]) != f.canonical(urls[schemaref.Go]) {
				t.Error("schemas differ after the start")
			}
		})
	}
}

func TestConcurrentStart(t *testing.T) {
	f := newFixture(t, true)
	want, err := os.ReadFile(filepath.Join(dbtest.RepoRoot(), "testdata", "schema", "py-1536.canon.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for i, delay := range []time.Duration{0, 4 * time.Second} {
		t.Run(fmt.Sprint(delay), func(t *testing.T) {
			u := f.db(fmt.Sprintf("schema_concurrent_%d", i))
			env := f.env(u)
			var wg sync.WaitGroup
			var pyRes schemaref.Result
			var pyErr, goErr error
			var actions []schema.Action
			wg.Add(2)
			go func() {
				defer wg.Done()
				pyRes, pyErr = f.runner.Start(context.Background(), schemaref.Py, env, u, "public", 1536)
			}()
			go func() {
				defer wg.Done()
				time.Sleep(delay)
				actions, goErr = goStart(u, 1536)
			}()
			wg.Wait()
			if pyErr != nil || goErr != nil {
				t.Fatalf("py: %v; go: %v", pyErr, goErr)
			}
			pyMigrated := strings.Contains(pyRes.Log, "Running upgrade")
			if goBoot := fmt.Sprint(actions) == "[bootstrap]"; goBoot == pyMigrated {
				t.Fatalf("schema created by go=%v and py=%v, want exactly one", goBoot, pyMigrated)
			}
			if got := f.canonical(u); got != string(want) {
				t.Error("final schema differs from testdata/schema/py-1536.canon.sql")
			}
		})
	}
}
