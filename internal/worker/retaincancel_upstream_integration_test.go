//go:build integration

package worker_test

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/retain/runtime"
)

const retainCancelSchema = "worker_retaincancel_it"

type retainCancelEnv struct {
	t  *testing.T
	e  *engine.Engine
	rt *runtime.Runtime
}

// openRetainCancelEnv is a retain runtime on MockLLM with one item per sub-batch and the given
// sub-batch concurrency.
func openRetainCancelEnv(t *testing.T, concurrency int) *retainCancelEnv {
	t.Helper()
	ctx := context.Background()
	fake, err := fakellm.New(fakellm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(fake.Handler())
	t.Cleanup(srv.Close)
	environ := []string{
		"HINDSIGHT_API_DATABASE_SCHEMA=" + retainCancelSchema,
		"HINDSIGHT_API_LLM_PROVIDER=mock",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=" + srv.URL,
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=test",
		"HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false",
		"HINDSIGHT_API_RETAIN_BATCH_TOKENS=1",
		"HINDSIGHT_API_RETAIN_SUBBATCH_CONCURRENCY=" + strconv.Itoa(concurrency),
	}
	cfg, err := config.Load(environ)
	if err != nil {
		t.Fatal(err)
	}
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{retainCancelSchema}, Configured: retainCancelSchema, Dim: 1536, RunMigrations: true}); err != nil {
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
	rt, err := runtime.New(e, clock.Real{}, emb, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &retainCancelEnv{t: t, e: e, rt: rt}
}

func (c *retainCancelEnv) exec(sql string, args ...any) {
	c.t.Helper()
	conn, err := c.e.Pool.Acquire(context.Background())
	if err != nil {
		c.t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(context.Background(), sql, args...); err != nil {
		c.t.Fatal(err)
	}
}

func (c *retainCancelEnv) entry(internal entry.Runner) *entry.Service {
	c.t.Helper()
	svc, err := c.rt.Entry()
	if err != nil {
		c.t.Fatal(err)
	}
	if internal != nil {
		svc.Internal = internal
	}
	return svc
}

func cancelItems(format string, n int) []pipeline.Item {
	out := make([]pipeline.Item, n)
	for i := range n {
		m := pyjson.NewOrderedMap()
		m.Set("content", fmt.Sprintf(format, i))
		out[i] = m
	}
	return out
}

// TestRetainCheckpointUpstream: an operation cancelled while its first sub-batch runs stops
// before the second, and the unprocessed items come back empty.
func TestRetainCheckpointUpstream(t *testing.T) {
	c := openRetainCancelEnv(t, 1)
	bankID := "test-op-cancel-" + ids.NewUUID().String()[:8]
	opID := ids.NewUUID().String()
	c.exec(`INSERT INTO `+retainCancelSchema+`.banks (bank_id, name) VALUES ($1, $1)`, bankID)
	c.exec(`INSERT INTO `+retainCancelSchema+`.async_operations (operation_id, bank_id, operation_type, status)
		VALUES ($1, $2, 'retain', 'processing')`, opID, bankID)
	var mu sync.Mutex
	calls := 0
	svc := c.entry(func(ctx context.Context, r entry.InternalRequest) (pipeline.Result, error) {
		res, err := c.rt.Run(ctx, r)
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			c.exec(`UPDATE `+retainCancelSchema+`.async_operations SET status = 'cancelled' WHERE operation_id = $1`, opID)
		}
		return res, err
	})
	items := cancelItems("Memory item %d about something interesting.", 4)
	res, err := svc.RetainBatchAsync(context.Background(), entry.Request{BankID: bankID, Items: items,
		RC: &engine.RequestContext{Internal: true}, OperationID: opID})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.MemoryIDs) != len(items) {
		t.Fatalf("want one slot per input, got %d", len(res.MemoryIDs))
	}
	nonEmpty := 0
	for _, ids := range res.MemoryIDs {
		if len(ids) > 0 {
			nonEmpty++
		}
	}
	if nonEmpty >= len(items) || !res.Cancelled || calls != 1 {
		t.Fatalf("want an early stop after one sub-batch: %d non-empty, cancelled %v, %d sub-batches ran", nonEmpty, res.Cancelled, calls)
	}
}

