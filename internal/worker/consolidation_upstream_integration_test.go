//go:build integration

package worker_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	consolidationruntime "github.com/nkopylov/hindsight-go-port/internal/consolidation/runtime"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/retain/runtime"
	"github.com/nkopylov/hindsight-go-port/internal/worker"
)

const rescheduleSchema = "worker_reschedule_it"

// TestRoundLimitedConsolidationLeavesFollowupPendingOp: a consolidation task that hits the round
// limit completes its operation and leaves exactly one new pending consolidation for the bank.
func TestRoundLimitedConsolidationLeavesFollowupPendingOp(t *testing.T) {
	ctx := context.Background()
	fake, err := fakellm.New(fakellm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(fake.Handler())
	t.Cleanup(srv.Close)
	base := []string{
		"HINDSIGHT_API_DATABASE_SCHEMA=" + rescheduleSchema,
		"HINDSIGHT_API_LLM_PROVIDER=mock",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=" + srv.URL,
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=test",
		"HINDSIGHT_API_RERANKER_PROVIDER=rrf",
	}
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{rescheduleSchema}, Configured: rescheduleSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	open := func(extra ...string) (*engine.Engine, *embeddings.Client, *config.Config) {
		environ := append(append([]string{}, base...), extra...)
		cfg, err := config.Load(environ)
		if err != nil {
			t.Fatal(err)
		}
		opts := pool.OptionsFromConfig(&cfg.Static, url, "test-model")
		opts.MinSize, opts.MaxSize = 1, 10
		p, err := pool.Open(ctx, opts)
		if err != nil {
			t.Fatal(err)
		}
		e := engine.New(cfg, p, nil, clock.Real{})
		t.Cleanup(e.Close)
		emb, err := embeddings.Open(ctx, &cfg.Static, environ)
		if err != nil {
			t.Fatal(err)
		}
		return e, emb, cfg
	}
	exec := func(e *engine.Engine, sql string, args ...any) {
		t.Helper()
		c, err := e.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		if _, err := c.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	scalar := func(e *engine.Engine, sql string, args ...any) int {
		t.Helper()
		c, err := e.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		var n int
		if err := c.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	const roundLimit, backlog = 5, 12
	retainEngine, retainEmb, _ := open("HINDSIGHT_API_ENABLE_OBSERVATIONS=false")
	rt, err := runtime.New(retainEngine, clock.Real{}, retainEmb, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := rt.Entry()
	if err != nil {
		t.Fatal(err)
	}
	bankID := "test-reschedule-" + ids.NewUUID().String()[:8]
	for i := range backlog {
		item := pyjson.NewOrderedMap()
		item.Set("content", fmt.Sprintf("Fact %d: the user did activity number %d on day %d.", i, i, i))
		if _, err := svc.RetainBatchAsync(ctx, entry.Request{BankID: bankID, Items: []pipeline.Item{item},
			RC: &engine.RequestContext{Internal: true}}); err != nil {
			t.Fatal(err)
		}
	}
	units := rescheduleSchema + ".memory_units"
	pendingFacts := `SELECT count(*) FROM ` + units + ` WHERE bank_id = $1 AND fact_type IN ('experience', 'world')
        AND consolidated_at IS NULL AND consolidation_failed_at IS NULL`
	before := scalar(retainEngine, pendingFacts, bankID)
	if before < backlog {
		t.Fatalf("expected at least %d unconsolidated memories, got %d", backlog, before)
	}

	e, emb, cfg := open(fmt.Sprintf("HINDSIGHT_API_CONSOLIDATION_MAX_MEMORIES_PER_ROUND=%d", roundLimit))
	rec := llmtrace.NewRecorder(&cfg.Static, func() *pool.Pool { return e.Pool }, e.Names, e.Clock)
	bs := banks.New(e)
	runner, err := consolidationruntime.New(e, emb, rec, bs)
	if err != nil {
		t.Fatal(err)
	}
	opID := ids.NewUUID().String()
	payload := pyjson.NewOrderedMap()
	payload.Set("type", "consolidation")
	payload.Set("operation_id", opID)
	payload.Set("bank_id", bankID)
	text, err := pyjson.Dumps(payload, pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ops := rescheduleSchema + ".async_operations"
	exec(e, `INSERT INTO `+ops+` (operation_id, bank_id, operation_type, status, task_payload)
        VALUES ($1, $2, 'consolidation', 'processing', $3::jsonb)`, opID, bankID, text)

	x := &worker.Executor{Engine: e, Banks: bs, Consolidation: runner}
	if err := x.Execute(ctx, &worker.Task{OperationID: opID, OperationType: "consolidation", BankID: bankID,
		Schema: rescheduleSchema, Payload: payload}); err != nil {
		t.Fatal(err)
	}

	if n := scalar(e, `SELECT count(*) FROM `+ops+` WHERE operation_id = $1 AND status = 'completed'`, opID); n != 1 {
		t.Fatal("first consolidation op should be marked completed")
	}
	after := scalar(e, pendingFacts, bankID)
	if after <= 0 || after >= before {
		t.Fatalf("expected the backlog to shrink but remain: before=%d, after=%d", before, after)
	}
	pending := `SELECT count(*) FROM ` + ops + ` WHERE bank_id = $1 AND operation_type = 'consolidation' AND status = 'pending'`
	if n := scalar(e, pending, bankID); n != 1 {
		t.Fatalf("want exactly one pending consolidation op after a round-limited run, found %d", n)
	}
	if n := scalar(e, pending+` AND operation_id = $2`, bankID, opID); n != 0 {
		t.Fatal("the pending op must be a new row")
	}
}
