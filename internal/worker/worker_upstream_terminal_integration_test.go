//go:build integration

package worker

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// flakyRows fails the first fails calls of one terminal write, then hands them to queueRows.
type flakyRows struct {
	queueRows
	kind  string
	fails int
	calls int
}

func (f *flakyRows) hit() error {
	f.calls++
	if f.fails < 0 || f.calls <= f.fails {
		return &pyerrors.Error{Class: "ConnectionResetError", Msg: "connection lost"}
	}
	return nil
}

func (f *flakyRows) completed(ctx context.Context, id string) error {
	if f.kind == "completed" {
		if err := f.hit(); err != nil {
			return err
		}
	}
	return f.queueRows.completed(ctx, id)
}

func (f *flakyRows) failed(ctx context.Context, id, msg string) error {
	if f.kind == "failed" {
		if err := f.hit(); err != nil {
			return err
		}
	}
	return f.queueRows.failed(ctx, id, msg)
}

// TestWorkerUpstreamTerminal holds the ported test_worker.py tests of the poller's terminal
// writes (batch 1): what an execution leaves on its row, retried and abandoned terminal writes,
// the parent roll-up of a failed child, and cancelled rows staying cancelled.
func TestWorkerUpstreamTerminal(t *testing.T) {
	e := newUpEnv(t, dbtest.URL(t), "worker_upstream_terminal_it")
	ctx := e.ctx
	payload := func(typ, id, bank string) map[string]any {
		return map[string]any{"type": typ, "operation_id": id, "bank_id": bank}
	}
	processing := func(bank, opType string, p func(id string) map[string]any) string {
		id := newID()
		return e.insert(op{ID: id, Bank: bank, Type: opType, Status: "processing", Payload: p(id), Worker: "test-worker-1", ClaimedNow: true})
	}

	e.sub("WorkerPoller/execute_task_executor_marks_completed", func(t *testing.T) {
		b := e.bank()
		id := processing(b, "test", func(id string) map[string]any { return payload("test_task", id, b) })
		executed := 0
		p := e.poller("test-worker-1", func(ctx context.Context, _ *Task) error {
			executed++
			e.exec(`UPDATE `+e.table+` SET status = 'completed', completed_at = now(), updated_at = now() WHERE operation_id = $1`, id)
			return nil
		})
		p.run(ctx, e.task(id, b, "test", payload("test_task", id, b)))
		s := e.state(id)
		if executed != 1 || s.Status != "completed" || s.CompletedAt == nil {
			t.Fatalf("executed %d, %+v", executed, s)
		}
	})

	e.sub("WorkerPoller/executor_failed_status_not_overridden", func(t *testing.T) {
		b := e.bank()
		id := processing(b, "test", func(id string) map[string]any { return payload("test_task", id, b) })
		p := e.poller("test-worker-1", func(context.Context, *Task) error {
			e.exec(`UPDATE `+e.table+` SET status = 'failed', error_message = $2, completed_at = now(), updated_at = now() WHERE operation_id = $1`,
				id, "Simulated conversion error: file format not supported")
			return nil
		})
		p.run(ctx, e.task(id, b, "test", payload("test_task", id, b)))
		s := e.state(id)
		if s.Status != "failed" || !strings.Contains(deref(s.ErrorMessage), "Simulated conversion error") {
			t.Fatalf("the poller overwrote the executor's status: %+v", s)
		}
	})

	e.sub("WorkerPoller/executor_defer_requeues_without_bumping_retry_count", func(t *testing.T) {
		b := e.bank()
		id := processing(b, "retain", func(id string) map[string]any { return payload("retain", id, b) })
		until := time.Now().UTC().Add(5 * time.Minute)
		p := e.poller("test-worker-1", func(context.Context, *Task) error {
			return &Defer{At: until, Reason: "upstream quota window not yet open"}
		})
		p.run(ctx, e.task(id, b, "retain", payload("retain", id, b)))
		s := e.state(id)
		if s.Status != "pending" || s.Worker != nil || s.ClaimedAt != nil || s.Retry != 0 || s.ErrorMessage != nil || s.NextRetryAt == nil {
			t.Fatalf("%+v", s)
		}
		if d := s.NextRetryAt.Sub(until); d > time.Second || d < -time.Second {
			t.Fatalf("next_retry_at %s, want %s", s.NextRetryAt, until)
		}
	})

	e.sub("WorkerPoller/a_store_shed_defers_counts_up_and_fails_at_the_cap", func(t *testing.T) {
		b := e.bank()
		id := newID()
		body := payload("batch_retain", id, b)
		// The cap is 180 deferrals: the row starts two short of it, as the upstream test lowers
		// the cap to 2.
		start := storeBackpressureMaxDefers - 2
		e.insert(op{ID: id, Bank: b, Type: "retain", Status: "processing", Payload: body, Worker: "test-worker-1", ClaimedNow: true,
			Metadata: map[string]any{StoreBackpressureDefersKey: start}})
		var notified []string
		p := e.poller("test-worker-1", func(context.Context, *Task) error {
			return &pyerrors.Error{Class: "RuntimeError", Msg: "StatusCode.UNAVAILABLE: writes are shed while the fold catches up"}
		})
		p.OnWallTimeout = func(_ context.Context, _ *Task, _ string, stage string) { notified = append(notified, stage) }
		runOnce := func() opState {
			e.exec(`UPDATE `+e.table+` SET status = 'processing', worker_id = 'test-worker-1', claimed_at = now() WHERE operation_id = $1`, id)
			p.run(ctx, e.task(id, b, "retain", body))
			return e.state(id)
		}
		for n := start + 1; n <= start+2; n++ {
			s := runOnce()
			if s.Status != "pending" || s.Retry != 0 || s.Metadata[StoreBackpressureDefersKey] != float64(n) {
				t.Fatalf("deferral %d: %+v", n, s)
			}
		}
		s := runOnce()
		if s.Status != "failed" || !strings.Contains(deref(s.ErrorMessage), "kept shedding") {
			t.Fatalf("at the cap: %+v", s)
		}
		if len(notified) != 1 || notified[0] != StoreBackpressureStage {
			t.Fatalf("notified %v", notified)
		}
	})

	e.sub("WorkerPoller/deferred_task_not_picked_up_until_exec_date", func(t *testing.T) {
		b := e.bank()
		id := newID()
		e.insert(op{ID: id, Bank: b, Type: "retain", Payload: payload("retain", id, b), NextRetry: "now() + interval '5 minutes'"})
		p := e.poller("test-worker-1", nil)
		if hasID(e.claim(p), id) {
			t.Fatal("a deferred task was claimed before its exec date")
		}
		e.exec(`UPDATE `+e.table+` SET next_retry_at = now() - interval '1 minute' WHERE operation_id = $1`, id)
		if !hasID(e.claim(p), id) {
			t.Fatal("the task was not claimed once next_retry_at passed")
		}
	})

	insertClaimable := func(b string) string {
		id := newID()
		return e.insert(op{ID: id, Bank: b, Payload: map[string]any{"type": "test_task", "bank_id": b, "operation_id": id}})
	}
	claimOurs := func(p *Poller, id string) *Task {
		t := e.t
		t.Helper()
		for _, task := range e.claim(p) {
			if task.OperationID == id {
				return task
			}
		}
		t.Fatal("the test operation was not claimed")
		return nil
	}

	e.sub("TaskReleaseOnStop/failed_terminal_write_is_retried_until_it_lands", func(t *testing.T) {
		id := insertClaimable(e.bank())
		p := e.poller("release-worker", func(context.Context, *Task) error {
			return &pyerrors.Error{Class: "RuntimeError", Msg: "executor blew up"}
		})
		rows := &flakyRows{queueRows: queueRows{p, p.Schema}, kind: "failed", fails: 1}
		p.rows = rows
		(&virtualTime{now: time.Unix(1000, 0)}).install(p)
		p.run(ctx, claimOurs(p, id))
		if s := e.waitStatus(id, "failed", 5*time.Second); s.Status != "failed" || rows.calls != 2 {
			t.Fatalf("%+v after %d writes", s, rows.calls)
		}
	})

	e.sub("TaskReleaseOnStop/lost_completed_write_does_not_mark_finished_work_failed", func(t *testing.T) {
		id := insertClaimable(e.bank())
		p := e.poller("release-worker", nil)
		rows := &flakyRows{queueRows: queueRows{p, p.Schema}, kind: "completed", fails: 1}
		p.rows = rows
		(&virtualTime{now: time.Unix(1000, 0)}).install(p)
		p.run(ctx, claimOurs(p, id))
		if s := e.waitStatus(id, "completed", 5*time.Second); s.Status != "completed" || rows.calls != 2 {
			t.Fatalf("%+v after %d writes", s, rows.calls)
		}
	})

	e.sub("TaskReleaseOnStop/terminal_write_past_deadline_shuts_worker_down", func(t *testing.T) {
		id := insertClaimable(e.bank())
		p := e.poller("release-worker", nil)
		p.rows = &flakyRows{queueRows: queueRows{p, p.Schema}, kind: "completed", fails: -1}
		v := &virtualTime{now: time.Unix(1000, 0)}
		v.install(p)
		p.run(ctx, claimOurs(p, id))
		if v.exits != 1 {
			t.Fatalf("exits %d", v.exits)
		}
		if s := e.status(id); s != "processing" {
			t.Fatalf("finished work must stay processing here, got %s", s)
		}
		if n := e.reclaim(p, nil); n != 1 {
			t.Fatalf("recovery handed back %d rows, want 1", n)
		}
	})

	dropped := func(write func(string) error, schemaName, status string) (bool, int) {
		p := e.poller("dropped-schema-worker", nil)
		v := &virtualTime{now: time.Unix(1000, 0)}
		v.install(p)
		landed := p.writeTerminal(ctx, &Task{OperationID: newID(), Schema: schemaName, Payload: pyjson.NewOrderedMap()}, status, write)
		return landed, v.exits
	}

	e.sub("TerminalWriteToADroppedSchema/a_dropped_schema_drops_the_task_and_keeps_the_worker", func(t *testing.T) {
		gone := "tenant_gone_" + newID()[:8]
		landed, exits := dropped(func(string) error {
			return &pgconn.PgError{Code: "42P01", Message: `relation "` + gone + `.async_operations" does not exist`}
		}, gone, "completed")
		if landed || exits != 0 {
			t.Fatalf("landed %v, exits %d: a dropped schema must not shut the worker down", landed, exits)
		}
	})

	e.sub("TerminalWriteToADroppedSchema/a_missing_table_elsewhere_still_shuts_down", func(t *testing.T) {
		landed, exits := dropped(func(string) error {
			return &pgconn.PgError{Code: "42P01", Message: `relation "some_other_table" does not exist`}
		}, e.schema, "completed")
		if landed || exits != 1 {
			t.Fatalf("landed %v, exits %d", landed, exits)
		}
	})

	e.sub("TerminalWriteToADroppedSchema/an_unreachable_db_still_shuts_down", func(t *testing.T) {
		landed, exits := dropped(func(string) error {
			return &pyerrors.Error{Class: "ConnectionResetError", Msg: "connection lost"}
		}, "tenant_gone_"+newID()[:8], "failed")
		if landed || exits != 1 {
			t.Fatalf("landed %v, exits %d", landed, exits)
		}
	})

	e.sub("WorkerTaskBackend/worker_backend_child_task_stays_pending_in_db", func(t *testing.T) {
		b := e.bank()
		parent := newID()
		e.insert(op{ID: parent, Bank: b, Type: "retain", Status: "processing", Payload: payload("batch_retain", parent, b), Worker: "test-worker-1", ClaimedNow: true})
		child := newID()
		e.insert(op{ID: child, Bank: b, Type: "consolidation", Payload: payload("consolidation", child, b)})
		p := e.poller("test-worker-1", func(context.Context, *Task) error {
			e.exec(`UPDATE `+e.table+` SET status = 'completed', completed_at = now() WHERE operation_id = $1`, parent)
			return nil
		})
		p.run(ctx, e.task(parent, b, "retain", payload("batch_retain", parent, b)))
		if s := e.status(parent); s != "completed" {
			t.Fatalf("parent %s", s)
		}
		if s := e.state(child); s.Status != "pending" || s.Worker != nil {
			t.Fatalf("the child ran inline: %+v", s)
		}
		if !hasID(e.claim(p), child) {
			t.Fatal("the child was not claimable on the next poll")
		}
	})

	e.sub("pending_breakdown_explains_unclaimable_rows", func(t *testing.T) {
		logs := captureLogs(t)
		p := e.poller("test-worker-pending-breakdown", nil)
		p.MaxSlots = 5
		b := e.bank()
		test := map[string]any{"type": "test"}
		e.insert(op{Bank: b, Type: "batch_retain"})
		e.insert(op{Bank: b, Type: "retain", Payload: test, NextRetry: "now() + interval '1 hour'"})
		e.insert(op{Bank: b, Type: "retain", Payload: test, Worker: "ghost-worker"})
		e.insert(op{Bank: b, Type: "retain", Payload: test})
		e.insert(op{Bank: b, Type: "consolidation", Payload: test})
		p.logProgressIfDue(ctx)
		got := lines(logs(), "INFO [PENDING_BREAKDOWN]")
		want := "INFO [PENDING_BREAKDOWN] batch_retain: total=1 payload_null=1 retry_blocked=0 assigned=0 | " +
			"consolidation: total=1 payload_null=0 retry_blocked=0 assigned=0 | " +
			"retain: total=3 payload_null=0 retry_blocked=1 assigned=1"
		if len(got) != 1 || got[0] != want {
			t.Fatalf("breakdown lines %q, want [%q]", got, want)
		}
		if stats := lines(logs(), "INFO [WORKER_STATS]"); len(stats) != 1 {
			t.Fatalf("stats lines %q", stats)
		}
		p.logProgressIfDue(ctx)
		if got := lines(logs(), "INFO [PENDING_BREAKDOWN]"); len(got) != 1 {
			t.Fatalf("a second log within the interval: %q", got)
		}
	})

	withParent := func(b, parent, status string) string {
		return e.insert(op{Bank: b, Type: "retain", Status: status, Metadata: map[string]any{"parent_operation_id": parent}})
	}
	parentOp := func(b, status string) string { return e.insert(op{Bank: b, Type: "batch_retain", Status: status}) }
	markFailed := func(id, msg string) {
		if err := queue.MarkFailed(ctx, e.db, e.table, id, msg); err != nil {
			e.t.Fatal(err)
		}
	}
	markCompleted := func(id string) {
		if err := queue.MarkCompleted(ctx, e.db, e.table, id); err != nil {
			e.t.Fatal(err)
		}
	}

	e.sub("MarkFailedParentPropagation/cancelled_sibling_counts_as_done_and_settles_parent", func(t *testing.T) {
		b := e.bank()
		parent := parentOp(b, "processing")
		withParent(b, parent, "cancelled")
		last := withParent(b, parent, "processing")
		markCompleted(last)
		if s := e.status(parent); s != "cancelled" {
			t.Fatalf("parent %s, want cancelled", s)
		}
	})

	e.sub("MarkFailedParentPropagation/failed_sibling_outranks_cancelled_one", func(t *testing.T) {
		b := e.bank()
		parent := parentOp(b, "processing")
		withParent(b, parent, "cancelled")
		last := withParent(b, parent, "processing")
		markFailed(last, "DB constraint violation")
		if s := e.state(parent); s.Status != "failed" || !strings.Contains(deref(s.ErrorMessage), "DB constraint violation") {
			t.Fatalf("parent %+v", s)
		}
	})

	e.sub("MarkFailedParentPropagation/mark_failed_finalises_parent_when_last_sibling_fails", func(t *testing.T) {
		b := e.bank()
		parent := parentOp(b, "pending")
		withParent(b, parent, "completed")
		child := withParent(b, parent, "processing")
		markFailed(child, "DB constraint violation")
		if s := e.state(child); s.Status != "failed" || !strings.Contains(deref(s.ErrorMessage), "DB constraint violation") {
			t.Fatalf("child %+v", s)
		}
		if s := e.state(parent); s.Status != "failed" || !strings.Contains(deref(s.ErrorMessage), "DB constraint violation") {
			t.Fatalf("parent %+v", s)
		}
	})

	e.sub("MarkFailedParentPropagation/mark_failed_finalises_parent_when_last_sibling_is_sole_child", func(t *testing.T) {
		b := e.bank()
		parent := parentOp(b, "pending")
		markFailed(withParent(b, parent, "processing"), "unexpected error")
		if s := e.status(parent); s != "failed" {
			t.Fatalf("parent %s", s)
		}
	})

	e.sub("MarkFailedParentPropagation/mark_failed_does_not_finalise_parent_when_siblings_still_pending", func(t *testing.T) {
		b := e.bank()
		parent := parentOp(b, "pending")
		child := withParent(b, parent, "processing")
		withParent(b, parent, "pending")
		markFailed(child, "early failure")
		if s := e.status(child); s != "failed" {
			t.Fatalf("child %s", s)
		}
		if s := e.status(parent); s != "pending" {
			t.Fatalf("parent %s, want pending", s)
		}
	})

	e.sub("MarkFailedParentPropagation/mark_failed_no_parent_is_safe", func(t *testing.T) {
		id := e.insert(op{Bank: e.bank(), Type: "retain", Status: "processing"})
		markFailed(id, "standalone failure")
		if s := e.status(id); s != "failed" {
			t.Fatalf("%s", s)
		}
	})

	e.sub("MarkFailedParentPropagation/unhandled_exception_via_execute_task_propagates_to_parent", func(t *testing.T) {
		b := e.bank()
		parent := parentOp(b, "pending")
		child := withParent(b, parent, "processing")
		p := e.poller("test-worker-1", func(context.Context, *Task) error {
			return &pyerrors.Error{Class: "RuntimeError", Msg: "Simulated DB constraint violation — transaction rolled back"}
		})
		p.run(ctx, e.task(child, b, "retain", payload("retain", child, b)))
		if s := e.status(child); s != "failed" {
			t.Fatalf("child %s", s)
		}
		if s := e.status(parent); s != "failed" {
			t.Fatalf("parent %s", s)
		}
	})

	cancelledOp := func() string {
		return e.insert(op{Bank: e.bank(), Type: "consolidation", Status: "cancelled", Worker: "test-worker-1"})
	}

	e.sub("CancelledStatusIsFinal/mark_failed_does_not_overwrite_cancelled", func(t *testing.T) {
		id := cancelledOp()
		markFailed(id, "boom")
		if s := e.state(id); s.Status != "cancelled" || s.ErrorMessage != nil {
			t.Fatalf("%+v", s)
		}
	})

	e.sub("CancelledStatusIsFinal/schedule_retry_does_not_requeue_cancelled", func(t *testing.T) {
		id := cancelledOp()
		if err := queue.ScheduleRetry(ctx, e.db, e.table, id, time.Now().UTC().Add(time.Minute), "transient"); err != nil {
			t.Fatal(err)
		}
		if s := e.state(id); s.Status != "cancelled" || s.Retry != 0 || s.NextRetryAt != nil {
			t.Fatalf("%+v", s)
		}
	})

	e.sub("CancelledStatusIsFinal/defer_does_not_requeue_cancelled", func(t *testing.T) {
		id := cancelledOp()
		if err := queue.Defer(ctx, e.db, e.table, id, time.Now().UTC().Add(time.Minute), "quota", nil); err != nil {
			t.Fatal(err)
		}
		if s := e.status(id); s != "cancelled" {
			t.Fatalf("%s", s)
		}
	})

	e.sub("CancelledStatusIsFinal/mark_completed_does_not_overwrite_cancelled", func(t *testing.T) {
		id := cancelledOp()
		markCompleted(id)
		if s := e.status(id); s != "cancelled" {
			t.Fatalf("%s", s)
		}
	})

	e.sub("CancelledStatusIsFinal/executor_failure_after_cancel_leaves_row_cancelled", func(t *testing.T) {
		b := e.bank()
		id := processing(b, "consolidation", func(id string) map[string]any { return payload("consolidation", id, b) })
		p := e.poller("test-worker-1", func(context.Context, *Task) error {
			e.exec(`UPDATE `+e.table+` SET status = 'cancelled', updated_at = now() WHERE operation_id = $1`, id)
			return &pyerrors.Error{Class: "RuntimeError", Msg: "boom"}
		})
		p.run(ctx, e.task(id, b, "consolidation", payload("consolidation", id, b)))
		if s := e.status(id); s != "cancelled" {
			t.Fatalf("a cancelled operation was resurrected: %s", s)
		}
	})

	e.sub("CancelledStatusIsFinal/task_that_cancels_itself_and_defers_ends_cancelled_and_uncounted", func(t *testing.T) {
		b := e.bank()
		id := processing(b, "retain", func(id string) map[string]any { return payload("batch_retain", id, b) })
		p := e.poller("test-worker-1", func(context.Context, *Task) error {
			e.exec(`UPDATE `+e.table+` SET status = 'cancelled', error_message = 'not run', updated_at = now() WHERE operation_id = $1`, id)
			return &Defer{At: time.Now().UTC(), Reason: "not run"}
		})
		p.run(ctx, e.task(id, b, "retain", payload("batch_retain", id, b)))
		if s := e.state(id); s.Status != "cancelled" || deref(s.ErrorMessage) != "not run" || s.Retry != 0 {
			t.Fatalf("%+v", s)
		}
	})
}

func newID() string { return ids.NewUUID().String() }
