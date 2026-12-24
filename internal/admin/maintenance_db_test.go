package admin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings/dimension"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
	"github.com/nkopylov/hindsight-go-port/internal/filestore/s3test"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
)

type db struct {
	t      *testing.T
	conn   *pgx.Conn
	schema string
	url    string
}

// newSchema is a migrated schema of its own; %s in the SQL of its helpers is the schema.
func newSchema(t *testing.T, url string) *db {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	d := &db{t: t, conn: conn, schema: "adm_" + ids.NewHex()[:12], url: url}
	d.start()
	t.Cleanup(func() { exec(t, conn, "DROP SCHEMA IF EXISTS "+d.schema+" CASCADE") })
	return d
}

func testURL(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Postgres")
	}
	return dbtest.URL(t)
}

func (d *db) start() {
	d.t.Helper()
	if _, err := schema.Startup(context.Background(), d.url, schema.Options{Schemas: []string{d.schema}, Configured: d.schema, RunMigrations: true}); err != nil {
		d.t.Fatal(err)
	}
}

func (d *db) sql(s string) string { return strings.ReplaceAll(s, "%s", d.schema) }

func (d *db) exec(sql string, args ...any) {
	d.t.Helper()
	exec(d.t, d.conn, d.sql(sql), args...)
}

func (d *db) count(sql string, args ...any) int {
	d.t.Helper()
	return scalar[int](d.t, d.conn, d.sql("SELECT count(*) FROM "+sql), args...)
}

func (d *db) strings(sql string, args ...any) []string {
	d.t.Helper()
	out, err := queryStrings(context.Background(), tx.New(d.conn, 0), d.sql(sql), args...)
	if err != nil {
		d.t.Fatalf("%s: %v", sql, err)
	}
	return out
}

func (d *db) connect(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, d.url) }

func (d *db) indexes() []string {
	return d.strings(`SELECT indexdef FROM pg_indexes WHERE schemaname = '%s' AND indexname LIKE 'idx\_mu\_emb\_%' ORDER BY indexname`)
}

// seedBank gives the bank rows behind each composite (id, bank_id) key.
func (d *db) seedBank(bank string) {
	d.t.Helper()
	d.exec(`INSERT INTO %s.banks (bank_id) VALUES ($1)`, bank)
	d.exec(`INSERT INTO %s.documents (id, bank_id, original_text) VALUES ('doc', $1, 'text')`, bank)
	d.exec(`INSERT INTO %s.memory_units (bank_id, document_id, text, fact_type, event_date) VALUES ($1, 'doc', 'Alice likes tea', 'world', now())`, bank)
	d.exec(`INSERT INTO %s.mental_models (id, bank_id, subtype, name, source_query, content) VALUES ('mm', $1, 'pinned', 'Model', 'q?', 'c')`, bank)
	d.exec(`INSERT INTO %s.mental_model_history (mental_model_id, bank_id, content) VALUES ('mm', $1, '{}'::jsonb)`, bank)
	d.exec(`INSERT INTO %s.directives (bank_id, name, content) VALUES ($1, 'tone', 'be brief')`, bank)
}

func (d *db) counts(bank string) map[string]int64 {
	d.t.Helper()
	out := map[string]int64{}
	for _, table := range d.strings(`SELECT c.table_name FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE c.table_schema = '%s' AND c.column_name = 'bank_id' AND t.table_type = 'BASE TABLE'`) {
		if n := d.count(`%s.`+table+` WHERE bank_id = $1`, bank); n > 0 {
			out[table] = int64(n)
		}
	}
	return out
}

func (d *db) rename(from, to string, change ...func(*RenameOptions)) (map[string]int64, string, error) {
	d.t.Helper()
	var out bytes.Buffer
	o := RenameOptions{Schema: d.schema, From: from, To: to, Out: &out, ErrOut: &out}
	for _, f := range change {
		f(&o)
	}
	moved, err := RenameBank(context.Background(), d.connect, o)
	return moved, out.String(), err
}

func dryRun(o *RenameOptions) { o.DryRun = true }

const deferrableKeys = `SELECT conrelid::regclass || '.' || conname FROM pg_constraint c
	WHERE contype = 'f' AND connamespace = '%s'::regnamespace AND condeferrable AND NOT condeferred`

