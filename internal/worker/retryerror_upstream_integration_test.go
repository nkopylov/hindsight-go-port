//go:build integration

package worker

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm/mock"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/runtime"
)

const retryErrSchema = "worker_retryerr_it"

// TestCompletedAfterRetryClearsErrorMessage: a retried attempt leaves its error on the pending
// row; the attempt that then succeeds completes the row without it and keeps it as
// result_metadata.last_retry_error.
func TestCompletedAfterRetryClearsErrorMessage(t *testing.T) {
	ctx := context.Background()
	fake, err := fakellm.New(fakellm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(fake.Handler())
	t.Cleanup(srv.Close)
	environ := []string{"HINDSIGHT_API_DATABASE_SCHEMA=" + retryErrSchema, "HINDSIGHT_API_LLM_PROVIDER=mock",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=" + srv.URL,
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=test", "HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false"}
	cfg, err := config.Load(environ)
	if err != nil {
		t.Fatal(err)
	}
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{retryErrSchema}, Configured: retryErrSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	opts := pool.OptionsFromConfig(&cfg.Static, url, "test-model")
	opts.MinSize, opts.MaxSize = 1, 10
	db, err := pool.Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, db, nil, clock.Real{})
	t.Cleanup(e.Close)
	emb, err := embeddings.Open(ctx, &cfg.Static, environ)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := runtime.New(e, clock.Real{}, emb, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := rt.Entry()
	if err != nil {
		t.Fatal(err)
	}
	x := &Executor{Engine: e, Banks: banks.New(e), Retain: svc}
	p, err := New(e, "test-worker-1", x.Execute)
	if err != nil {
		t.Fatal(err)
	}
	m := rt.LLM.Impl.(*mock.LLM)

	table := fq.TableExplicit("async_operations", retryErrSchema)
	c, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := c.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	bankID := "test-retry-clear-" + ids.NewUUID().String()[:8]
	opID := ids.NewUUID().String()
	exec(`INSERT INTO `+fq.TableExplicit("banks", retryErrSchema)+` (bank_id, name) VALUES ($1, $1) ON CONFLICT DO NOTHING`, bankID)
	payload := pyjson.NewOrderedMap()
	payload.Set("type", "batch_retain")
	payload.Set("operation_id", opID)
	payload.Set("bank_id", bankID)
	item := pyjson.NewOrderedMap()
	item.Set("content", "Alice moved to Berlin in March 2024.")
	payload.Set("contents", []any{item})
	raw, err := pyjson.Dumps(payload, pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO `+table+` (operation_id, bank_id, operation_type, status, task_payload, worker_id, claimed_at)
		VALUES ($1, $2, 'retain', 'processing', $3::jsonb, 'test-worker-1', now())`, opID, bankID, raw)

	attempt := func(retryCount int) {
		t.Helper()
		p.run(ctx, &Task{OperationID: opID, OperationType: "retain", BankID: bankID, Schema: retryErrSchema,
			RetryCount: retryCount, Payload: payload})
	}
	read := func() (status string, errMsg *string, lastRetryErr string) {
		t.Helper()
		if err := c.QueryRow(ctx, `SELECT status, error_message, COALESCE(result_metadata->>'last_retry_error', '') FROM `+table+` WHERE operation_id = $1`, opID).
			Scan(&status, &errMsg, &lastRetryErr); err != nil {
			t.Fatal(err)
		}
		return
	}

	m.SetMockException(errors.New("503 Service Unavailable: model overloaded"))
	attempt(0)
	m.SetMockException(nil)
	status, errMsg, _ := read()
	if status != "pending" || errMsg == nil || !strings.Contains(*errMsg, "503") {
		t.Fatalf("after the failed attempt: status %s, error_message %v", status, errMsg)
	}

	exec(`UPDATE `+table+` SET status = 'processing', worker_id = 'test-worker-1', claimed_at = now() WHERE operation_id = $1`, opID)
	attempt(1)
	status, errMsg, last := read()
	if status != "completed" || errMsg != nil || !strings.Contains(last, "503") {
		t.Fatalf("after the retry: status %s, error_message %v, last_retry_error %q", status, errMsg, last)
	}
}
