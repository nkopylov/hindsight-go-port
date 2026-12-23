//go:build integration

package schema_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kbstore"
)

const (
	kbPassages = `ALTER TABLE kb_passages ALTER COLUMN embedding TYPE vector(3);
		INSERT INTO banks (bank_id, kind) VALUES ('b', 'knowledge');
		INSERT INTO kb_documents (bank_id, document_id, content_type, media_type, content_hash) VALUES ('b', 'd', 'text/plain', 'text', 'h');
		INSERT INTO kb_passages (bank_id, document_id, idx, modality, text, embedding)
		SELECT 'b', 'd', i, 'text', 'hello world', '[1,0,0]' FROM generate_series(1, 2) i;`
	kbOnIvfflat = `CREATE INDEX idx_kbp_emb_0123456789abcdef ON kb_passages USING ivfflat (embedding vector_cosine_ops);`
	// The dummy column of pg_textsearch, without its index.
	kbOnTextsearch = `ALTER TABLE kb_passages DROP COLUMN search_vector; ALTER TABLE kb_passages ADD COLUMN search_vector TEXT;`
)

func (f *fixture) connect(dbURL string) *pgx.Conn {
	f.t.Helper()
	conn, err := pgx.Connect(context.Background(), dbURL)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func value[T any](t *testing.T, conn *pgx.Conn, sql string) (v T) {
	t.Helper()
	if err := conn.QueryRow(context.Background(), sql).Scan(&v); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return v
}

func startsNot(t *testing.T, dbURL, what string) {
	t.Helper()
	for _, migrate := range []bool{true, false} {
		_, err := schema.Startup(context.Background(), dbURL, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 384, RunMigrations: migrate})
		var ref schema.RefError
		if !errors.As(err, &ref) || !strings.Contains(err.Error(), what) || !strings.Contains(err.Error(), "repair-knowledge-bank --all") {
			t.Fatalf("migrate %v: %v, want a refusal with %q", migrate, err, what)
		}
	}
}

// Upstream test_kb_vector_backend_switch.py: a start over passages on another backend is refused, and
// repair-knowledge-bank is the way through it.
func TestKnowledgeBackendSwitch(t *testing.T) {
	f := newFixture(t, false)
	ctx := context.Background()
	u := f.db("lane_guard_kb_switch")
	if _, err := goStart(u, 384); err != nil {
		t.Fatal(err)
	}
	f.exec(u, kbPassages+kbOnIvfflat)
	startsNot(t, u, "are on vector extension ivfflat, but pgvector is configured: kb_passages(2 rows).")
	f.exec(u, kbOnTextsearch)
	conn := f.connect(u)
	convert := func(dryRun bool) *schema.KnowledgeConversion {
		t.Helper()
		r, err := schema.ConvertKnowledgeBackends(ctx, conn, "public", dryRun)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	want := []string{"idx_kbp_emb_0123456789abcdef"}
	if r := convert(true); !slices.Equal(r.DroppedVectorIndexes, want) || !r.TextSearchConverted {
		t.Fatalf("dry run: %+v", r)
	}
	startsNot(t, u, "vector extension ivfflat")
	f.exec(u, "DROP INDEX "+want[0])
	startsNot(t, u, "are on text search pg_textsearch, but native is configured: kb_passages(2 rows).")
	f.exec(u, kbOnIvfflat)

	if r := convert(false); !slices.Equal(r.DroppedVectorIndexes, want) || !r.TextSearchConverted {
		t.Fatalf("repair: %+v", r)
	}
	if n := value[int](t, conn, "SELECT count(*) FROM kb_passages WHERE search_vector @@ to_tsquery('simple', 'hello')"); n != 2 {
		t.Errorf("%d passages are searchable, want 2", n)
	}
	if err := kbstore.BuildVectorIndexes(ctx, conn, "public"); err != nil {
		t.Fatal(err)
	}
	def := value[string](t, conn, "SELECT string_agg(indexdef, ';') FROM pg_indexes WHERE indexname LIKE 'idx\\_kbp\\_emb\\_%'")
	if strings.Count(def, "CREATE INDEX") != 1 || !strings.Contains(def, "USING hnsw") || !strings.Contains(def, "bank_id = 'b'") {
		t.Errorf("indexes of the bank: %s", def)
	}
	// The rebuilt column is the last one of its table.
	if a, err := goStart(u, 384); err != nil || fmt.Sprint(a) != "[verify]" {
		t.Errorf("start after the repair: %v %v", a, err)
	}
	if r := convert(false); len(r.DroppedVectorIndexes) != 0 || r.TextSearchConverted {
		t.Errorf("a second repair: %+v", r)
	}
}

func TestKnowledgeBackendsWithoutPassages(t *testing.T) {
	f := newFixture(t, false)
	u := f.db("lane_guard_kb_empty")
	if _, err := goStart(u, 384); err != nil {
		t.Fatal(err)
	}
	f.exec(u, "ALTER TABLE kb_passages ALTER COLUMN embedding TYPE vector(3);"+kbOnIvfflat+kbOnTextsearch)
	if _, err := goStart(u, 384); err != nil {
		t.Fatal(err)
	}
	conn := f.connect(u)
	if def := value[string](t, conn, "SELECT indexdef FROM pg_indexes WHERE indexname = 'idx_kb_passages_search'"); !strings.Contains(def, "gin (search_vector)") {
		t.Error(def)
	}
	if n := value[int](t, conn, "SELECT count(*) FROM pg_indexes WHERE indexname LIKE 'idx\\_kbp\\_emb%'"); n != 1 {
		t.Error("the start dropped an index the store drops on first use")
	}
	f.exec(u, "CREATE SCHEMA unmigrated")
	if r, err := schema.ConvertKnowledgeBackends(context.Background(), conn, "unmigrated", false); err != nil || !r.NoTables {
		t.Errorf("a schema without tables: %+v %v", r, err)
	}
}

func TestKnowledgeTextSearchIndexGone(t *testing.T) {
	f := newFixture(t, false)
	ctx := context.Background()
	u := f.db("lane_guard_kb_index")
	if _, err := goStart(u, 384); err != nil {
		t.Fatal(err)
	}
	// Rows the store did not fill show whether they were rewritten.
	f.exec(u, kbPassages+"DROP INDEX idx_kb_passages_search")
	conn := f.connect(u)
	for name, build := range map[string]func() error{
		"start":  func() error { _, err := goStart(u, 384); return err },
		"repair": func() error { _, err := schema.ConvertKnowledgeBackends(ctx, conn, "public", false); return err },
	} {
		f.exec(u, "DROP INDEX IF EXISTS idx_kb_passages_search")
		if err := build(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if n := value[int](t, conn, "SELECT count(*) FROM pg_indexes WHERE indexname = 'idx_kb_passages_search'"); n != 1 {
			t.Errorf("%s: no index", name)
		}
		if n := value[int](t, conn, "SELECT count(search_vector) FROM kb_passages"); n != 0 {
			t.Errorf("%s rewrote %d rows", name, n)
		}
	}
}
