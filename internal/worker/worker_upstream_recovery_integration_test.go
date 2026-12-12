//go:build integration

package worker

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
)

// TestWorkerUpstreamRecovery holds the ported test_worker.py tests of startup recovery
// (batch 3): handing this worker's stale rows back, failing those over the retry budget, the
// claim cutoff, recovery running beside the claim loop, and the batch-parent reconciliation.
func TestWorkerUpstreamRecovery(t *testing.T) {
	e := newUpEnv(t, dbtest.URL(t), "worker_upstream_recovery_it")
	ctx := e.ctx
	ptr := func(n int) *int { return &n }
	stale := func(b, worker string, retry *int) string {
		return e.insert(op{Bank: b, Status: "processing", Worker: worker, ClaimedNow: true, Retry: retry,
			Payload: map[string]any{"type": "test_task", "bank_id": b}})
	}
	// recoverOwn runs the poller's startup recovery with the database clock as the cutoff.
	recoverOwn := func(p *Poller) int {
		now, err := queue.DBNowUTC(ctx, e.db)
		if err != nil {
			e.t.Fatal(err)
		}
		return p.recover(ctx, now)
	}

	e.sub("WorkerRecovery/recover_own_tasks_resets_processing_to_pending", func(t *testing.T) {
		b := e.bank()
		var ids []string
		for range 3 {
			ids = append(ids, stale(b, "crashed-worker", nil))
		}
		if n := recoverOwn(e.poller("crashed-worker", nil)); n != 3 {
			t.Fatalf("recovered %d, want 3", n)
		}
		for _, id := range ids {
			if s := e.state(id); s.Status != "pending" || s.Worker != nil || s.ClaimedAt != nil {
				t.Fatalf("%+v", s)
			}
		}
	})

	e.sub("WorkerRecovery/recover_own_tasks_does_not_affect_other_workers", func(t *testing.T) {
		b := e.bank()
		for range 2 {
			e.insert(op{Bank: b, Status: "processing", Worker: "worker-1", Payload: map[string]any{"type": "test_task"}})
			e.insert(op{Bank: b, Status: "processing", Worker: "worker-2", Payload: map[string]any{"type": "test_task"}})
		}
		if n := recoverOwn(e.poller("worker-1", nil)); n != 2 {
			t.Fatalf("recovered %d, want 2", n)
		}
		if n := e.count(`bank_id = $1 AND worker_id IS NULL`, b); n != 2 {
			t.Fatalf("%d released, want 2", n)
		}
		if n := e.count(`bank_id = $1 AND worker_id = 'worker-2' AND status = 'processing'`, b); n != 2 {
			t.Fatalf("%d rows still with worker-2", n)
		}
	})

	e.sub("WorkerRecovery/recover_own_tasks_spares_rows_claimed_after_cutoff", func(t *testing.T) {
		b := e.bank()
		cutoff, err := queue.DBNowUTC(ctx, e.db)
		if err != nil {
			t.Fatal(err)
		}
		at := func(d string) string {
			return `'` + cutoff.Format("2006-01-02 15:04:05.999999") + `+00'::timestamptz ` + d
		}
		row := func(claimedAt string, md map[string]any) string {
			return e.insert(op{Bank: b, Status: "processing", Worker: "restarted-worker", ClaimedAt: claimedAt, Metadata: md,
				Payload: map[string]any{"type": "test_task", "bank_id": b}})
		}
		staleRow := row(at("- interval '1 minute'"), nil)
		fresh := row(at("+ interval '1 second'"), nil)
		never := row("NULL", nil)
		staleBatch := row(at("- interval '1 minute'"), map[string]any{"batch_id": "b-old"})
		freshBatch := row(at("+ interval '1 second'"), map[string]any{"batch_id": "b-new"})
		if n := e.poller("restarted-worker", nil).recover(ctx, cutoff); n != 3 {
			t.Fatalf("recovered %d, want 3", n)
		}
		for id, want := range map[string]string{staleRow: "pending", staleBatch: "pending", never: "pending", fresh: "processing", freshBatch: "processing"} {
			if s := e.status(id); s != want {
				t.Fatalf("%s is %s, want %s", id, s, want)
			}
		}
	})

	e.sub("WorkerRecovery/run_claims_before_recovery_finishes", func(t *testing.T) {
		b := e.bank()
		parent := e.insert(op{Bank: b, Type: "batch_retain"})
		release := lockRow(t, e, parent)
		claimed := make(chan struct{}, 1)
		id := e.insert(op{Bank: b, Payload: map[string]any{"type": "test_task"}})
		p := e.poller("w-bg", func(_ context.Context, task *Task) error {
			if task.OperationID == id {
				claimed <- struct{}{}
			}
			return nil
		})
		p.PollInterval = 10 * time.Millisecond
		done := make(chan error, 1)
		runCtx, stop := context.WithCancel(ctx)
		go func() { done <- p.Run(runCtx) }()
		select {
		case <-claimed:
		case <-time.After(10 * time.Second):
			t.Fatal("the worker did not claim while its recovery was still running")
		}
		if s := e.status(parent); s != "pending" {
			t.Fatalf("recovery finished before the claim: parent %s", s)
		}
		stop()
		release()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		p.Shutdown(time.Second)
	})

	e.sub("WorkerRecovery/recover_own_tasks_returns_zero_when_no_stale_tasks", func(t *testing.T) {
		if n := recoverOwn(e.poller("fresh-worker", nil)); n != 0 {
			t.Fatalf("recovered %d", n)
		}
	})

	e.sub("WorkerRecovery/recover_own_tasks_increments_retry_count", func(t *testing.T) {
		id := stale(e.bank(), "crashed-worker-v2", ptr(1))
		if n := recoverOwn(e.poller("crashed-worker-v2", nil)); n != 1 {
			t.Fatalf("recovered %d", n)
		}
		if s := e.state(id); s.Status != "pending" || s.Retry != 2 {
			t.Fatalf("%+v", s)
		}
	})

	e.sub("WorkerRecovery/recover_own_tasks_moves_exceeded_to_failed", func(t *testing.T) {
		b := e.bank()
		ok, fail := stale(b, "crash-loop-worker", ptr(2)), stale(b, "crash-loop-worker", ptr(3))
		p := e.poller("crash-loop-worker", nil)
		p.SetMaxRetries(3)
		if n := recoverOwn(p); n != 1 {
			t.Fatalf("recovered %d, want 1", n)
		}
		if s := e.state(ok); s.Status != "pending" || s.Retry != 3 {
			t.Fatalf("under the limit: %+v", s)
		}
		if s := e.state(fail); s.Status != "failed" || !strings.Contains(deref(s.ErrorMessage), "exceeded") {
			t.Fatalf("at the limit: %+v", s)
		}
	})

	e.sub("WorkerRecovery/recover_own_tasks_handles_null_retry_count", func(t *testing.T) {
		id := stale(e.bank(), "null-retry-worker", nil)
		if n := recoverOwn(e.poller("null-retry-worker", nil)); n != 1 {
			t.Fatalf("recovered %d", n)
		}
		if s := e.state(id); s.Status != "pending" || s.Retry != 1 {
			t.Fatalf("%+v", s)
		}
	})

	e.sub("WorkerRecovery/recover_own_tasks_failed_child_propagates_to_parent", func(t *testing.T) {
		b := e.bank()
		parent := e.insert(op{Bank: b, Type: "batch_retain", Status: "processing"})
		child := e.insert(op{Bank: b, Type: "retain", Status: "processing", Worker: "crash-loop-batch-worker", Retry: ptr(3), ClaimedNow: true,
			Payload: map[string]any{"type": "retain", "bank_id": b}, Metadata: map[string]any{"parent_operation_id": parent}})
		p := e.poller("crash-loop-batch-worker", nil)
		p.SetMaxRetries(3)
		recoverOwn(p)
		if s := e.status(child); s != "failed" {
			t.Fatalf("child %s", s)
		}
		if s := e.status(parent); s != "failed" {
			t.Fatalf("parent %s, want failed", s)
		}
	})

	orphan := func(b string) string { return e.insert(op{Bank: b, Type: "batch_retain"}) }
	kid := func(b, parent, status, msg string) {
		id := e.insert(op{Bank: b, Type: "retain", Status: status, Payload: map[string]any{}, Metadata: map[string]any{"parent_operation_id": parent}})
		if msg != "" {
			e.exec(`UPDATE `+e.table+` SET error_message = $2 WHERE operation_id = $1`, id, msg)
		}
	}
	reconcile := func() int {
		n, err := queue.ReconcileOrphanedParents(ctx, e.db, e.table)
		if err != nil {
			e.t.Fatal(err)
		}
		return n
	}

	e.sub("WorkerRecovery/reconcile_completes_parent_when_all_children_completed", func(t *testing.T) {
		b := e.bank()
		p := orphan(b)
		kid(b, p, "completed", "")
		kid(b, p, "completed", "")
		if n := reconcile(); n != 1 {
			t.Fatalf("reconciled %d", n)
		}
		if s := e.state(p); s.Status != "completed" || s.CompletedAt == nil {
			t.Fatalf("%+v", s)
		}
	})

	e.sub("WorkerRecovery/reconcile_fails_parent_when_a_child_failed", func(t *testing.T) {
		b := e.bank()
		p := orphan(b)
		kid(b, p, "completed", "")
		kid(b, p, "failed", "boom: extraction failed")
		if n := reconcile(); n != 1 {
			t.Fatalf("reconciled %d", n)
		}
		if s := e.state(p); s.Status != "failed" || deref(s.ErrorMessage) != "boom: extraction failed" {
			t.Fatalf("%+v", s)
		}
	})

	e.sub("WorkerRecovery/reconcile_fails_orphaned_parent_with_no_children", func(t *testing.T) {
		p := orphan(e.bank())
		if n := reconcile(); n != 1 {
			t.Fatalf("reconciled %d", n)
		}
		if s := e.state(p); s.Status != "failed" || !strings.Contains(deref(s.ErrorMessage), "orphaned batch_retain parent") || s.CompletedAt == nil {
			t.Fatalf("%+v", s)
		}
	})

	e.sub("WorkerRecovery/reconcile_leaves_parent_with_live_child_untouched", func(t *testing.T) {
		b := e.bank()
		p := orphan(b)
		kid(b, p, "completed", "")
		kid(b, p, "pending", "")
		if n := reconcile(); n != 0 {
			t.Fatalf("reconciled %d", n)
		}
		if s := e.status(p); s != "pending" {
			t.Fatalf("%s", s)
		}
	})
}

// lockRow holds a row lock on an operation until the returned release.
func lockRow(t *testing.T, e *upEnv, id string) func() {
	t.Helper()
	c, err := e.db.Acquire(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := c.Raw().Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(e.ctx, `SELECT 1 FROM `+e.table+` WHERE operation_id = $1 FOR UPDATE`, id); err != nil {
		t.Fatal(err)
	}
	return func() {
		_ = tx.Rollback(e.ctx)
		c.Release()
	}
}
