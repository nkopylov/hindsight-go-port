//go:build integration

package apiserver

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/filestore/azuretest"
	"github.com/nkopylov/hindsight-go-port/internal/filestore/s3test"
)

const switchDim = 1536

func switchDB(t *testing.T) (*pgx.Conn, func(extra ...string) (int, string)) {
	t.Helper()
	ctx := context.Background()
	url := dbtest.URL(t)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	const name = "check_switch"
	drop := func() { _, _ = conn.Exec(ctx, "DROP SCHEMA IF EXISTS "+name+" CASCADE") }
	drop()
	t.Cleanup(func() { drop(); _ = conn.Close(ctx) })
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{name}, Configured: name, Dim: switchDim, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "SET search_path TO "+name+", public"); err != nil {
		t.Fatal(err)
	}
	return conn, func(extra ...string) (int, string) {
		var out bytes.Buffer
		env := append([]string{"HINDSIGHT_API_DATABASE_URL=" + url, "HINDSIGHT_API_DATABASE_SCHEMA=" + name, "HINDSIGHT_API_LLM_API_KEY=x",
			"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=x"}, extra...)
		code := runCheckSwitch([]string{"--working-dir", t.TempDir()}, env, &out, &out)
		return code, out.String()
	}
}

func TestCheckSwitchDatabase(t *testing.T) {
	conn, check := switchDB(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(context.Background(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	want := func(code int, out string, exit int, lines ...string) {
		t.Helper()
		if code != exit {
			t.Errorf("exit %d, want %d\n%s", code, exit, out)
		}
		for _, l := range lines {
			if !strings.Contains(out, l) {
				t.Errorf("missing %q in\n%s", l, out)
			}
		}
	}

	code, out := check()
	want(code, out, 0, "nothing to migrate", "You can switch. Nothing you use was found missing.")

	exec(`INSERT INTO banks (bank_id, config) VALUES ('a', '{"knowledge_banks": ["kb"], "session_retention_days": 3, "retain_mission": "x"}'), ('b', '{}')`)
	exec(`INSERT INTO banks (bank_id, kind) VALUES ('kb', 'knowledge')`)
	exec(`INSERT INTO session_turns (bank_id, session_id, seq, message_id, role, created_at) VALUES
		('a', 's', 1, 'm1', 'user', now() - interval '4 days'), ('b', 's', 1, 'm1', 'user', now() - interval '4 days'), ('b', 's', 2, 'm2', 'user', now() - interval '9 days')`)
	exec(`INSERT INTO async_operations (bank_id, operation_type, status, created_at) VALUES
		('a', 'file_convert_retain', 'completed', now()), ('a', 'vector_index_maintenance', 'completed', now()), ('a', 'knowledge_ingest', 'completed', now() - interval '60 days'), ('a', 'export_bank', 'completed', now())`)
	code, out = check()
	want(code, out, 0, "LOSE  knowledge banks (1, with 0 documents) cannot be searched or filled: HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=local is not available", "vector_index_maintenance (1)",
		"session turns past their retention (2)", "You can switch, without the 2 LOSE above.")
	if strings.Contains(out, "knowledge_ingest") || strings.Contains(out, "export_bank") || strings.Contains(out, "file_convert_retain") || strings.Contains(out, "retain_mission") {
		t.Errorf("names what is not used or is supported\n%s", out)
	}

	exec(`INSERT INTO async_operations (bank_id, operation_type, status, task_payload) VALUES
		('a', 'file_convert_retain', 'pending', '{}'), ('a', 'knowledge_ingest', 'pending', '{}'), ('a', 'vector_index_maintenance', 'pending', '{}'), ('a', 'import_bank', 'pending', '{}'), ('a', 'retain', 'pending', '{"_file_metadata": {}}'), ('a', 'retain', 'pending', '{}')`)
	code, out = check()
	want(code, out, 1, "STOP  tasks wait in the queue that would fail here: knowledge_ingest (1), vector_index_maintenance (1). Let Hindsight finish them", "solve the 1 STOP")
	exec(`DELETE FROM async_operations`)

	bucket := s3test.New(t)
	code, out = check(bucket.Environ()...)
	want(code, out, 0, "ok    files are kept in S3; there is none yet to try the bucket with")
	exec(`INSERT INTO attachments (bank_id, document_id, short_id, storage_key, media_type, byte_size, attachment_hash) VALUES ('a', 'd', 's', 'k', 'image/png', 1, 'h')`)
	code, out = check(bucket.Environ()...)
	want(code, out, 0, "the file k is not in the bucket. Files stored before the change to S3 stay in Postgres")
	bucket.Put("k", "x")
	code, out = check(append(bucket.Environ(), "AWS_PROXY_URL=http://p")...)
	want(code, out, 0, "ok    the S3 bucket with 1 attachments and documents can be read", "AWS_PROXY_URL set without effect")
	bucket.Before = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(http.StatusForbidden); return true }
	code, out = check(bucket.Environ()...)
	want(code, out, 1, "STOP  the S3 bucket with 1 attachments and documents cannot be read: The operation lacked the necessary privileges")
	azure := azuretest.New(t)
	code, out = check(azure.Environ()...)
	want(code, out, 0, "the file k is not in the bucket. Files stored before the change to Azure stay in Postgres")
	azure.Put("k", "x")
	code, out = check(azure.Environ()...)
	want(code, out, 0, "ok    the Azure bucket with 1 attachments and documents can be read")
	gcs := s3test.New(t)
	gcs.Put("k", "x")
	code, out = check(gcs.GCSEnviron(s3test.ServiceAccount(t))...)
	want(code, out, 0, "ok    the Google Cloud Storage bucket with 1 attachments and documents can be read")
	code, out = check("HINDSIGHT_API_FILE_STORAGE_TYPE=azure")
	want(code, out, 1, "HINDSIGHT_API_FILE_STORAGE_AZURE_CONTAINER is required for Azure storage")
	code, out = check("HINDSIGHT_API_FILE_STORAGE_TYPE=s3")
	want(code, out, 1, "HINDSIGHT_API_FILE_STORAGE_S3_BUCKET is required for S3 storage")
	exec(`DELETE FROM attachments`)

	exec(`INSERT INTO memory_units (bank_id, text, event_date, fact_type, embedding) VALUES ('a', 'x', now(), 'world', array_fill(0.1, ARRAY[1536])::vector)`)
	code, out = check("HINDSIGHT_API_EMBEDDINGS_PROVIDER=local")
	want(code, out, 1, "vectors of 1536 dimensions, and local BAAI/bge-small-en-v1.5 makes 384")

	for _, w := range []struct {
		version, line string
		exit          int
	}{
		{"05867433a58c", "STOP  schema \"check_switch\" is at alembic revision 05867433a58c, older than", 1},
		{"ffffffffffff", "which this server does not know", 1},
		{"d4f8b2e6a1c9", "the first start migrates it to 987888d4c7fa, one way", 0},
	} {
		exec(`UPDATE alembic_version SET version_num = $1`, w.version)
		code, out = check()
		want(code, out, w.exit, w.line)
	}
	code, out = check("HINDSIGHT_API_RUN_MIGRATIONS_ON_STARTUP=false")
	want(code, out, 1, "needs a migration")
}

func TestCheckSwitchKnowledge(t *testing.T) {
	conn, check := switchDB(t)
	t.Setenv("PATH", t.TempDir()) // no ffmpeg
	exec := func(sql string) {
		t.Helper()
		if _, err := conn.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	voyage := []string{"HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=voyage", "HINDSIGHT_API_KB_EMBEDDINGS_API_KEY=x"}
	dims := func(n string) []string { return append(voyage[:2:2], "HINDSIGHT_API_KB_EMBEDDINGS_DIMENSIONS="+n) }
	for _, step := range []struct {
		name, sql string
		env       []string
		exit      int
		want      string
	}{
		{"none", "", nil, 0, "ok    no knowledge banks"},
		{"without passages", "INSERT INTO banks (bank_id, kind) VALUES ('kb', 'knowledge'); INSERT INTO async_operations (bank_id, operation_type, status) VALUES ('kb', 'knowledge_ingest', 'pending')",
			voyage, 0, "ok    knowledge banks (1, with 0 documents) hold no vectors yet"},
		{"waiting tasks", "", nil, 1, "STOP  tasks wait in the queue that would fail here: knowledge_ingest (1)"},
		{"no key", "", voyage[:1], 1, "HINDSIGHT_API_KB_EMBEDDINGS_API_KEY (or VOYAGE_API_KEY)"},
		{"model unknown", `DELETE FROM async_operations; ALTER TABLE kb_passages ALTER COLUMN embedding TYPE vector(3);
			INSERT INTO kb_documents (bank_id, document_id, content_type, media_type, content_hash, status) VALUES ('kb', 'd', 'audio/mpeg', 'audio', 'h', 'ready');
			INSERT INTO kb_passages (bank_id, document_id, idx, modality, embedding) VALUES ('kb', 'd', 0, 'audio', '[1,0,0]')`,
			voyage, 0, "note  knowledge banks (1, with 1 documents) have vectors of 3 dimensions; check that voyage voyage-multimodal-3.5 is the model"},
		{"same size", "", dims("3"), 0, "ok    the vectors of your knowledge banks (1, with 1 documents) and voyage voyage-multimodal-3.5 have 3 dimensions"},
		{"other size", "", dims("1024"), 0, "LOSE  knowledge banks (1, with 1 documents) cannot be searched or filled: their vectors have 3 dimensions, and voyage voyage-multimodal-3.5 makes 1024"},
		{"text provider", "", []string{"HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=text"}, 0, "have 3 dimensions, and openai text-embedding-3-small makes 1536"},
		{"local", "", nil, 0, "banks filled with local need to be ingested again"},
		{"off", "", []string{"HINDSIGHT_API_ENABLE_KB=false"}, 0, "HINDSIGHT_API_ENABLE_KB=false"},
		{"audio", "", dims("3"), 0, "LOSE  audio and video in knowledge banks (1 documents): what is stored stays searchable, but new files are refused until ffmpeg and ffprobe are on the PATH"},
		{"strategies", "", append(dims("3"), `HINDSIGHT_API_KB_INGEST_STRATEGIES={"a": "m:C"}`), 1, "STOP  "},
		{"store", "", append(dims("3"), "HINDSIGHT_API_KB_STORE_EXTENSION=m:C"), 1, "STOP  "},
		{"waiting audio", "UPDATE kb_documents SET status = 'pending'", dims("3"), 1, "STOP  audio or video files wait to be ingested (1)"},
		{"other backend", "UPDATE kb_documents SET status = 'ready'; CREATE INDEX idx_kbp_emb_0123456789abcdef ON kb_passages USING ivfflat (embedding vector_cosine_ops)",
			dims("3"), 1, "STOP  Cannot start: knowledge-bank passages are on vector extension ivfflat"},
	} {
		if step.sql != "" {
			exec(step.sql)
		}
		if code, out := check(step.env...); code != step.exit || !strings.Contains(out, step.want) {
			t.Errorf("%s: exit %d, want %d with %q in\n%s", step.name, code, step.exit, step.want, out)
		}
	}
}