// fakeSubBatches stands in for each sub-batch's work, so a write after the caller unwound shows:
// item i is sub-batch i; sub-batch 0 finishes at once, the others stay in flight until cancelled
// or for 500 ms.
type fakeSubBatches struct {
	inFlight, failIdx int
	mu                sync.Mutex
	writes            []int
	started           map[int]bool
	cancelled         map[int]bool
	allInFlight       chan struct{}
}

func newFakeSubBatches(inFlight, failIdx int) *fakeSubBatches {
	return &fakeSubBatches{inFlight: inFlight, failIdx: failIdx, started: map[int]bool{}, cancelled: map[int]bool{},
		allInFlight: make(chan struct{})}
}

func (f *fakeSubBatches) run(ctx context.Context, r entry.InternalRequest) (pipeline.Result, error) {
	content, _ := r.Items[0].Get("content")
	words := strings.Fields(content.(string))
	idx, err := strconv.Atoi(strings.TrimSuffix(words[len(words)-1], "."))
	if err != nil {
		return pipeline.Result{}, err
	}
	if idx > 0 {
		f.mu.Lock()
		f.started[idx] = true
		if len(f.started) == f.inFlight {
			close(f.allInFlight)
		}
		f.mu.Unlock()
		if idx == f.failIdx {
			<-f.allInFlight
			return pipeline.Result{}, errors.New("sub-batch failed")
		}
		select {
		case <-ctx.Done():
			f.mu.Lock()
			f.cancelled[idx] = true
			f.mu.Unlock()
			return pipeline.Result{}, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	f.mu.Lock()
	f.writes = append(f.writes, idx)
	f.mu.Unlock()
	return pipeline.Result{MemoryIDs: make([][]string, len(r.Items))}, nil
}

func (f *fakeSubBatches) check(t *testing.T, wantCancelled []int) {
	t.Helper()
	time.Sleep(time.Second)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.writes, []int{0}) {
		t.Errorf("sub-batches wrote after the caller unwound: %v", f.writes)
	}
	var got []int
	for i := range f.cancelled {
		got = append(got, i)
	}
	slices.Sort(got)
	if !slices.Equal(got, wantCancelled) {
		t.Errorf("cancelled %v, want %v", got, wantCancelled)
	}
}

// TestRetainKillStopsInFlightSubBatches: leaving the sub-batch loop early, on a wall-clock kill
// or a failing sibling, cancels the sub-batches still in flight.
func TestRetainKillStopsInFlightSubBatches(t *testing.T) {
	for _, concurrency := range []int{1, 3} {
		t.Run(fmt.Sprintf("wall_clock_kill_cancels_in_flight_sub_batches/%d", concurrency), func(t *testing.T) {
			c := openRetainCancelEnv(t, concurrency)
			f := newFakeSubBatches(concurrency, -1)
			svc := c.entry(f.run)
			ctx, kill := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() {
				_, err := svc.RetainBatchAsync(ctx, entry.Request{BankID: "test-op-cancel-kill", Items: cancelItems("Memory item %d.", 4),
					RC: &engine.RequestContext{Internal: true}})
				done <- err
			}()
			select {
			case <-f.allInFlight:
			case <-time.After(30 * time.Second):
				t.Fatal("sub-batches never all in flight")
			}
			kill()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("killed retain returned %v", err)
			}
			want := make([]int, concurrency)
			for i := range want {
				want[i] = i + 1
			}
			f.check(t, want)
		})
	}

	t.Run("failing_sibling_cancels_the_others", func(t *testing.T) {
		c := openRetainCancelEnv(t, 2)
		f := newFakeSubBatches(2, 1)
		svc := c.entry(f.run)
		_, err := svc.RetainBatchAsync(context.Background(), entry.Request{BankID: "test-op-cancel-fail", Items: cancelItems("Memory item %d.", 4),
			RC: &engine.RequestContext{Internal: true}})
		if err == nil || err.Error() != "sub-batch failed" {
			t.Fatalf("want the sibling's error, got %v", err)
		}
		f.check(t, []int{2})
	})
}
