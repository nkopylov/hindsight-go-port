//go:build integration

package worker_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation"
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
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/worker"
)

const retryDedupSchema = "worker_retry_dedup_it"

type retryDedupEnv struct {
	t       *testing.T
	e       *engine.Engine
	x       *worker.Executor
	failure error
}

func newRetryDedupEnv(t *testing.T) *retryDedupEnv {
	t.Helper()
	ctx := context.Background()
	fake, err := fakellm.New(fakellm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(fake.Handler())
	t.Cleanup(srv.Close)
	environ := []string{
		"HINDSIGHT_API_DATABASE_SCHEMA=" + retryDedupSchema,
		"HINDSIGHT_API_LLM_PROVIDER=mock",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=" + srv.URL,
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=test",
		"HINDSIGHT_API_RERANKER_PROVIDER=rrf",
		"HINDSIGHT_API_ENABLE_OBSERVATIONS=true",
	}
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{retryDedupSchema}, Configured: retryDedupSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(environ)
	if err != nil {
		t.Fatal(err)
	}
	opts := pool.OptionsFromConfig(&cfg.Static, url, "test-model")
	opts.MinSize, opts.MaxSize = 1, 6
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
	bs := banks.New(e)
	runner, err := consolidationruntime.New(e, emb, llmtrace.NewRecorder(&cfg.Static, func() *pool.Pool { return e.Pool }, e.Names, e.Clock), bs)
	if err != nil {
		t.Fatal(err)
	}
	env := &retryDedupEnv{t: t, e: e, x: &worker.Executor{Engine: e, Banks: bs, Consolidation: runner}}
	runner.NewPass = func(context.Context, string, *engine.RequestContext, *consolidation.Config) (*consolidation.Pass, error) {
		return nil, env.failure
	}
	return env
}

func (r *retryDedupEnv) exec(sql string, args ...any) {
	r.t.Helper()
	c, err := r.e.Pool.Acquire(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(context.Background(), sql, args...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *retryDedupEnv) bank(prefix string) string {
	id := prefix + "-" + ids.NewUUID().String()[:8]
	r.exec(`INSERT INTO `+retryDedupSchema+`.banks (bank_id, name) VALUES ($1, $2) ON CONFLICT DO NOTHING`, id, id)
	return id
}

func consolidationPayload(bankID, opID string) *pyjson.OrderedMap {
	p := pyjson.NewOrderedMap()
	p.Set("type", "consolidation")
	p.Set("operation_id", opID)
	p.Set("bank_id", bankID)
	return p
}

// op is _insert_consolidation_op.
func (r *retryDedupEnv) op(bankID, status string) string {
	id := ids.NewUUID().String()
	text, err := pyjson.Dumps(consolidationPayload(bankID, id), pyjson.Options{})
	if err != nil {
		r.t.Fatal(err)
	}
	r.exec(`INSERT INTO `+retryDedupSchema+`.async_operations (operation_id, bank_id, operation_type, status, task_payload)
        VALUES ($1, $2, 'consolidation', $3, $4::jsonb)`, id, bankID, status, text)
	return id
}

// execute is execute_task with _handle_consolidation raising failure.
func (r *retryDedupEnv) execute(bankID, opID string, retryCount int, failure error) error {
	r.failure = failure
	p := consolidationPayload(bankID, opID)
	p.Set("_retry_count", int64(retryCount))
	return r.x.Execute(context.Background(), &worker.Task{OperationID: opID, OperationType: "consolidation", BankID: bankID,
		Schema: retryDedupSchema, RetryCount: retryCount, Payload: p})
}

type opRow struct {
	Status, Error, SupersededBy string
}

func (r *retryDedupEnv) row(opID string) opRow {
	r.t.Helper()
	c, err := r.e.Pool.Acquire(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	defer c.Release()
	var o opRow
	if err := c.QueryRow(context.Background(), `SELECT status, COALESCE(error_message, ''), COALESCE(result_metadata->>'superseded_by', '')
        FROM `+retryDedupSchema+`.async_operations WHERE operation_id = $1`, opID).Scan(&o.Status, &o.Error, &o.SupersededBy); err != nil {
		r.t.Fatal(err)
	}
	return o
}

func wantRetryAt(t *testing.T, err error) *tasks.RetryTaskAt {
	t.Helper()
	var ra *tasks.RetryTaskAt
	if !errors.As(err, &ra) {
		t.Fatalf("want RetryTaskAt, got %v", err)
	}
	return ra
}

// TestConsolidationRetryDedupByBankUpstream ports test_consolidation_retry_dedup_by_bank.py.
func TestConsolidationRetryDedupByBankUpstream(t *testing.T) {
	r := newRetryDedupEnv(t)
	t.Run("RetrySkippedWhenOtherPendingConsolidationExists", func(t *testing.T) {
		b := r.bank("test-dedup")
		running := r.op(b, "processing")
		peer := r.op(b, "pending")
		if err := r.execute(b, running, 0, errors.New("upstream LLM 503")); err != nil {
			t.Fatalf("want a normal return, got %v", err)
		}
		got := r.row(running)
		if got.Status != "cancelled" || !strings.Contains(got.Error, "upstream LLM 503") || got.SupersededBy != peer {
			t.Fatalf("running op %+v, want cancelled superseded by %s", got, peer)
		}
		if p := r.row(peer); p.Status != "pending" {
			t.Fatalf("peer op touched: %+v", p)
		}
	})
	t.Run("RetryHappensWhenNoOtherPendingConsolidation", func(t *testing.T) {
		b := r.bank("test-dedup")
		running := r.op(b, "processing")
		_ = wantRetryAt(t, r.execute(b, running, 0, errors.New("transient blip")))
	})
	t.Run("PeerOnlyDedupsWhenSameBank", func(t *testing.T) {
		a, b := r.bank("test-dedup-a"), r.bank("test-dedup-b")
		running := r.op(a, "processing")
		r.op(b, "pending")
		_ = wantRetryAt(t, r.execute(a, running, 0, errors.New("blip")))
	})
	for _, rc := range []int{0, 1, 2, 9} {
		t.Run("BackoffMatchesScheduleByRetryCount/"+strconv.Itoa(rc), func(t *testing.T) {
			b := r.bank("test-backoff")
			op := r.op(b, "processing")
			want := float64(tasks.ConsolidationRetryBackoff(rc))
			before := clock.Real{}.Now()
			delta := wantRetryAt(t, r.execute(b, op, rc, errors.New("transient"))).At.Sub(before).Seconds()
			if delta < want || delta > want+10 {
				t.Fatalf("retry_count=%d: expected backoff ~%vs, got %.2fs", rc, want, delta)
			}
		})
	}
	t.Run("RetryIsIndefinite", func(t *testing.T) {
		b := r.bank("test-indefinite")
		op := r.op(b, "processing")
		before := clock.Real{}.Now()
		delta := wantRetryAt(t, r.execute(b, op, 100, errors.New("still failing"))).At.Sub(before).Seconds()
		if delta < 1800 || delta > 1810 {
			t.Fatalf("at retry_count=100 expected the capped backoff, got %.2fs", delta)
		}
	})
}