func TestDBRenameBank(t *testing.T) {
	url := testURL(t)
	t.Run("moves every row and a dry run none", func(t *testing.T) {
		d := newSchema(t, url)
		d.seedBank("old")
		d.seedBank("bystander")
		before, bystander := d.counts("old"), d.counts("bystander")
		if len(before) != 6 {
			t.Fatalf("seed %v", before)
		}
		moved, _, err := d.rename("old", "new", dryRun)
		if err != nil || !maps.Equal(moved, before) || !maps.Equal(d.counts("old"), before) {
			t.Fatalf("dry run: %v %v", moved, err)
		}
		moved, _, err = d.rename("old", "new")
		if err != nil || !maps.Equal(moved, before) || !maps.Equal(d.counts("new"), before) || len(d.counts("old")) != 0 {
			t.Fatalf("%v %v", moved, err)
		}
		if !maps.Equal(d.counts("bystander"), bystander) {
			t.Error("bystander changed")
		}
		if keys := d.strings(deferrableKeys); len(keys) != 0 {
			t.Errorf("left deferrable: %v", keys)
		}
	})

	t.Run("refuses without changing anything", func(t *testing.T) {
		d := newSchema(t, url)
		d.seedBank("old")
		d.seedBank("taken")
		d.exec(`INSERT INTO %s.bank_aliases (alias, bank_id) VALUES ('next', 'taken')`)
		d.exec(`INSERT INTO %s.async_operations (operation_id, bank_id, operation_type, status) VALUES (gen_random_uuid(), 'old', 'consolidation', 'completed')`)
		before := d.counts("old")
		refused := func(from, to, want string) {
			t.Helper()
			var re *RenameError
			if _, _, err := d.rename(from, to); !errors.As(err, &re) || !strings.Contains(re.Msg, want) {
				t.Errorf("%s -> %s: %v, want %q", from, to, err, want)
			}
		}
		refused("missing", "new", "bank 'missing' does not exist in schema '"+d.schema+"'")
		refused("old", "taken", "bank 'taken' already exists in schema")
		refused("old", "next", "'next' is an alias of bank 'taken'")
		d.exec(`UPDATE %s.async_operations SET status = 'pending'`)
		refused("old", "new", "bank 'old' has 1 pending or processing operation(s)")
		if !maps.Equal(d.counts("old"), before) || len(d.strings(deferrableKeys)) != 0 {
			t.Error("changed")
		}
	})

	t.Run("onto its own alias retires that alias", func(t *testing.T) {
		d := newSchema(t, url)
		d.seedBank("old")
		d.exec(`INSERT INTO %s.bank_aliases (alias, bank_id) VALUES ('next', 'old'), ('keep', 'old')`)
		if _, _, err := d.rename("old", "next"); err != nil {
			t.Fatal(err)
		}
		if got := d.strings(`SELECT alias || '=' || bank_id FROM %s.bank_aliases`); !slices.Equal(got, []string{"keep=next"}) {
			t.Error(got)
		}
	})

	t.Run("rebuilds the vector indexes", func(t *testing.T) {
		d := newSchema(t, url)
		d.seedBank("old")
		d.repair(RepairOptions{Bank: "old"})
		_, out, err := d.rename("old", "it's new")
		if err != nil || !strings.Contains(out, "Vector indexes: 3 rebuilt, 0 dropped, 0 failed\n") {
			t.Fatalf("%v %s", err, out)
		}
		defs := d.indexes()
		if len(defs) != 3 {
			t.Fatal(defs)
		}
		for _, def := range defs {
			if !strings.Contains(def, "'it''s new'::text") {
				t.Error(def)
			}
		}
	})

	t.Run("heals the keys of a killed rename", func(t *testing.T) {
		d := newSchema(t, url)
		d.seedBank("old")
		d.exec(`ALTER TABLE %s.chunks ALTER CONSTRAINT chunks_document_fkey DEFERRABLE INITIALLY IMMEDIATE`)
		d.start() // the server starts on it
		if _, _, err := d.rename("old", "new"); err != nil {
			t.Fatal(err)
		}
		if keys := d.strings(deferrableKeys); len(keys) != 0 {
			t.Errorf("left deferrable: %v", keys)
		}
	})

	t.Run("a cancelled run leaves the bank and its keys as they were", func(t *testing.T) {
		d := newSchema(t, url)
		d.seedBank("old")
		before := d.counts("old")
		other, err := d.connect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = other.Close(context.Background()) }()
		exec(t, other, "BEGIN")
		exec(t, other, d.sql(`SELECT 1 FROM %s.banks WHERE bank_id = 'old' FOR UPDATE`))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, err := RenameBank(ctx, d.connect, RenameOptions{Schema: d.schema, From: "old", To: "new", Out: io.Discard, ErrOut: io.Discard})
			done <- err
		}()
		deadline := clock.Real{}.Now().Add(20 * time.Second)
		for d.count(`pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE '%%s"%FOR UPDATE'`) == 0 {
			if (clock.Real{}).Now().After(deadline) {
				t.Fatal("the rename never waited for the bank row")
			}
			time.Sleep(20 * time.Millisecond)
		}
		if len(d.strings(deferrableKeys)) == 0 {
			t.Error("keys not deferrable while it runs")
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
		exec(t, other, "ROLLBACK")
		if keys := d.strings(deferrableKeys); len(keys) != 0 || !maps.Equal(d.counts("old"), before) {
			t.Errorf("left deferrable: %v; rows %v", keys, d.counts("old"))
		}
	})
}

func (d *db) store(key, data string) {
	d.exec(`INSERT INTO %s.file_storage (storage_key, data) VALUES ($1, $2)`, key, []byte(data))
}

func (d *db) attachment(bank, doc, shortID, key string, age time.Duration) {
	d.t.Helper()
	d.exec(`INSERT INTO %s.attachments (bank_id, document_id, short_id, storage_key, media_type, byte_size, attachment_hash, created_at)
		VALUES ($1, $2, $3, $4, 'image/png', 1, $3, now() - make_interval(secs => $5))`, bank, doc, shortID, key, age.Seconds())
}

