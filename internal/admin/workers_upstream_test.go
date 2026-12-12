package admin

import (
	"context"
	"fmt"
	"testing"
)

// TestWorkerDecommissionUpstream ports test_worker.py's TestWorkerDecommission and
// TestDecommissionAllWorkers onto the decommission-worker(s) statements.
func TestWorkerDecommissionUpstream(t *testing.T) {
	conn := schemaConn(t)
	ctx := context.Background()
	banks := 0
	bank := func() string {
		banks++
		id := fmt.Sprintf("test-worker-%04d", banks)
		exec(t, conn, `INSERT INTO public.banks (bank_id, name) VALUES ($1, $1)`, id)
		return id
	}
	insert := func(b, status, worker string) {
		var w *string
		if worker != "" {
			w = &worker
		}
		exec(t, conn, `INSERT INTO public.async_operations (bank_id, operation_type, status, task_payload, worker_id, claimed_at)
			VALUES ($1, 'test', $2, '{"type": "test_task"}'::jsonb, $3, CASE WHEN $3::text IS NULL THEN NULL ELSE now() END)`, b, status, w)
	}
	count := func(where string, args ...any) int64 {
		return scalar[int64](t, conn, `SELECT count(*) FROM public.async_operations WHERE `+where, args...)
	}
	reset := func() { exec(t, conn, `DELETE FROM public.async_operations`) }

	t.Run("WorkerDecommission/decommission_releases_worker_tasks", func(t *testing.T) {
		reset()
		b := bank()
		for range 5 {
			insert(b, "processing", "worker-to-decommission")
		}
		n, err := DecommissionWorker(ctx, conn, "worker-to-decommission", "public")
		if err != nil || n != 5 {
			t.Fatalf("released %d, %v", n, err)
		}
		if c := count(`bank_id = $1 AND (status <> 'pending' OR worker_id IS NOT NULL OR claimed_at IS NOT NULL)`, b); c != 0 {
			t.Fatalf("%d rows not released", c)
		}
	})

	t.Run("WorkerDecommission/decommission_does_not_affect_other_workers", func(t *testing.T) {
		reset()
		b := bank()
		for range 3 {
			insert(b, "processing", "worker-1")
			insert(b, "processing", "worker-2")
		}
		if _, err := DecommissionWorker(ctx, conn, "worker-1", "public"); err != nil {
			t.Fatal(err)
		}
		if c := count(`bank_id = $1 AND worker_id IS NULL`, b); c != 3 {
			t.Fatalf("%d released, want 3", c)
		}
		if c := count(`bank_id = $1 AND worker_id = 'worker-2' AND status = 'processing'`, b); c != 3 {
			t.Fatalf("%d left with worker-2, want 3", c)
		}
	})

	t.Run("DecommissionAllWorkers/decommission_all_releases_all_processing_tasks", func(t *testing.T) {
		reset()
		b := bank()
		for _, w := range []string{"worker-a", "worker-b", "worker-c"} {
			insert(b, "processing", w)
			insert(b, "processing", w)
		}
		rel, err := DecommissionAllWorkers(ctx, conn, "public")
		if err != nil || len(rel) != 6 {
			t.Fatalf("released %d, %v", len(rel), err)
		}
		if c := count(`bank_id = $1 AND (status <> 'pending' OR worker_id IS NOT NULL OR claimed_at IS NOT NULL)`, b); c != 0 {
			t.Fatalf("%d rows not released", c)
		}
	})

	t.Run("DecommissionAllWorkers/decommission_all_does_not_affect_pending_or_completed", func(t *testing.T) {
		reset()
		b := bank()
		insert(b, "pending", "")
		insert(b, "completed", "")
		insert(b, "processing", "dead-worker")
		processing := scalar[string](t, conn, `SELECT operation_id::text FROM public.async_operations WHERE status = 'processing'`)
		rel, err := DecommissionAllWorkers(ctx, conn, "public")
		if err != nil || len(rel) != 1 {
			t.Fatalf("released %+v, %v", rel, err)
		}
		if got := scalar[string](t, conn, `SELECT $1::uuid::text`, rel[0].OperationID); got != processing {
			t.Fatalf("released %s, want %s", got, processing)
		}
		if c := count(`bank_id = $1 AND status = 'completed'`, b); c != 1 {
			t.Fatal("the completed row changed")
		}
		if c := count(`bank_id = $1 AND status = 'pending'`, b); c != 2 {
			t.Fatalf("%d pending, want 2", c)
		}
	})

	t.Run("DecommissionAllWorkers/decommission_all_returns_empty_when_no_processing", func(t *testing.T) {
		reset()
		b := bank()
		for range 3 {
			insert(b, "pending", "")
		}
		rel, err := DecommissionAllWorkers(ctx, conn, "public")
		if err != nil || len(rel) != 0 {
			t.Fatalf("released %d, %v", len(rel), err)
		}
	})
}
