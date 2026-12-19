package invariants

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
)

var (
	root    = filepath.Join("..", "..", "..")
	srv     *pgctl.Server
	pgBin   string
	dbSeq   atomic.Int64
	t0      = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	runOpts = Options{Phase: PhaseAfterQuiescence, Now: t0, VectorIndexes: true}
)

func TestMain(m *testing.M) {
	os.Exit(runMain(m))
}

func runMain(m *testing.M) int {
	bin, err := pgctl.FindBinDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "invariants: database tests skipped:", err)
		return m.Run()
	}
	dir, err := os.MkdirTemp("", "invariants-pg-")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	port, err := pgctl.FreePort()
	if err != nil {
		panic(err)
	}
	cfg := pgctl.Config{BinDir: bin, DataDir: filepath.Join(dir, "data"),
		ConfFile: filepath.Join(root, "harness", "pg", "postgresql.exact.conf"), Port: port, LogPath: filepath.Join(dir, "pg.log")}
	ctx := context.Background()
	if err := pgctl.Initdb(ctx, cfg); err != nil {
		panic(err)
	}
	if srv, err = pgctl.Start(ctx, cfg); err != nil {
		panic(err)
	}
	pgBin = bin
	defer func() { _ = srv.Stop() }()
	return m.Run()
}