func TestDBRenameBankFiles(t *testing.T) {
	url := testURL(t)
	d := newSchema(t, url)
	d.seedBank("old/bank")
	from, to := banks.StoragePrefix(d.schema, "old/bank"), banks.StoragePrefix(d.schema, "new")
	d.store(from+"att/a", "small")
	d.store(from+"att/b", "HINDSIGHT_STORAGE_CHUNK_MANIFEST_V1\n{}")
	d.store(from+"att/b#chunk=000000", "one")
	d.store(from+"att/b#chunk=000001", "two")
	d.store(from+"exports/x.zip", "archive")
	d.store(to+"att/b", "of an earlier bank")
	d.store(to+"att/b#chunk=000000", "stale")
	d.store("legacy/key", "before the tenant layout")
	d.attachment("old/bank", "doc", "aaaaaaaaaaaa", from+"att/a", 0)
	d.attachment("old/bank", "doc", "bbbbbbbbbbbb", from+"att/b", 0)
	d.attachment("old/bank", "doc", "cccccccccccc", "legacy/key", 0)
	d.attachment("old/bank", "doc", "dddddddddddd", from+"att/gone", 0)
	d.exec(`UPDATE %s.documents SET file_storage_key = $1`, from+"files/converted.pdf")

	before := d.counts("old/bank")
	var elsewhere *FilesElsewhereError
	if _, _, err := d.rename("old/bank", "new"); !errors.As(err, &elsewhere) || elsewhere.Files != 1 || elsewhere.First != from+"att/gone" {
		t.Fatalf("a file that is not in the database: %v", err)
	}
	if !maps.Equal(d.counts("old/bank"), before) {
		t.Fatal("changed by a refused rename")
	}

	_, out, err := d.rename("old/bank", "new", func(o *RenameOptions) { o.FilesLost = true })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Warning: " + from + "att/gone has no stored bytes; its row keeps the old key.\n",
		"Warning: " + from + "files/converted.pdf has no stored bytes; its row keeps the old key.\n",
		"Stored files: 2 re-keyed under the new bank id\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %s", want, out)
		}
	}
	files := d.strings(`SELECT storage_key || '=' || convert_from(data, 'UTF8') FROM %s.file_storage ORDER BY storage_key COLLATE "C"`)
	if want := []string{"legacy/key=before the tenant layout", to + "att/a=small", to + "att/b=HINDSIGHT_STORAGE_CHUNK_MANIFEST_V1\n{}",
		to + "att/b#chunk=000000=one", to + "att/b#chunk=000001=two"}; !slices.Equal(files, want) {
		t.Errorf("files %q\nwant %q", files, want)
	}
	keys := d.strings(`SELECT storage_key FROM %s.attachments WHERE bank_id = 'new' ORDER BY short_id`)
	if want := []string{to + "att/a", to + "att/b", "legacy/key", from + "att/gone"}; !slices.Equal(keys, want) {
		t.Errorf("attachments %q", keys)
	}
}

