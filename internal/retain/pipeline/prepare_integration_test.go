//go:build integration

package pipeline_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/retain/store"
)

const testSchema = "retain_prepare_test"

var start = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func open(t *testing.T, ctx context.Context) (*pipeline.Pipeline, *clock.Fixed, *engine.Engine) {
	t.Helper()
	url := dbtest.URL(t)
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + testSchema})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{testSchema}, Configured: testSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	opts := pool.OptionsFromConfig(&cfg.Static, url, "test-model")
	opts.MinSize, opts.MaxSize = 1, 4
	p, err := pool.Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFixed(start)
	e := engine.New(cfg, p, nil, clk)
	t.Cleanup(e.Close)
	return &pipeline.Pipeline{Store: store.New(e), Clock: clk, IDs: ids.New(ids.NewSequence())}, clk, e
}

func exec(t *testing.T, ctx context.Context, e *engine.Engine, sql string, args ...any) {
	t.Helper()
	c, err := e.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func item(kv ...any) pipeline.Item {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func TestPrepare(t *testing.T) {
	ctx := context.Background()
	p, clk, e := open(t, ctx)
	s := testSchema + "."
	exec(t, ctx, e, "TRUNCATE "+s+"documents, "+s+"async_operations, "+s+"banks CASCADE")
	exec(t, ctx, e, "INSERT INTO "+s+"banks (bank_id) VALUES ('b')")
	exec(t, ctx, e, "INSERT INTO "+s+"documents (id, bank_id, original_text, content_hash, updated_at) VALUES ('doc', 'b', $1, 'h1', $2)",
		`[{"role": "user", "content": "hi"}]`, start)
	op := "3f1c2a52-8b8a-4c55-9b3e-0d1c3e1f2a10"
	exec(t, ctx, e, "INSERT INTO "+s+"async_operations (operation_id, bank_id, operation_type, status, result_metadata, task_payload) VALUES ($1, 'b', 'retain', 'processing', $2, '{}')",
		op, `{"document_ids": ["recovered-doc", "other"]}`)

	t.Run("append merges JSON arrays with the stored body", func(t *testing.T) {
		clk.Set(start)
		prep, err := p.Prepare(ctx, pipeline.Request{Settings: &pipeline.Settings{}, BankID: "b", DocumentID: "doc", IsFirstBatch: true, Items: []pipeline.Item{
			item("content", `[{"role": "assistant", "content": "ü"}]`, "update_mode", "append", "attachment_filenames", item("k", "f.pdf")),
		}})
		if err != nil {
			t.Fatal(err)
		}
		want := `[{"role": "user", "content": "hi"}, {"role": "assistant", "content": "ü"}]`
		if prep.Stale || !prep.IsAppend || len(prep.Contents) != 1 || prep.Contents[0].Content != want || *prep.AppendBaseHash != "h1" || prep.DeltaFullBody != nil {
			t.Fatalf("prep %+v content %q", prep, prep.Contents[0].Content)
		}
		if names, _ := prep.Items[0].Get("attachment_filenames"); names.(*pyjson.OrderedMap).Len() != 1 {
			t.Fatalf("attachment names lost: %v", names)
		}
	})

	t.Run("a document updated after the start is stale", func(t *testing.T) {
		clk.Set(start.Add(-time.Microsecond))
		prep, err := p.Prepare(ctx, pipeline.Request{Settings: &pipeline.Settings{}, BankID: "b", DocumentID: "doc", IsFirstBatch: true, Items: []pipeline.Item{item("content", "x")}})
		if err != nil || !prep.Stale {
			t.Fatalf("prep %+v err %v, want stale", prep, err)
		}
		_, err = p.Prepare(ctx, pipeline.Request{Settings: &pipeline.Settings{}, BankID: "b", DocumentID: "doc", IsFirstBatch: true,
			Items: []pipeline.Item{item("content", "x", "update_mode", "append")}})
		var conflict *pipeline.ConcurrentAppendConflictError
		if !errors.As(err, &conflict) {
			t.Fatalf("append on a newer document: err %v, want ConcurrentAppendConflict", err)
		}
		clk.Set(start)
		if prep, err = p.Prepare(ctx, pipeline.Request{Settings: &pipeline.Settings{}, BankID: "b", DocumentID: "doc", IsFirstBatch: true, Items: []pipeline.Item{item("content", "x")}}); err != nil || prep.Stale {
			t.Fatalf("updated_at == start must not be stale: %+v %v", prep, err)
		}
	})

	t.Run("a retry recovers the generated document id", func(t *testing.T) {
		clk.Set(start)
		prep, err := p.Prepare(ctx, pipeline.Request{Settings: &pipeline.Settings{}, BankID: "b", OperationID: op, IsFirstBatch: true, Items: []pipeline.Item{item("content", "x")}})
		if err != nil || prep.DocumentID != "recovered-doc" {
			t.Fatalf("prep %+v err %v", prep, err)
		}
	})

	t.Run("a new document id is generated and persisted", func(t *testing.T) {
		op2 := "3f1c2a52-8b8a-4c55-9b3e-0d1c3e1f2a11"
		exec(t, ctx, e, "INSERT INTO "+s+"async_operations (operation_id, bank_id, operation_type, status, task_payload) VALUES ($1, 'b', 'retain', 'processing', '{}')", op2)
		prep, err := p.Prepare(ctx, pipeline.Request{Settings: &pipeline.Settings{}, BankID: "b", OperationID: op2, IsFirstBatch: true, Items: []pipeline.Item{item("content", "x")}})
		if err != nil {
			t.Fatal(err)
		}
		id, ok, err := p.Store.RecoveredDocumentID(ctx, op2)
		if err != nil || !ok || id != prep.DocumentID {
			t.Fatalf("persisted %q %v %v, want %q", id, ok, err, prep.DocumentID)
		}
	})

	t.Run("several documents fan out", func(t *testing.T) {
		prep, err := p.Prepare(ctx, pipeline.Request{Settings: &pipeline.Settings{}, BankID: "b", IsFirstBatch: true, Items: []pipeline.Item{
			item("content", "x", "document_id", "d1"), item("content", "y", "document_id", "d2"),
		}})
		if err != nil || len(prep.Groups) != 2 || prep.DocumentID != "" {
			t.Fatalf("prep %+v err %v", prep, err)
		}
	})
}