func suite(t *testing.T) *Suite {
	t.Helper()
	s, err := LoadSuite(filepath.Join(root, "harness", "sql"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// id gives fixture UUIDs that differ per schema, so a reference across schemas never resolves locally.
func id(schema string, n int) string {
	k := 1
	if schema != "public" {
		k = 2
	}
	return fmt.Sprintf("%08x-%04x-4000-8000-000000000000", n, k)
}

// newDB creates a database with the 1.3.0 schema (03 dump) in public and, with tenant, a second
// copy in tenant_b without invalidated_mu_document_fkey, as upstream migrates later schemas (03 §5.3).
func newDB(t *testing.T, tenant bool) (*pgx.Conn, string) {
	t.Helper()
	if srv == nil {
		t.Skip("postgres 18 not found")
	}
	ctx := context.Background()
	name := fmt.Sprintf("inv_%d", dbSeq.Add(1))
	admin, err := pgx.Connect(ctx, srv.URL("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	_ = admin.Close(ctx)
	url := srv.URL(name)
	ddl, err := os.ReadFile(filepath.Join(root, "docs", "research", "03-schema-public-1.3.0-dim1536.sql"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	if _, err := conn.Exec(ctx, string(ddl)); err != nil {
		t.Fatal("public DDL:", err)
	}
	schemas := []string{"public"}
	if tenant {
		if _, err := conn.Exec(ctx, tenantDDL(string(ddl))); err != nil {
			t.Fatal("tenant_b DDL:", err)
		}
		schemas = append(schemas, "tenant_b")
	}
	for _, s := range schemas {
		if _, err := conn.Exec(ctx, baseline(s)); err != nil {
			t.Fatalf("baseline %s: %v", s, err)
		}
	}
	if _, err := conn.Exec(ctx, "SET search_path = public"); err != nil {
		t.Fatal(err)
	}
	return conn, url
}

func tenantDDL(ddl string) string {
	var b strings.Builder
	b.WriteString("CREATE SCHEMA tenant_b;\n")
	for _, line := range strings.Split(ddl, "\n") {
		if strings.HasPrefix(line, "CREATE EXTENSION") || strings.HasPrefix(line, "COMMENT ON EXTENSION") {
			continue
		}
		line = strings.ReplaceAll(line, "public.", "tenant_b.")
		line = strings.ReplaceAll(line, "tenant_b.vector", "public.vector")
		line = strings.ReplaceAll(line, "tenant_b.gin_trgm_ops", "public.gin_trgm_ops")
		b.WriteString(line + "\n")
	}
	b.WriteString("ALTER TABLE tenant_b.invalidated_memory_units DROP CONSTRAINT invalidated_mu_document_fkey;\n")
	return b.String()
}

// bankIndexDDL is ops_postgresql.py:1386-1392 for one bank.
func bankIndexDDL(schema, bankID, internalID string) string {
	var b strings.Builder
	uid := strings.ReplaceAll(internalID, "-", "")[:16]
	for _, k := range [][2]string{{"world", "worl"}, {"experience", "expr"}, {"observation", "obsv"}} {
		fmt.Fprintf(&b, "CREATE INDEX IF NOT EXISTS idx_mu_emb_%s_%s ON %s.memory_units USING hnsw (embedding vector_cosine_ops) WHERE fact_type = '%s' AND bank_id = '%s';\n",
			k[1], uid, schema, k[0], strings.ReplaceAll(bankID, "'", "''"))
	}
	return b.String()
}

// dropBankIndexes is what delete_bank does after its transaction (ops_postgresql.py:1419-1422).
func dropBankIndexes(internalID string) string {
	uid := strings.ReplaceAll(internalID, "-", "")[:16]
	return fmt.Sprintf("DROP INDEX idx_mu_emb_worl_%[1]s, idx_mu_emb_expr_%[1]s, idx_mu_emb_obsv_%[1]s", uid)
}

const emb = "array_fill(0.01::real, ARRAY[1536])::public.vector"

// baseline is a small consistent bank: every invariant returns no rows on it.
func baseline(s string) string {
	r := strings.NewReplacer(
		"{S}", s, "{EMB}", emb,
		"{B1}", id(s, 0xb1), "{B2}", id(s, 0xb2),
		"{U1}", id(s, 1), "{U2}", id(s, 2), "{U3}", id(s, 3), "{U4}", id(s, 4),
		"{E1}", id(s, 0xe1), "{MM}", id(s, 0x33),
		"{P1}", id(s, 0x101), "{C1}", id(s, 0x102), "{O3}", id(s, 0x103), "{O4}", id(s, 0x104),
		"{R1}", id(s, 0x105), "{R2}", id(s, 0x106),
		"{HASH}", sanitizedHash("hello\x01 world\t!\x7f"),
		"{T0}", t0.Format(time.RFC3339),
	)
	return r.Replace(`
SET search_path = {S}, public;
INSERT INTO banks (bank_id, internal_id) VALUES ('b1', '{B1}'), ('b''2', '{B2}');
` + bankIndexDDL(s, "b1", id(s, 0xb1)) + bankIndexDDL(s, "b'2", id(s, 0xb2)) + `
INSERT INTO documents (id, bank_id, original_text, content_hash)
  VALUES ('d1', 'b1', E'hello\x01 world\t!\x7f', '{HASH}');
INSERT INTO chunks (chunk_id, document_id, bank_id, chunk_index, chunk_text)
  VALUES ('b1_d1_0', 'd1', 'b1', 0, 'hello'), ('b1_d1_1', 'd1', 'b1', 1, 'world');
INSERT INTO memory_units (id, bank_id, document_id, chunk_id, text, fact_type, embedding, source_memory_ids, proof_count) VALUES
  ('{U1}', 'b1', 'd1', 'b1_d1_0', 'Alice says hello', 'world', {EMB}, '{}', 1),
  ('{U2}', 'b1', 'd1', 'b1_d1_1', 'I heard the world', 'experience', {EMB}, '{}', 1),
  ('{U3}', 'b1', NULL, NULL, 'Alice greets people', 'observation', {EMB}, ARRAY['{U1}', '{U2}']::uuid[], 2),
  ('{U4}', 'b1', NULL, NULL, 'no embedding yet', 'world', NULL, '{}', 1);
INSERT INTO entities (id, bank_id, canonical_name) VALUES ('{E1}', 'b1', 'Alice');
INSERT INTO unit_entities (unit_id, entity_id) VALUES ('{U1}', '{E1}');
INSERT INTO memory_links (from_unit_id, to_unit_id, link_type, entity_id, weight, bank_id) VALUES
  ('{U1}', '{U1}', 'semantic', NULL, 1.0, 'b1'),
  ('{U2}', '{U2}', 'semantic', NULL, 1.0, 'b1'),
  ('{U1}', '{U2}', 'semantic', NULL, 0.75, 'b1'),
  ('{U1}', '{U2}', 'temporal', NULL, 0.3, 'b1'),
  ('{U2}', '{U1}', 'temporal', NULL, 1.0, 'b1'),
  ('{U2}', '{U1}', 'caused_by', NULL, 1.0, 'b1'),
  ('{U1}', '{U2}', 'entity', '{E1}', 1.0, 'b1');
UPDATE memory_units SET consolidated_at = '{T0}' WHERE id IN ('{U1}', '{U2}');
INSERT INTO observation_history (observation_id, bank_id, content) VALUES ('{U3}', 'b1', '{}');
INSERT INTO mental_models (id, bank_id, name, source_query, content, embedding, entity_id)
  VALUES ('{MM}', 'b1', 'Alice', 'who is Alice', 'Alice greets', {EMB}, '{E1}');
INSERT INTO async_operations (operation_id, bank_id, operation_type, status, completed_at, result_metadata, worker_id, claimed_at, task_payload, next_retry_at, serialization_key) VALUES
  ('{P1}', 'b1', 'batch_retain', 'completed', '{T0}', '{"is_parent": true, "document_ids": ["d1"]}', NULL, NULL, NULL, NULL, NULL),
  ('{C1}', 'b1', 'retain', 'completed', '{T0}', '{"parent_operation_id": "{P1}", "document_id": "d1", "facts_committed_document_ids": ["d1"]}', 'w1', '{T0}', '{}', NULL, 'd1'),
  ('{O3}', 'b1', 'consolidation', 'completed', '{T0}', '{}', 'w1', '{T0}', '{}', NULL, NULL),
  ('{O4}', 'b1', 'retain', 'pending', NULL, '{}', NULL, NULL, '{}', '{T0}', NULL);
INSERT INTO mental_models (id, bank_id, subtype, name, description, source_query, content)
  VALUES ('page-mm', 'b1', 'pinned', 'Greetings', ' ', 'who greets', 'Alice greets');
INSERT INTO mental_model_history (mental_model_id, bank_id, content) SELECT 'page-mm', 'b1', '{}' FROM generate_series(1, 50);
INSERT INTO mental_model_history (mental_model_id, bank_id, content) SELECT 'page-mm', 'b1', '{"kind": "refresh_failed"}' FROM generate_series(1, 50);
INSERT INTO knowledge_pages (id, bank_id, parent_id, kind, name, mental_model_id)
  VALUES ('{S}-kf-1', 'b1', NULL, 'folder', 'People', NULL), ('{S}-kf-2', 'b1', '{S}-kf-1', 'folder', 'Friends', NULL),
         ('{S}-kp-1', 'b1', '{S}-kf-2', 'page', 'Greetings', 'page-mm');
INSERT INTO async_operations (bank_id, operation_id, operation_type, status, task_payload, updated_at) VALUES
  ('b1', '{R1}', 'refresh_mental_model', 'pending', '{"mental_model_id": "page-mm"}', now()),
  ('b1', '{R2}', 'refresh_mental_model', 'pending', '{"mental_model_id": "page-mm"}', now() + interval '1 second');
`)
}

func sanitizedHash(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r < 0x20 && r != '\t' && r != '\n' && r != '\r') || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

type negCase struct {
	inv, name, schema, sql string
}

// negatives: each mutation of the baseline must give exactly one row in its invariant.
func negatives() []negCase {
	p := func(n int) string { return id("public", n) }
	r := strings.NewReplacer("{U1}", p(1), "{U2}", p(2), "{U3}", p(3), "{X}", p(0x999), "{P1}", p(0x101),
		"{T1}", t0.Add(time.Hour).Format(time.RFC3339), "{B2}", id("public", 0xb2), "{EMB}", emb)
	op := func(n int) string { return p(0x200 + n) }
	cases := []negCase{
		{"queue_i1_processing_owned", "processing without worker", "public",
			`INSERT INTO async_operations (operation_id, bank_id, operation_type, status, task_payload) VALUES ('` + op(1) + `', 'b1', 'retain', 'processing', '{}')`},
		{"queue_i2_pending_not_owned", "pending with worker", "public",
			`INSERT INTO async_operations (operation_id, bank_id, operation_type, status, task_payload, worker_id) VALUES ('` + op(2) + `', 'b1', 'retain', 'pending', '{}', 'w1')`},
		{"queue_i3_one_run_per_key", "two runs of one document", "public",
			`INSERT INTO async_operations (operation_id, bank_id, operation_type, status, task_payload, worker_id, claimed_at, serialization_key) VALUES
			 ('` + op(3) + `', 'b1', 'retain', 'processing', '{}', 'w1', now(), 'd1'), ('` + op(4) + `', 'b1', 'retain', 'processing', '{}', 'w2', now(), 'd1')`},
		{"queue_i4_one_run_per_bank", "two consolidations", "public",
			`INSERT INTO async_operations (operation_id, bank_id, operation_type, status, task_payload, worker_id, claimed_at) VALUES
			 ('` + op(5) + `', 'b1', 'consolidation', 'processing', '{}', 'w1', now()), ('` + op(6) + `', 'b1', 'consolidation', 'processing', '{}', 'w2', now())`},
		{"queue_i5_payloadless_not_processing", "parent processing", "public",
			`INSERT INTO async_operations (operation_id, bank_id, operation_type, status, worker_id, claimed_at) VALUES ('` + op(7) + `', 'b1', 'batch_retain', 'processing', 'w1', now())`},
		{"queue_i6_completed_clean", "completed with error", "public",
			`UPDATE async_operations SET error_message = 'boom' WHERE operation_id = '` + p(0x103) + `'`},
		{"queue_i7_retry_count", "negative retry count", "public",
			`UPDATE async_operations SET retry_count = -1 WHERE operation_id = '` + p(0x103) + `'`},
		{"queue_i8_child_parent_same_bank", "missing parent", "public",
			`INSERT INTO async_operations (operation_id, bank_id, operation_type, status, completed_at, worker_id, claimed_at, task_payload, result_metadata) VALUES
			 ('` + op(8) + `', 'b1', 'retain', 'completed', now(), 'w1', now(), '{}', '{"parent_operation_id": "{X}"}')`},
		{"queue_i8_child_parent_same_bank", "parent in another bank", "public",
			`INSERT INTO async_operations (operation_id, bank_id, operation_type, status, completed_at, worker_id, claimed_at, task_payload, result_metadata) VALUES
			 ('` + op(8) + `', 'b''2', 'retain', 'completed', now(), 'w1', now(), '{}', '{"parent_operation_id": "{P1}"}')`},
		{"queue_i9_parent_terminal", "stranded parent", "public",
			`INSERT INTO async_operations (operation_id, bank_id, operation_type, status, task_payload) VALUES ('` + op(9) + `', 'b1', 'batch_retain', 'pending', NULL);
			 INSERT INTO async_operations (operation_id, bank_id, operation_type, status, completed_at, worker_id, claimed_at, task_payload, result_metadata) VALUES
			 ('` + op(10) + `', 'b1', 'retain', 'completed', now(), 'w1', now(), '{}', '{"parent_operation_id": "` + op(9) + `"}')`},
		{"queue_no_future_retry", "retry due after the clock", "public",
			`INSERT INTO async_operations (operation_id, bank_id, operation_type, status, task_payload, next_retry_at) VALUES ('` + op(11) + `', 'b1', 'retain', 'pending', '{}', '{T1}')`},
		{"links_endpoints_same_bank", "dangling endpoint", "public",
			`INSERT INTO memory_links (from_unit_id, to_unit_id, link_type, weight, bank_id) VALUES ('{U1}', '{X}', 'temporal', 0.5, 'b1')`},
		{"links_endpoints_same_bank", "link labelled with another bank", "public",
			`UPDATE memory_links SET bank_id = 'b''2' WHERE from_unit_id = '{U2}' AND to_unit_id = '{U1}' AND link_type = 'temporal'`},
		{"links_temporal_weight", "temporal below 0.3", "public",
			`UPDATE memory_links SET weight = 0.2 WHERE from_unit_id = '{U1}' AND to_unit_id = '{U2}' AND link_type = 'temporal'`},
		{"links_semantic_weight", "semantic below 0.7", "public",
			`UPDATE memory_links SET weight = 0.5 WHERE from_unit_id = '{U1}' AND to_unit_id = '{U2}' AND link_type = 'semantic'`},
		{"links_caused_by_weight", "caused_by below 1", "public",
			`UPDATE memory_links SET weight = 0.9 WHERE link_type = 'caused_by'`},
		{"links_no_self_nonsemantic", "temporal self-link", "public",
			`INSERT INTO memory_links (from_unit_id, to_unit_id, link_type, weight, bank_id) VALUES ('{U1}', '{U1}', 'temporal', 1.0, 'b1')`},
		{"links_semantic_self_once", "unit without self-link", "public",
			`DELETE FROM memory_links WHERE from_unit_id = '{U2}' AND to_unit_id = '{U2}'`},
		{"links_semantic_self_once", "observation with self-link", "public",
			`INSERT INTO memory_links (from_unit_id, to_unit_id, link_type, weight, bank_id) VALUES ('{U3}', '{U3}', 'semantic', 1.0, 'b1')`},
		{"links_semantic_self_once", "two self-links", "public",
			`INSERT INTO entities (id, bank_id, canonical_name) VALUES ('{X}', 'b1', 'Self');
			 INSERT INTO memory_links (from_unit_id, to_unit_id, link_type, entity_id, weight, bank_id) VALUES ('{U1}', '{U1}', 'semantic', '{X}', 1.0, 'b1')`},
		{"links_semantic_self_once", "no self-link, 19 identical embeddings", "public",
			dupUnits(19) + `DELETE FROM memory_links WHERE from_unit_id = '{U1}' AND to_unit_id = '{U1}'`},
		{"links_semantic_self_once", "no self-link, later chunk that is not the last", "public",
			`UPDATE chunks SET created_at = created_at + interval '1 hour' WHERE document_id = 'd1';
			 DELETE FROM memory_links WHERE from_unit_id = '{U1}' AND to_unit_id = '{U1}'`},
		{"obs_sources_exist", "missing source", "public",
			`UPDATE memory_units SET source_memory_ids = source_memory_ids || '{X}'::uuid, proof_count = 3 WHERE id = '{U3}'`},
		{"obs_proof_count", "proof_count off", "public",
			`UPDATE memory_units SET proof_count = 5 WHERE id = '{U3}'`},
		{"obs_sources_distinct", "duplicate source", "public",
			`UPDATE memory_units SET source_memory_ids = ARRAY['{U1}', '{U1}', '{U2}']::uuid[] WHERE id = '{U3}'`},
		{"obs_sources_nonempty", "observation without sources", "public",
			`UPDATE memory_units SET source_memory_ids = '{}', proof_count = 0 WHERE id = '{U3}'`},
		{"obs_sources_nonempty", "observation with NULL sources", "public",
			`UPDATE memory_units SET source_memory_ids = NULL WHERE id = '{U3}'`},
		{"obs_sources_stamped", "source requeued", "public",
			`UPDATE memory_units SET consolidated_at = NULL WHERE id = '{U2}'`},
		{"obs_history_live", "history of a deleted observation", "public",
			`INSERT INTO observation_history (observation_id, bank_id, content) VALUES ('{X}', 'b1', '{}')`},
		{"obs_history_live", "history of a world fact", "public",
			`INSERT INTO observation_history (observation_id, bank_id, content) VALUES ('{U1}', 'b1', '{}')`},
		{"obs_history_live", "history under another bank", "public",
			`INSERT INTO observation_history (observation_id, bank_id, content) VALUES ('{U3}', 'b''2', '{}')`},
		{"obs_history_max_entries", "51 entries", "public",
			`INSERT INTO observation_history (observation_id, bank_id, content) SELECT '{U3}', 'b1', '{}' FROM generate_series(1, 50)`},
		{"mm_one_submitted_refresh", "two submits of one model", "public",
			`INSERT INTO async_operations (operation_id, bank_id, operation_type, status, task_payload) VALUES ('` + op(12) + `', 'b1', 'refresh_mental_model', 'pending', '{"mental_model_id": "page-mm"}')`},
		{"mm_history_max_entries", "51 versions", "public",
			`INSERT INTO mental_model_history (mental_model_id, bank_id, content) VALUES ('page-mm', 'b1', '{"content": "x"}')`},
		{"mm_history_max_entries", "51 failures", "public",
			`INSERT INTO mental_model_history (mental_model_id, bank_id, content) VALUES ('page-mm', 'b1', '{"kind": "refresh_failed"}')`},
		{"mm_pinned_description", "empty description", "public",
			`UPDATE mental_models SET description = '' WHERE id = 'page-mm'`},
		{"pages_tree_acyclic", "a folder in itself", "public",
			`UPDATE knowledge_pages SET parent_id = id WHERE id = 'public-kf-1';
			 UPDATE knowledge_pages SET parent_id = NULL WHERE id = 'public-kf-2'`},
		{"pages_model_same_bank", "page without a model", "public",
			`UPDATE knowledge_pages SET mental_model_id = NULL WHERE kind = 'page'`},
		{"pages_model_same_bank", "folder with a model", "public",
			`UPDATE knowledge_pages SET mental_model_id = 'page-mm' WHERE id = 'public-kf-1'`},
		{"pages_model_same_bank", "parent in another bank", "public",
			`INSERT INTO knowledge_pages (id, bank_id, parent_id, kind, name) VALUES ('kf-x', 'b''2', 'public-kf-1', 'folder', 'Elsewhere')`},
		{"units_vector_dims", "3-dim embedding", "public",
			`DO $$ DECLARE i text; BEGIN
			   FOR i IN SELECT indexrelid::regclass::text FROM pg_index WHERE indrelid = 'memory_units'::regclass AND indexrelid::regclass::text LIKE 'idx_mu_emb_%' LOOP
			     EXECUTE 'DROP INDEX ' || i; END LOOP; END $$;
			 ALTER TABLE memory_units ALTER COLUMN embedding TYPE public.vector;
			 INSERT INTO memory_units (id, bank_id, text, fact_type, embedding) VALUES ('{X}', 'b1', 'small', 'world', '[1,2,3]')`},
		{"chunks_index_dense", "gap in chunk_index", "public",
			`INSERT INTO chunks (chunk_id, document_id, bank_id, chunk_index, chunk_text) VALUES ('b1_d1_5', 'd1', 'b1', 5, 'gap')`},
		{"units_chunk_same_document", "chunk of another document", "public",
			`INSERT INTO documents (id, bank_id) VALUES ('d2', 'b1');
			 INSERT INTO chunks (chunk_id, document_id, bank_id, chunk_index, chunk_text) VALUES ('b1_d2_0', 'd2', 'b1', 0, 'other');
			 INSERT INTO memory_units (id, bank_id, document_id, chunk_id, text, fact_type) VALUES ('{X}', 'b1', 'd1', 'b1_d2_0', 'mixed', 'world')`},
		{"unit_entities_same_bank", "entity of another bank", "public",
			`INSERT INTO entities (id, bank_id, canonical_name) VALUES ('{X}', 'b''2', 'Bob');
			 INSERT INTO unit_entities (unit_id, entity_id) VALUES ('{U1}', '{X}')`},
		{"bank_refs_exist", "entity of no bank", "public",
			`INSERT INTO entities (id, bank_id, canonical_name) VALUES ('{X}', 'ghost', 'Casper')`},
		{"bank_vector_indexes", "missing index", "public",
			`DROP INDEX idx_mu_emb_obsv_` + strings.ReplaceAll(id("public", 0xb2), "-", "")[:16]},
		{"bank_vector_indexes", "wrong predicate", "public",
			`DROP INDEX idx_mu_emb_worl_` + strings.ReplaceAll(id("public", 0xb2), "-", "")[:16] + `;
			 CREATE INDEX idx_mu_emb_worl_` + strings.ReplaceAll(id("public", 0xb2), "-", "")[:16] + ` ON memory_units USING hnsw (embedding vector_cosine_ops) WHERE fact_type = 'world' AND bank_id = 'b1'`},
		{"bank_vector_indexes", "index of a deleted bank", "public",
			`INSERT INTO banks (bank_id, internal_id) VALUES ('b3', '` + p(0xb3) + `');
			 ` + bankIndexDDL("public", "b3", p(0xb3)) + `
			 DROP INDEX idx_mu_emb_worl_` + strings.ReplaceAll(p(0xb3), "-", "")[:16] + `;
			 DROP INDEX idx_mu_emb_expr_` + strings.ReplaceAll(p(0xb3), "-", "")[:16] + `;
			 DELETE FROM banks WHERE bank_id = 'b3'`},
		{"bank_vector_indexes_lazy", "per-bank index", "public",
			bankIndexDDL("public", "b1", id("public", 0xb1))[:strings.Index(bankIndexDDL("public", "b1", id("public", 0xb1)), "\n")]},
		{"bank_vector_indexes_lazy", "vector_index_maintenance operation", "public",
			`INSERT INTO async_operations (operation_id, bank_id, operation_type, status, task_payload) VALUES ('` + op(20) + `', 'b1', 'vector_index_maintenance', 'pending', '{}')`},
		{"invalidated_fk_presence", "FK missing", "public",
			`ALTER TABLE invalidated_memory_units DROP CONSTRAINT invalidated_mu_document_fkey`},
		{"documents_content_hash", "hash of another text", "public",
			`UPDATE documents SET content_hash = encode(sha256('hello world'::bytea), 'hex') WHERE id = 'd1'`},
		{"cross_schema_refs", "observation source in public", "tenant_b",
			`UPDATE memory_units SET source_memory_ids = source_memory_ids || '{U1}'::uuid, proof_count = 3 WHERE id = '` + id("tenant_b", 3) + `'`},
		{"cross_schema_refs", "parent operation in public", "tenant_b",
			`INSERT INTO async_operations (operation_id, bank_id, operation_type, status, completed_at, worker_id, claimed_at, task_payload, result_metadata) VALUES
			 ('` + id("tenant_b", 0x208) + `', 'b1', 'retain', 'completed', now(), 'w1', now(), '{}', '{"parent_operation_id": "{P1}"}')`},
	}
	for i := range cases {
		cases[i].sql = r.Replace(cases[i].sql)
	}
	return cases
}

func TestLoadSuite(t *testing.T) {
	s := suite(t)
	byName := map[string]Invariant{}
	for _, inv := range s.Invariants {
		if inv.Source == "" {
			t.Errorf("%s: no source header", inv.Name)
		}
		byName[inv.Name] = inv
	}
	if got := byName["queue_i9_parent_terminal"].Phase; got != PhaseAfterQuiescence {
		t.Errorf("I9 phase = %q", got)
	}
	if got := byName["documents_content_hash"].Severity; got != VerifyFirst {
		t.Errorf("content hash severity = %q", got)
	}
	if got := byName["bank_vector_indexes"].Requires; len(got) != 1 || got[0] != RequireVectorIndexes {
		t.Errorf("bank_vector_indexes requires %v", got)
	}
	covered := map[string]bool{}
	for _, c := range negatives() {
		if _, ok := byName[c.inv]; !ok {
			t.Errorf("negative case for unknown invariant %s", c.inv)
		}
		covered[c.inv] = true
	}
	for name := range byName {
		if !covered[name] {
			t.Errorf("%s has no negative fixture", name)
		}
	}
}

func TestPositive(t *testing.T) {
	s := suite(t)
	conn, _ := newDB(t, true)
	rep, err := Run(context.Background(), conn, s, runOpts)
	if err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	_ = rep.WriteText(&buf)
	if !rep.OK {
		t.Errorf("baseline fails:\n%s", buf.String())
	}
	if want := 2 * len(s.Invariants); len(rep.Results) != want {
		t.Errorf("%d results, want %d (no status log installed)", len(rep.Results), want)
	}
	for _, res := range rep.Results {
		want := "PASS"
		if res.Name == "invalidated_fk_presence" && res.Schema == "tenant_b" {
			want = "INFO"
		}
		if res.Name == "bank_vector_indexes_lazy" {
			want = "SKIP"
		}
		if res.Status() != want {
			t.Errorf("%s/%s: %s, want %s\n%s", res.Schema, res.Name, res.Status(), want, strings.Join(res.Sample, "\n"))
		}
	}
	if !sort.SliceIsSorted(rep.Results, func(i, j int) bool { return rep.Results[i].Schema < rep.Results[j].Schema }) {
		t.Error("results not ordered by schema")
	}

	rep, err = Run(context.Background(), conn, s, Options{Now: t0})
	if err != nil {
		t.Fatal(err)
	}
	skipped := map[string]bool{}
	for _, res := range rep.Results {
		if res.Skipped != "" && res.Schema == "public" {
			skipped[res.Name] = true
		}
	}
	for _, name := range []string{"queue_i9_parent_terminal", "queue_no_future_retry", "bank_vector_indexes"} {
		if !skipped[name] {
			t.Errorf("%s not skipped without --phase/--vector-indexes", name)
		}
	}
}

func TestLazyVectorIndexes(t *testing.T) {
	s := suite(t)
	conn, _ := newDB(t, false)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, dropBankIndexes(id("public", 0xb1))+"; "+dropBankIndexes(id("public", 0xb2))); err != nil {
		t.Fatal(err)
	}
	opts := runOpts
	opts.VectorIndexes, opts.LazyVectorIndexes = false, true
	rep, err := Run(ctx, conn, s, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, res := range rep.Results {
		want := "PASS"
		if res.Name == "bank_vector_indexes" {
			want = "SKIP"
		}
		if res.Status() != want {
			t.Errorf("%s: %s, want %s\n%s", res.Name, res.Status(), want, strings.Join(res.Sample, "\n"))
		}
	}
}

func TestRunIsReadOnly(t *testing.T) {
	conn, _ := newDB(t, false)
	s := &Suite{Invariants: []Invariant{{Name: "writes", Severity: Gate,
		SQL: "INSERT INTO banks (bank_id) VALUES ('w') RETURNING bank_id"}}}
	if _, err := Run(context.Background(), conn, s, Options{}); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("write inside Run: err = %v, want read-only transaction error", err)
	}
}

func TestNegative(t *testing.T) {
	s := suite(t)
	byName := map[string]Invariant{}
	for _, inv := range s.Invariants {
		byName[inv.Name] = inv
	}
	conn, _ := newDB(t, true)
	ctx := context.Background()
	for _, c := range negatives() {
		t.Run(c.inv+"/"+c.name, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := Configure(ctx, tx, c.schema, runOpts); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(byName[c.inv].Requires, RequireLazyVectorIndexes) {
				if _, err := tx.Exec(ctx, dropBankIndexes(id("public", 0xb1))+"; "+dropBankIndexes(id("public", 0xb2))); err != nil {
					t.Fatal(err)
				}
			}
			before, _, err := Eval(ctx, tx, byName[c.inv].SQL, 5)
			if err != nil || before != 0 {
				t.Fatalf("before mutation: rows=%d err=%v", before, err)
			}
			if _, err := tx.Exec(ctx, c.sql); err != nil {
				t.Fatal("mutation:", err)
			}
			n, sample, err := Eval(ctx, tx, byName[c.inv].SQL, 5)
			if err != nil {
				t.Fatal(err)
			}
			if n != 1 {
				t.Fatalf("rows = %d, want 1: %v", n, sample)
			}
		})
	}
}

// dupUnits adds n world units of bank b1 with U1's embedding, each with its own self-link.
func dupUnits(n int) string {
	return fmt.Sprintf(`INSERT INTO memory_units (id, bank_id, text, fact_type, embedding)
		 SELECT gen_random_uuid(), 'b1', 'dup ' || g, 'world', %s FROM generate_series(1, %d) g;
		 INSERT INTO memory_links (from_unit_id, to_unit_id, link_type, weight, bank_id)
		 SELECT id, id, 'semantic', 1.0, 'b1' FROM memory_units WHERE text LIKE 'dup %%';
		 `, emb, n)
}

// TestSelfLinkExemptions: the cases where the reference writes no self-link (H-20, and the 1.3.3 append re-cut).
func TestSelfLinkExemptions(t *testing.T) {
	s := suite(t)
	var sql string
	for _, inv := range s.Invariants {
		if inv.Name == "links_semantic_self_once" {
			sql = inv.SQL
		}
	}
	conn, _ := newDB(t, true)
	ctx := context.Background()
	p := func(n int) string { return id("public", n) }
	for name, mut := range map[string]string{
		"delta-written chunk": `UPDATE chunks SET created_at = created_at + interval '1 hour' WHERE chunk_id = 'b1_d1_1';
			 DELETE FROM memory_links WHERE from_unit_id = '` + p(2) + `' AND to_unit_id = '` + p(2) + `'`,
		"append re-cut last chunk": `UPDATE chunks SET created_at = created_at + interval '1 hour' WHERE document_id = 'd1';
			 DELETE FROM memory_links WHERE from_unit_id = '` + p(2) + `' AND to_unit_id = '` + p(2) + `'`,
		"20 identical embeddings": dupUnits(20) + `DELETE FROM memory_links WHERE from_unit_id = '` + p(1) + `' AND to_unit_id = '` + p(1) + `'`,
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := Configure(ctx, tx, "public", runOpts); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, mut); err != nil {
				t.Fatal("mutation:", err)
			}
			if n, sample, err := Eval(ctx, tx, sql, 5); err != nil || n != 0 {
				t.Fatalf("rows = %d, err = %v, want 0: %v", n, err, sample)
			}
		})
	}
}

func TestStatusLog(t *testing.T) {
	s := suite(t)
	conn, url := newDB(t, false)
	ctx := context.Background()
	before := schemaDump(t, url)
	if err := InstallStatusLog(ctx, conn, s); err != nil {
		t.Fatal(err)
	}
	if err := InstallStatusLog(ctx, conn, s); err != nil {
		t.Fatal("second install:", err)
	}
	after := schemaDump(t, url)
	if diff := lineDiff(before, after); len(diff) > 0 {
		t.Errorf("trigger changes the Hindsight schema beyond harness_* objects:\n%s", strings.Join(diff, "\n"))
	}

	p := func(n int) string { return id("public", 0x300+n) }
	steps := []string{
		// allowed: claim, finish; payload-less parent rolls up; retry; cancel and retry; prune; bank delete cascade
		`INSERT INTO async_operations (operation_id, bank_id, operation_type, status, task_payload) VALUES
		   ('` + p(1) + `', 'b1', 'retain', 'pending', '{}'), ('` + p(2) + `', 'b1', 'batch_retain', 'pending', NULL),
		   ('` + p(3) + `', 'b1', 'retain', 'pending', '{}'), ('` + p(4) + `', 'b''2', 'retain', 'pending', '{}')`,
		`UPDATE async_operations SET status = 'processing', worker_id = 'w1', claimed_at = now() WHERE operation_id = '` + p(1) + `'`,
		`UPDATE async_operations SET status = 'completed', completed_at = now() WHERE operation_id = '` + p(1) + `'`,
		`UPDATE async_operations SET status = 'completed', completed_at = now() WHERE operation_id = '` + p(2) + `'`,
		`UPDATE async_operations SET status = 'processing', worker_id = 'w1', claimed_at = now() WHERE operation_id = '` + p(3) + `'`,
		`UPDATE async_operations SET status = 'pending', worker_id = NULL, claimed_at = NULL WHERE operation_id = '` + p(3) + `'`,
		`UPDATE async_operations SET status = 'cancelled' WHERE operation_id = '` + p(3) + `'`,
		`UPDATE async_operations SET status = 'pending' WHERE operation_id = '` + p(3) + `'`,
		`DELETE FROM async_operations WHERE operation_id = '` + p(1) + `'`,
		`DELETE FROM banks WHERE bank_id = 'b''2'`,
		dropBankIndexes(id("public", 0xb2)),
		// forbidden: a cancelled row is claimed again
		`UPDATE async_operations SET status = 'cancelled' WHERE operation_id = '` + p(3) + `'`,
		`UPDATE async_operations SET status = 'processing', worker_id = 'w1', claimed_at = now() WHERE operation_id = '` + p(3) + `'`,
	}
	for _, q := range steps {
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var logged int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM harness._status_log").Scan(&logged); err != nil || logged != 11 {
		t.Errorf("status log rows = %d (%v), want 11", logged, err)
	}
	var gone bool
	if err := conn.QueryRow(ctx, "SELECT bank_gone FROM harness._status_log WHERE operation_id = $1", p(4)).Scan(&gone); err != nil || !gone {
		t.Errorf("bank-delete cascade: bank_gone = %v (%v)", gone, err)
	}
	rep, err := Run(ctx, conn, s, runOpts)
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK {
		t.Fatal("forbidden transition passed")
	}
	var found bool
	for _, res := range rep.Results {
		if res.Name != StatusLogName {
			if res.Status() == "FAIL" {
				t.Errorf("%s/%s fails: %v", res.Schema, res.Name, res.Sample)
			}
			continue
		}
		found = true
		if res.Rows != 1 || !strings.Contains(res.Sample[0], "| cancelled | processing |") {
			t.Errorf("status log: rows=%d sample=%v, want one cancelled→processing", res.Rows, res.Sample)
		}
	}
	if !found {
		t.Error("status log not checked")
	}
}

// schemaDump is pg_dump --schema-only of the Hindsight schema without the harness schema.
func schemaDump(t *testing.T, url string) []string {
	t.Helper()
	out, err := exec.Command(filepath.Join(pgBin, "pg_dump"), "--schema-only", "--exclude-schema=harness", "-d", url).Output()
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, `\restrict`) || strings.HasPrefix(l, `\unrestrict`) {
			continue
		}
		lines = append(lines, l)
	}
	return lines
}

// lineDiff lists lines added or removed by the install, ignoring the harness_ trigger and blank or
// bare comment separators around it.
func lineDiff(before, after []string) []string {
	count := map[string]int{}
	for _, l := range before {
		count[l]++
	}
	for _, l := range after {
		count[l]--
	}
	var diff []string
	for l, n := range count {
		if n == 0 || l == "" || l == "--" || strings.Contains(l, "harness_status_log") {
			continue
		}
		diff = append(diff, fmt.Sprintf("%+d %s", -n, l))
	}
	sort.Strings(diff)
	return diff
}