// bucket is the client of an S3 server with the settings hindsight-admin reads.
func bucket(t *testing.T, srv *s3test.Server) *filestore.Bucket {
	t.Helper()
	cfg, err := config.Load(append(srv.Environ(), "HINDSIGHT_API_LLM_PROVIDER=mock"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := filestore.OpenBucket(&cfg.Static, nil)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDBRenameBankFilesInS3(t *testing.T) {
	d := newSchema(t, testURL(t))
	d.seedBank("old/bank")
	from, to := banks.StoragePrefix(d.schema, "old/bank"), banks.StoragePrefix(d.schema, "new")
	srv := s3test.New(t)
	for _, k := range []string{from + "att/a", from + "kb/doc.pdf", from + "exports/x.zip", from + "files/f.pdf", banks.StoragePrefix(d.schema, "old/bank2") + "a"} {
		srv.Put(k, "bytes of "+k)
	}
	d.attachment("old/bank", "doc", "aaaaaaaaaaaa", from+"att/a", 0)
	d.attachment("old/bank", "doc", "bbbbbbbbbbbb", from+"att/a", 0)
	d.attachment("old/bank", "doc", "dddddddddddd", from+"att/gone", 0)
	d.exec(`UPDATE %s.documents SET file_storage_key = $1`, from+"files/f.pdf")
	d.exec(`INSERT INTO %s.kb_documents (bank_id, document_id, content_hash, storage_key, content_type, media_type) VALUES ('old/bank', 'k', 'h', $1, 'application/pdf', 'application/pdf')`, from+"kb/doc.pdf")
	b := bucket(t, srv)
	inS3 := func(o *RenameOptions) { o.Bucket = b }

	stored := srv.Keys()
	if _, _, err := d.rename("old/bank", "new", inS3, dryRun); err != nil || !slices.Equal(srv.Keys(), stored) {
		t.Fatalf("dry run: %v, %q", err, srv.Keys())
	}
	srv.Before = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPut || !strings.HasSuffix(r.URL.Path, "/kb/doc.pdf") {
			return false
		}
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	if _, _, err := d.rename("old/bank", "new", inS3); err == nil || d.count(`%s.banks WHERE bank_id = 'old/bank'`) != 1 {
		t.Fatalf("a copy that fails: %v", err)
	}
	if left := srv.Keys(); !slices.Contains(left, from+"att/a") || !slices.Contains(left, from+"kb/doc.pdf") {
		t.Fatalf("a failed rename took files away: %q", left)
	}
	srv.Before = nil

	_, out, err := d.rename("old/bank", "new", inS3)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Warning: " + from + "att/gone has no stored bytes; its row keeps the old key.\n", "Stored files: 4 re-keyed under the new bank id\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %s", want, out)
		}
	}
	want := []string{banks.StoragePrefix(d.schema, "old/bank2") + "a", to + "att/a", to + "files/f.pdf", to + "kb/doc.pdf"}
	slices.Sort(want)
	if got := srv.Keys(); !slices.Equal(got, want) {
		t.Errorf("objects %q\nwant %q", got, want)
	}
	if got := string(srv.Objects[to+"kb/doc.pdf"]); got != "bytes of "+from+"kb/doc.pdf" {
		t.Errorf("content %q", got)
	}
	keys := d.strings(`SELECT storage_key FROM %s.attachments UNION ALL SELECT file_storage_key FROM %s.documents UNION ALL SELECT storage_key FROM %s.kb_documents ORDER BY 1`)
	if want := []string{to + "att/a", to + "att/a", to + "files/f.pdf", to + "kb/doc.pdf", from + "att/gone"}; !slices.Equal(keys, sorted(want)) {
		t.Errorf("rows %q", keys)
	}
}

func sorted(s []string) []string { slices.Sort(s); return s }

func (d *db) repair(o RepairOptions) (*RepairSweep, string) {
	d.t.Helper()
	var out bytes.Buffer
	if o.Schemas == nil {
		o.Schemas = []string{d.schema}
	}
	if o.Now.IsZero() {
		o.Now = clock.Real{}.Now()
	}
	o.Out, o.ErrOut = &out, &out
	sweep, err := RepairBanks(context.Background(), d.conn, o)
	if err != nil {
		d.t.Fatal(err)
	}
	return sweep, out.String()
}

func (d *db) facts(bank, factType string, n int) {
	d.t.Helper()
	d.exec(`INSERT INTO %s.memory_units (bank_id, text, fact_type, event_date, embedding)
		SELECT $1, 'fact ' || i, $2, now(), array_fill(0.1::real, ARRAY[384])::vector FROM generate_series(1, $3) i`, bank, factType, n)
}

func (d *db) plan(bank string, minRows int, trigger schema.CoverageTrigger) *schema.BankIndexPlan {
	d.t.Helper()
	p, err := schema.PlanBankVectorIndexes(context.Background(), tx.New(d.conn, 0), fq.Names{Configured: d.schema}, bank, minRows, trigger)
	if err != nil {
		d.t.Fatal(err)
	}
	return p
}

func TestDBRepairBankIndexes(t *testing.T) {
	url := testURL(t)
	t.Run("eager: builds what is missing, then nothing", func(t *testing.T) {
		d := newSchema(t, url)
		d.exec(`INSERT INTO %s.banks (bank_id) VALUES ('a'), ('b')`)
		sweep, out := d.repair(RepairOptions{DryRun: true})
		if sweep.Indexes.ToCreate != 6 || len(d.indexes()) != 0 || !strings.Contains(out, "2 bank(s) scanned, 0 present, 0 created, 0 dropped, 6 to-create (dry-run)") {
			t.Fatalf("dry run %+v %s", sweep, out)
		}
		if sweep, _ := d.repair(RepairOptions{Bank: "a"}); sweep.Indexes.Created != 3 || sweep.Banks != 1 {
			t.Fatalf("%+v", sweep)
		}
		one := d.indexes()
		if sweep, _ := d.repair(RepairOptions{}); sweep.Indexes.Created != 3 || sweep.Indexes.AlreadyPresent != 3 {
			t.Fatalf("%+v", sweep)
		}
		if all := d.indexes(); len(all) != 6 || !slices.ContainsFunc(all, func(s string) bool { return s == one[0] }) {
			t.Error("the first bank's indexes changed")
		}
		if sweep, _ := d.repair(RepairOptions{}); sweep.Indexes.Created != 0 || sweep.Indexes.AlreadyPresent != 6 {
			t.Fatalf("rerun %+v", sweep)
		}
	})

	t.Run("threshold", func(t *testing.T) {
		d := newSchema(t, url)
		d.exec(`INSERT INTO %s.banks (bank_id) VALUES ('a')`)
		d.facts("a", "world", 10)
		d.facts("a", "experience", 9)
		if sweep, _ := d.repair(RepairOptions{MinRows: 10}); sweep.Indexes.Created != 1 {
			t.Fatalf("%+v", sweep)
		}
		if p := d.plan("a", 10, schema.CoverageFull); len(p.ToBuild)+len(p.ToDrop) != 0 || p.AlreadyPresent != 1 {
			t.Errorf("%+v", p)
		}
		d.exec(`DELETE FROM %s.memory_units WHERE fact_type = 'world' AND text NOT IN ('fact 1', 'fact 2')`)
		if p := d.plan("a", 10, schema.CoverageGrew); len(p.ToDrop) != 0 {
			t.Errorf("growth counted an indexed partition: %+v", p)
		}
		if p := d.plan("a", 10, schema.CoverageShrank); len(p.ToDrop) != 1 || len(p.ToBuild) != 0 {
			t.Errorf("%+v", p)
		}
		sweep, _ := d.repair(RepairOptions{MinRows: 10, DryRun: true})
		if sweep.Indexes.WouldDrop != 1 || len(d.indexes()) != 1 {
			t.Fatalf("dry run %+v", sweep)
		}
		if sweep, _ := d.repair(RepairOptions{MinRows: 10}); sweep.Indexes.Dropped != 1 || len(d.indexes()) != 0 {
			t.Fatalf("%+v", sweep)
		}
	})

	t.Run("an index of the wrong shape is rebuilt", func(t *testing.T) {
		d := newSchema(t, url)
		d.exec(`INSERT INTO %s.banks (bank_id) VALUES ('a')`)
		id := d.strings(`SELECT internal_id::text FROM %s.banks`)[0]
		d.exec(`CREATE INDEX ` + schema.BankIndexName("worl", id) + ` ON %s.memory_units (bank_id) WHERE fact_type = 'world'`)
		if sweep, _ := d.repair(RepairOptions{}); sweep.Indexes.Created != 3 {
			t.Fatalf("%+v", sweep)
		}
		for _, def := range d.indexes() {
			if !strings.Contains(def, "USING hnsw (embedding vector_cosine_ops)") {
				t.Error(def)
			}
		}
	})

	t.Run("a missing bank", func(t *testing.T) {
		d := newSchema(t, url)
		if p := d.plan("none", 0, schema.CoverageFull); len(p.ToBuild)+len(p.ToDrop)+p.AlreadyPresent != 0 {
			t.Errorf("%+v", p)
		}
		if sweep, _ := d.repair(RepairOptions{Bank: "none"}); sweep.Banks != 1 || sweep.Indexes.Created != 0 {
			t.Errorf("%+v", sweep)
		}
	})

	t.Run("indexes of a deleted bank go with --all only", func(t *testing.T) {
		d := newSchema(t, url)
		d.exec(`INSERT INTO %s.banks (bank_id) VALUES ('a'), ('b')`)
		d.repair(RepairOptions{})
		d.exec(`DELETE FROM %s.banks WHERE bank_id = 'b'`)
		d.repair(RepairOptions{Bank: "a"})
		if _, out := d.repair(RepairOptions{DryRun: true}); !strings.Contains(out, "3 orphaned index(es) to drop (dry-run) (no matching bank)") || len(d.indexes()) != 6 {
			t.Fatal(out)
		}
		if _, out := d.repair(RepairOptions{}); !strings.Contains(out, "3 orphaned index(es) dropped (no matching bank)") {
			t.Fatal(out)
		}
		for _, def := range d.indexes() {
			if !strings.Contains(def, "'a'::text") {
				t.Error(def)
			}
		}
	})

	t.Run("a schema that fails does not stop the others", func(t *testing.T) {
		d := newSchema(t, url)
		d.exec(`INSERT INTO %s.banks (bank_id) VALUES ('a')`)
		sweep, out := d.repair(RepairOptions{Schemas: []string{"nosuch", d.schema}})
		if !slices.Equal(sweep.Skipped, []string{"nosuch"}) || sweep.Indexes.Created != 3 || !strings.Contains(out, "schema 'nosuch': skipped (") {
			t.Errorf("%+v %s", sweep, out)
		}
	})
}

func TestDBRepairBankOrphanObservations(t *testing.T) {
	url := testURL(t)
	d := newSchema(t, url)
	d.exec(`INSERT INTO %s.banks (bank_id) VALUES ('a')`)
	insert := func(text, factType string, sources ...uuid.UUID) uuid.UUID {
		return scalar[uuid.UUID](t, d.conn, d.sql(`INSERT INTO %s.memory_units (bank_id, text, fact_type, event_date, source_memory_ids, consolidated_at)
			VALUES ('a', $1, $2, now(), $3, now()) RETURNING id`), text, factType, sources)
	}
	kept, survivor, leaked := insert("Bob plays chess.", "world"), insert("Alice loves hiking.", "world"), insert("Alice hikes.", "world")
	insert("healthy", "observation", kept)
	insert("some gone", "observation", survivor, leaked)
	insert("all gone", "observation", ids.NewUUID())
	d.exec(`DELETE FROM %s.memory_units WHERE id = $1`, leaked)
	if sweep, _ := d.repair(RepairOptions{DryRun: true}); sweep.OrphanObservations != 2 || d.count(`%s.memory_units WHERE fact_type = 'observation'`) != 3 {
		t.Fatalf("dry run %+v", sweep)
	}
	if sweep, _ := d.repair(RepairOptions{}); sweep.OrphanObservations != 2 {
		t.Fatalf("%+v", sweep)
	}
	if got := d.strings(`SELECT text FROM %s.memory_units WHERE fact_type = 'observation'`); !slices.Equal(got, []string{"healthy"}) {
		t.Error(got)
	}
	if got := d.strings(`SELECT text FROM %s.memory_units WHERE consolidated_at IS NULL`); !slices.Equal(got, []string{"Alice loves hiking."}) {
		t.Errorf("requeued %v", got)
	}
	if sweep, _ := d.repair(RepairOptions{}); sweep.OrphanObservations != 0 {
		t.Errorf("rerun %+v", sweep)
	}
}

func TestDBRepairBankAttachments(t *testing.T) {
	url := testURL(t)
	d := newSchema(t, url)
	d.exec(`INSERT INTO %s.banks (bank_id) VALUES ('a')`)
	d.exec(`INSERT INTO %s.documents (id, bank_id, original_text) VALUES ('kept', 'a', 'see ⟦hs-att:aaaaaaaaaaaa⟧'), ('unknown', 'a', NULL)`)
	const month = 30 * 24 * time.Hour
	for _, a := range []struct {
		doc, id string
		age     time.Duration
	}{
		{"kept", "aaaaaaaaaaaa", month}, {"kept", "bbbbbbbbbbbb", month}, {"failed", "cccccccccccc", month},
		{"failed", "dddddddddddd", time.Hour}, {"unknown", "eeeeeeeeeeee", month},
	} {
		d.store("k/"+a.id, a.id)
		d.attachment("a", a.doc, a.id, "k/"+a.id, a.age)
	}
	d.store("k/cccccccccccc#chunk=000000", "part")
	if sweep, _ := d.repair(RepairOptions{}); sweep.Attachments != 0 || d.count(`%s.attachments`) != 5 {
		t.Fatalf("without the flag %+v", sweep)
	}
	if sweep, _ := d.repair(RepairOptions{Attachments: true, DryRun: true}); sweep.Attachments != 2 || d.count(`%s.attachments`) != 5 {
		t.Fatalf("dry run %+v", sweep)
	}
	d.exec(`INSERT INTO %s.async_operations (operation_id, bank_id, operation_type, status, created_at) VALUES (gen_random_uuid(), 'a', 'retain', 'pending', now() - interval '40 days')`)
	if sweep, _ := d.repair(RepairOptions{Attachments: true}); sweep.Attachments != 0 {
		t.Fatalf("a retain in flight since before them %+v", sweep)
	}
	d.exec(`DELETE FROM %s.async_operations`)
	if sweep, out := d.repair(RepairOptions{Attachments: true}); sweep.Attachments != 2 || !strings.Contains(out, ", 2 unreferenced attachment(s) removed\n") {
		t.Fatalf("%+v %s", sweep, out)
	}
	want := []string{"k/aaaaaaaaaaaa", "k/dddddddddddd", "k/eeeeeeeeeeee"}
	if got := d.strings(`SELECT storage_key FROM %s.file_storage ORDER BY 1`); !slices.Equal(got, want) {
		t.Errorf("files %v", got)
	}
	if got := d.strings(`SELECT storage_key FROM %s.attachments ORDER BY 1`); !slices.Equal(got, want) {
		t.Errorf("attachments %v", got)
	}
	d.exec(`DELETE FROM %s.file_storage WHERE storage_key = 'k/aaaaaaaaaaaa'`)
	if sweep, out := d.repair(RepairOptions{Attachments: true}); len(sweep.Skipped) != 1 || !strings.Contains(out, "1 stored file(s) are not in this database") {
		t.Errorf("files elsewhere: %+v %s", sweep, out)
	}
}

func TestDBRepairBankAttachmentsInS3(t *testing.T) {
	d := newSchema(t, testURL(t))
	d.exec(`INSERT INTO %s.banks (bank_id) VALUES ('a')`)
	srv := s3test.New(t)
	for _, k := range []string{"k/lost", "k/shared", "k/new"} {
		srv.Put(k, "x")
	}
	const month = 30 * 24 * time.Hour
	d.attachment("a", "failed", "aaaaaaaaaaaa", "k/lost", month)
	d.attachment("a", "failed", "bbbbbbbbbbbb", "k/shared", month)
	d.attachment("a", "failed", "cccccccccccc", "k/shared", time.Hour)
	d.attachment("a", "failed", "dddddddddddd", "k/new", time.Hour)
	b := bucket(t, srv)
	if sweep, _ := d.repair(RepairOptions{Attachments: true, Bucket: b, DryRun: true}); sweep.Attachments != 2 || len(srv.Keys()) != 3 {
		t.Fatalf("dry run %+v, %q", sweep, srv.Keys())
	}
	if sweep, out := d.repair(RepairOptions{Attachments: true, Bucket: b}); sweep.Attachments != 2 || len(sweep.Skipped) != 0 {
		t.Fatalf("%+v %s", sweep, out)
	}
	if got := srv.Keys(); !slices.Equal(got, []string{"k/new", "k/shared"}) {
		t.Errorf("objects %q", got)
	}
}

// hashModel derives its 8 numbers from the text, so that a stored vector proves what was embedded.
type hashModel struct {
	name   string
	fail   int // the call that fails, from 1; 0 is none
	onCall func()

	mu                   sync.Mutex
	calls, inFlight, max int
}

func (m *hashModel) Dimension() int  { return 8 }
func (m *hashModel) ModelID() string { return "test:" + m.name + ":8" }

func (m *hashModel) vector(text string) []float64 {
	sum := sha256.Sum256([]byte(m.name + text))
	v := make([]float64, 8)
	for i := range v {
		v[i] = float64(sum[i]) / 256
	}
	return v
}

func (m *hashModel) Embed(_ context.Context, texts []string, _ embeddings.InputType) ([][]float64, error) {
	m.mu.Lock()
	m.calls++
	call := m.calls
	m.inFlight++
	m.max = max(m.max, m.inFlight)
	m.mu.Unlock()
	if call == 1 && m.onCall != nil {
		m.onCall()
	}
	time.Sleep(50 * time.Millisecond)
	m.mu.Lock()
	m.inFlight--
	m.mu.Unlock()
	if call == m.fail {
		return nil, errors.New("run stopped")
	}
	out := make([][]float64, len(texts))
	for i, t := range texts {
		out[i] = m.vector(t)
	}
	return out, nil
}

func (d *db) seedVectors() {
	d.exec(`INSERT INTO %s.banks (bank_id) VALUES ('b1'), ('b2')`)
	const old = `array_fill(0.1::real, ARRAY[384])::vector`
	d.exec(`INSERT INTO %s.memory_units (bank_id, text, fact_type, event_date, occurred_start, embedding)
		VALUES ('b1', 'Bob met Alice', 'world', now(), '2024-06-03T00:00:00Z', ` + old + `),
		('b1', 'Bob and Alice are friends', 'observation', now(), '2024-06-03T00:00:00Z', ` + old + `),
		('b1', 'The sky is blue', 'world', now(), NULL, ` + old + `), ('b1', 'no vector', 'world', now(), NULL, NULL)`)
	d.exec(`WITH e AS (INSERT INTO %s.entities (bank_id, canonical_name) VALUES ('b1', 'Bob'), ('b1', 'Alice') RETURNING id)
		INSERT INTO %s.unit_entities (unit_id, entity_id) SELECT m.id, e.id FROM e, %s.memory_units m WHERE m.text = 'Bob met Alice'`)
	// One statement, so that the two models of one id share an xmin.
	d.exec(`INSERT INTO %s.mental_models (id, bank_id, subtype, name, source_query, content, embedding)
		VALUES ('mm1', 'b1', 'pinned', 'Friends', 'who?', 'Bob and Alice', ` + old + `), ('mm1', 'b2', 'pinned', 'Weather', 'sky?', 'It rains', ` + old + `)`)
}

func (d *db) checkVectors(m *hashModel, sky string) {
	d.t.Helper()
	embedded := map[string]string{
		"Bob met Alice":             "Bob met Alice (happened in June 2024) [Alice, Bob]",
		"Bob and Alice are friends": "Bob and Alice are friends",
		sky:                         sky,
		"Friends":                   "Friends Bob and Alice",
		"Weather":                   "Weather It rains",
	}
	for text, want := range embedded {
		got := d.strings(`SELECT embedding::text FROM %s.memory_units WHERE text = $1 UNION ALL SELECT embedding::text FROM %s.mental_models WHERE name = $1`, text)
		if len(got) != 1 || got[0] != vectorText(m.vector(want)) {
			d.t.Errorf("%s: %v, want the vector of %q", text, got, want)
		}
	}
	if d.count(`%s.memory_units WHERE embedding IS NULL`) != 1 {
		d.t.Error("a row without a vector got one")
	}
}

func (d *db) reembed(m *hashModel, batch, concurrency int) (*ReembedResult, error) {
	return ReembedSchema(context.Background(), d.conn, d.schema, m, ReembedOptions{BatchSize: batch, Concurrency: concurrency})
}

func TestDBReembed(t *testing.T) {
	url := testURL(t)
	d := newSchema(t, url)
	ctx := context.Background()
	d.seedVectors()
	d.repair(RepairOptions{})
	side, err := d.connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = side.Close(ctx) }()
	m := &hashModel{name: "hash", onCall: func() {
		// A server at work during the fill: a changed fact, a new bank, a restart.
		exec(t, side, d.sql(`UPDATE %s.memory_units SET text = 'The sky is grey' WHERE text = 'The sky is blue'`))
		exec(t, side, d.sql(`INSERT INTO %s.banks (bank_id) VALUES ('b3')`))
		d.start()
	}}
	r, err := d.reembed(m, 1, 3)
	if err != nil || r.Status != "swapped" || m.max != 3 {
		t.Fatalf("%+v %v, %d at once", r, err, m.max)
	}
	d.checkVectors(m, "The sky is grey")
	if defs := d.indexes(); len(defs) != 9 || !strings.Contains(defs[0], "(embedding vector_cosine_ops)") {
		t.Errorf("indexes %v", defs)
	}
	d.start()

	const write = `UPDATE %s.memory_units SET embedding = array_fill(0.5::real, ARRAY[8])::vector WHERE text = 'Bob met Alice'`
	if _, err := side.Exec(ctx, d.sql(write)); sqlState(err) != "HS503" || !strings.Contains(err.Error(), "writes are shed") {
		t.Errorf("a vector of another model: %v", err)
	}
	exec(t, side, d.sql(`UPDATE %s.memory_units SET tags = '{x}' WHERE text = 'Bob met Alice'`))
	exec(t, side, "SELECT set_config($1, $2, false)", dimension.Setting, m.ModelID())
	exec(t, side, d.sql(write))

	// Stopped between the swap and the index rebuild.
	d.exec(`DROP INDEX %s.` + d.strings(`SELECT indexname FROM pg_indexes WHERE schemaname = '%s' AND indexname LIKE 'idx\_mu\_emb\_%'`)[0])
	if r, err := d.reembed(m, 256, 4); err != nil || r.Status != "already swapped" || len(d.indexes()) != 9 {
		t.Fatalf("%+v %v, %d indexes", r, err, len(d.indexes()))
	}
	if r, err := FinishReembed(ctx, d.conn, d.schema); err != nil || r.Status != "finished" {
		t.Fatalf("%+v %v", r, err)
	}
	exec(t, side, "RESET ALL")
	exec(t, side, d.sql(write))
	d.start()
}

