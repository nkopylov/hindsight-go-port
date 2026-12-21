//go:build integration

package submit_test

import (
	"context"
	"sync"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
)

const atomicSchema = "submit_atomic_it"

// TestConsolidationSubmitAtomicDedup ports test_consolidation_submit_atomic_dedup.py: unscoped
// consolidation submits are serialized per bank and share one pending row; scoped ones never
// dedupe and never absorb an unscoped one.
func TestConsolidationSubmitAtomicDedup(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{atomicSchema}, Configured: atomicSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + atomicSchema, "HINDSIGHT_API_LLM_PROVIDER=mock"})
	if err != nil {
		t.Fatal(err)
	}
	opts := pool.OptionsFromConfig(&cfg.Static, url, "submit-atomic")
	opts.MinSize, opts.MaxSize = 1, 10
	p, err := pool.Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, p, nil, clock.Real{})
	t.Cleanup(e.Close)
	rc := &engine.RequestContext{Internal: true}
	conn := func() *pool.Conn {
		t.Helper()
		c, err := p.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		c := conn()
		defer c.Release()
		if _, err := c.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	pending := func(bankID string) int {
		t.Helper()
		c := conn()
		defer c.Release()
		var n int
		if err := c.QueryRow(ctx, `SELECT COUNT(*) FROM `+atomicSchema+`.async_operations
            WHERE bank_id = $1 AND operation_type = 'consolidation' AND status = 'pending'`, bankID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	bank := func(t *testing.T) string {
		t.Helper()
		id := "test-atomic-" + ids.NewUUID().String()[:8]
		exec(`INSERT INTO `+atomicSchema+`.banks (bank_id, name) VALUES ($1, $2) ON CONFLICT DO NOTHING`, id, id)
		t.Cleanup(func() {
			exec(`DELETE FROM `+atomicSchema+`.async_operations WHERE bank_id = $1`, id)
			exec(`DELETE FROM `+atomicSchema+`.banks WHERE bank_id = $1`, id)
		})
		return id
	}
	unscoped := func(t *testing.T, bankID string) *submit.Result {
		t.Helper()
		r, err := submit.Consolidation(ctx, e, rc, bankID, submit.ConsolidationOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	scoped := func(t *testing.T, bankID string, scope ...string) *submit.Result {
		t.Helper()
		r, err := submit.Consolidation(ctx, e, rc, bankID, submit.ConsolidationOptions{ObservationScopes: [][]string{scope}})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	t.Run("ConcurrentSubmitsLeaveOnePending", func(t *testing.T) {
		bankID := bank(t)
		results := make([]*submit.Result, 5)
		errs := make([]error, 5)
		var wg sync.WaitGroup
		for i := range results {
			wg.Go(func() {
				results[i], errs[i] = submit.Consolidation(ctx, e, rc, bankID, submit.ConsolidationOptions{})
			})
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		if n := pending(bankID); n != 1 {
			t.Fatalf("pending = %d, want 1", n)
		}
		opIDs := map[string]bool{}
		deduped := 0
		for _, r := range results {
			opIDs[r.OperationID] = true
			if r.Deduplicated {
				deduped++
			}
		}
		if len(opIDs) != 1 {
			t.Fatalf("all submits should share one op, got %v", opIDs)
		}
		if deduped != 4 {
			t.Fatalf("deduplicated = %d, want 4", deduped)
		}
	})

	t.Run("SequentialSubmitDedups", func(t *testing.T) {
		bankID := bank(t)
		first := unscoped(t, bankID)
		second := unscoped(t, bankID)
		if second.OperationID != first.OperationID || !second.Deduplicated {
			t.Fatalf("second = %+v, want the first op %s deduplicated", second, first.OperationID)
		}
		if n := pending(bankID); n != 1 {
			t.Fatalf("pending = %d, want 1", n)
		}
	})

	t.Run("UnscopedNotDedupedAgainstScopedPending", func(t *testing.T) {
		bankID := bank(t)
		s := scoped(t, bankID, "proj-a")
		u := unscoped(t, bankID)
		if u.Deduplicated || u.OperationID == s.OperationID {
			t.Fatalf("full-bank submit must not dedup against a scoped pending op: %+v", u)
		}
		if n := pending(bankID); n != 2 {
			t.Fatalf("pending = %d, want 2", n)
		}
		u2 := unscoped(t, bankID)
		if u2.OperationID != u.OperationID || !u2.Deduplicated {
			t.Fatalf("second unscoped = %+v, want %s deduplicated", u2, u.OperationID)
		}
		if n := pending(bankID); n != 2 {
			t.Fatalf("pending = %d, want 2", n)
		}
	})

	t.Run("ScopedSubmitsAreNotDeduped", func(t *testing.T) {
		bankID := bank(t)
		r1 := scoped(t, bankID, "proj-a")
		r2 := scoped(t, bankID, "proj-b")
		if r1.OperationID == r2.OperationID || r2.Deduplicated {
			t.Fatalf("scoped submits deduped: %+v %+v", r1, r2)
		}
		if n := pending(bankID); n != 2 {
			t.Fatalf("pending = %d, want 2", n)
		}
	})

	t.Run("APendingRowWithoutATaskDoesNotSwallowTheNextSubmit", func(t *testing.T) {
		bankID := bank(t)
		shell := ids.NewUUID().String()
		exec(`INSERT INTO `+atomicSchema+`.async_operations (operation_id, bank_id, operation_type, status, task_payload)
            VALUES ($1, $2, 'consolidation', 'pending', NULL)`, shell, bankID)
		r := unscoped(t, bankID)
		if r.Deduplicated || r.OperationID == shell {
			t.Fatalf("submit deduplicated into the payload-less row: %+v", r)
		}
		c := conn()
		defer c.Release()
		var runnable bool
		if err := c.QueryRow(ctx, `SELECT task_payload IS NOT NULL FROM `+atomicSchema+`.async_operations WHERE operation_id = $1`,
			r.OperationID).Scan(&runnable); err != nil || !runnable {
			t.Fatalf("runnable %v, err %v", runnable, err)
		}
	})
}