func TestDBReembedResume(t *testing.T) {
	url := testURL(t)
	for _, c := range []struct{ fail, units, models int }{{2, 1, 0}, {5, 3, 1}} {
		t.Run(fmt.Sprintf("another model after %d", c.fail-1), func(t *testing.T) {
			d := newSchema(t, url)
			d.seedVectors()
			if _, err := d.reembed(&hashModel{name: "first", fail: c.fail}, 1, 1); err == nil || err.Error() != "run stopped" {
				t.Fatal(err)
			}
			if u, m := d.count(`%s.memory_units WHERE embedding_next IS NOT NULL`), d.count(`%s.mental_models WHERE embedding_next IS NOT NULL`); u != c.units || m != c.models {
				t.Fatalf("filled %d, %d", u, m)
			}
			if _, err := FinishReembed(context.Background(), d.conn, d.schema); err == nil || !strings.Contains(err.Error(), "has not swapped yet") {
				t.Fatal(err)
			}
			second := &hashModel{name: "second"}
			if r, err := d.reembed(second, 1, 1); err != nil || r.Status != "swapped" || r.Rows != 5 {
				t.Fatalf("%+v %v", r, err)
			}
			d.checkVectors(second, "The sky is blue")
		})
	}

	t.Run("the same model continues", func(t *testing.T) {
		d := newSchema(t, url)
		d.seedVectors()
		if _, err := d.reembed(&hashModel{name: "m", fail: 3}, 1, 1); err == nil {
			t.Fatal("not stopped")
		}
		m := &hashModel{name: "m"}
		if r, err := d.reembed(m, 1, 2); err != nil || r.Rows != 3 {
			t.Fatalf("%+v %v", r, err)
		}
		d.checkVectors(m, "The sky is blue")
	})

	t.Run("the column dropped by Hindsight's run and not added again", func(t *testing.T) {
		d := newSchema(t, url)
		d.seedVectors()
		if _, err := d.reembed(&hashModel{name: "m", fail: 1}, 1, 1); err == nil {
			t.Fatal("not stopped")
		}
		d.exec(`ALTER TABLE %s.memory_units DROP COLUMN embedding_next`)
		if _, err := FinishReembed(context.Background(), d.conn, d.schema); err == nil {
			t.Error("finished before the swap")
		}
		m := &hashModel{name: "m"}
		if r, err := d.reembed(m, 256, 4); err != nil || r.Status != "swapped" {
			t.Fatalf("%+v %v", r, err)
		}
		d.checkVectors(m, "The sky is blue")
	})
}

func TestDBReembedAfterSwap(t *testing.T) {
	url := testURL(t)
	d := newSchema(t, url)
	d.seedVectors()
	first, other := &hashModel{name: "first"}, &hashModel{name: "other"}
	if _, err := d.reembed(first, 256, 4); err != nil {
		t.Fatal(err)
	}
	_, err := d.reembed(other, 256, 4)
	if err == nil || !strings.Contains(err.Error(), "already swapped to test:first:8, but this run's model is test:other:8.") {
		t.Fatal(err)
	}
	d.checkVectors(first, "The sky is blue")
	if _, err := FinishReembed(context.Background(), d.conn, d.schema); err != nil {
		t.Fatal(err)
	}
	if r, err := d.reembed(other, 256, 4); err != nil || r.Status != "swapped" {
		t.Fatalf("%+v %v", r, err)
	}
	d.checkVectors(other, "The sky is blue")
}
