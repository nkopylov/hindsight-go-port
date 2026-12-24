//go:build integration

package worker

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
)

// blockingRun records the tasks a running poller starts and holds each until a token is released.
type blockingRun struct {
	mu      sync.Mutex
	started []*Task
	tokens  chan struct{}
}

func newBlockingRun() *blockingRun { return &blockingRun{tokens: make(chan struct{}, 100)} }

func (b *blockingRun) exec(ctx context.Context, t *Task) error {
	b.mu.Lock()
	b.started = append(b.started, t)
	b.mu.Unlock()
	select {
	case <-b.tokens:
	case <-ctx.Done():
	}
	return nil
}

func (b *blockingRun) count(opType string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, t := range b.started {
		if opType == "" || t.OperationType == opType {
			n++
		}
	}
	return n
}

func (b *blockingRun) release(n int) {
	for range n {
		b.tokens <- struct{}{}
	}
}

// waitUntil polls cond every 10 ms for up to timeout.
func waitUntil(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

// runPoller runs p until the returned stop, which shuts it down with a 2 s drain.
func runPoller(t *testing.T, p *Poller, b *blockingRun) func() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = p.Run(context.Background())
	}()
	return func() {
		b.release(100)
		p.Shutdown(2 * time.Second)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("the poller did not stop")
		}
	}
}

// TestWorkerUpstreamClaim holds the ported test_worker.py tests of claiming (batch 2): the claim
// batch, consolidation serialization, concurrent workers, the polled schema, reserved pools and
// the consolidation bank priority.
func TestWorkerUpstreamClaim(t *testing.T) {
	e := newUpEnv(t, dbtest.URL(t), "worker_upstream_claim_it", "public")
	ctx := e.ctx
	testRow := func(b string, extra map[string]any) map[string]any {
		m := map[string]any{"type": "test_task", "bank_id": b}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}

	e.sub("WorkerPoller/claim_batch_claims_pending_tasks", func(t *testing.T) {
		b := e.bank()
		for i := range 3 {
			e.insert(op{Bank: b, Payload: testRow(b, map[string]any{"index": i})})
		}
		p := e.poller("test-worker-1", nil)
		claimed := e.claim(p)
		if len(claimed) != 3 {
			t.Fatalf("claimed %d, want 3", len(claimed))
		}
		for _, task := range claimed {
			if task.OperationID == "" || task.Payload == nil || task.Schema != e.schema {
				t.Fatalf("task %+v", task)
			}
		}
		if n := e.count(`bank_id = $1 AND status = 'processing' AND worker_id = 'test-worker-1'`, b); n != 3 {
			t.Fatalf("%d rows processing for the worker, want 3", n)
		}
	})

	e.sub("WorkerPoller/claimed_task_takes_its_bank_and_operation_from_the_row", func(t *testing.T) {
		b := e.bank()
		id := e.insert(op{Bank: b, Payload: map[string]any{"type": "test_task", "bank_id": "some-other-bank",
			"operation_id": newID(), "_schema": "some_other_schema"}})
		var executed []*Task
		p := e.poller("test-worker-row", func(_ context.Context, task *Task) error {
			executed = append(executed, task)
			return nil
		})
		claimed := e.claim(p)
		if len(claimed) != 1 || claimed[0].OperationID != id {
			t.Fatalf("claimed %v", claimedIDs(claimed))
		}
		bank, _ := claimed[0].Payload.Get("bank_id")
		opID, _ := claimed[0].Payload.Get("operation_id")
		if bank != b || opID != id || claimed[0].BankID != b {
			t.Fatalf("payload bank %v operation %v", bank, opID)
		}
		p.run(ctx, claimed[0])
		if len(executed) != 1 || executed[0].BankID != b || executed[0].Schema != e.schema {
			t.Fatalf("executed %+v", executed)
		}
	})

	e.sub("WorkerPoller/claim_batch_cannot_see_rows_outside_this_files_schema", func(t *testing.T) {
		publicBank := "test-worker-public-" + newID()[:8]
		e.exec(`INSERT INTO public.banks (bank_id, name) VALUES ($1, $1) ON CONFLICT DO NOTHING`, publicBank)
		marker := newID()
		e.exec(`INSERT INTO public.async_operations (operation_id, bank_id, operation_type, status, task_payload)
			VALUES ($1, $2, 'retain', 'pending', '{"type": "test_task"}'::jsonb)`, marker, publicBank)
		defer func() {
			e.exec(`DELETE FROM public.async_operations WHERE operation_id = $1`, marker)
			e.exec(`DELETE FROM public.banks WHERE bank_id = $1`, publicBank)
		}()
		if n := e.count(`operation_id = $1`, marker); n != 0 {
			t.Fatal("a public row is visible in the worker's schema")
		}
		var inPublic int
		e.scan(`SELECT count(*) FROM public.async_operations WHERE operation_id = $1`, []any{marker}, &inPublic)
		if inPublic != 1 {
			t.Fatal("the public row was not inserted")
		}
		if claimed := e.claim(e.poller("test-worker-1", nil)); len(claimed) != 0 {
			t.Fatalf("the worker claimed rows of another schema: %v", claimedIDs(claimed))
		}
	})

	e.sub("WorkerPoller/claim_batch_respects_max_slots", func(t *testing.T) {
		b := e.bank()
		for i := range 10 {
			e.insert(op{Bank: b, Payload: testRow(b, map[string]any{"index": i})})
		}
		p := e.poller("test-worker-1", nil)
		p.MaxSlots, p.Reservations = 3, nil
		if n := len(e.claim(p)); n != 3 {
			t.Fatalf("claimed %d, want 3", n)
		}
	})

	consolidationRow := func(b, status, worker string) string {
		return e.insert(op{Bank: b, Type: "consolidation", Status: status, Worker: worker,
			Payload: map[string]any{"type": "consolidation", "bank_id": b}})
	}

	e.sub("WorkerPoller/claim_batch_skips_consolidation_when_same_bank_processing", func(t *testing.T) {
		b := e.bank()
		consolidationRow(b, "processing", "other-worker")
		pending := consolidationRow(b, "pending", "")
		other := e.bank()
		otherOp := consolidationRow(other, "pending", "")
		claimed := e.claim(e.poller("test-worker-1", nil))
		if len(claimed) != 1 || claimed[0].OperationID != otherOp || claimed[0].BankID != other {
			t.Fatalf("claimed %v, want only %s", claimedIDs(claimed), otherOp)
		}
		if s := e.state(pending); s.Status != "pending" || s.Worker != nil {
			t.Fatalf("%+v", s)
		}
	})

	e.sub("WorkerPoller/claim_batch_allows_non_consolidation_when_consolidation_processing", func(t *testing.T) {
		b := e.bank()
		consolidationRow(b, "processing", "other-worker")
		retain := e.insert(op{Bank: b, Type: "retain", Payload: map[string]any{"type": "batch_retain", "bank_id": b}})
		claimed := e.claim(e.poller("test-worker-1", nil))
		if len(claimed) != 1 || claimed[0].OperationID != retain {
			t.Fatalf("claimed %v, want %s", claimedIDs(claimed), retain)
		}
	})

	e.sub("ConcurrentWorkers/concurrent_workers_claim_different_tasks", func(t *testing.T) {
		b := e.bank()
		for i := range 10 {
			id := newID()
			e.insert(op{ID: id, Bank: b, Payload: testRow(b, map[string]any{"index": i, "operation_id": id})})
		}
		workers := []string{"worker-1", "worker-2", "worker-3"}
		pollers := make([]*Poller, len(workers))
		for i, w := range workers {
			pollers[i] = e.poller(w, nil)
		}
		var mu sync.Mutex
		var all []string
		for range 5 {
			var wg sync.WaitGroup
			for _, p := range pollers {
				wg.Go(func() {
					got, err := p.ClaimBatchInFlight(ctx, nil)
					if err != nil {
						t.Error(err)
						return
					}
					mu.Lock()
					all = append(all, claimedIDs(got)...)
					mu.Unlock()
				})
			}
			wg.Wait()
			if len(all) >= 10 {
				break
			}
		}
		unique := slices.Clone(all)
		slices.Sort(unique)
		if len(slices.Compact(unique)) != len(all) {
			t.Fatalf("a task was claimed twice: %v", all)
		}
		if len(all) != 10 {
			t.Fatalf("claimed %d, want 10", len(all))
		}
		if n := e.count(`bank_id = $1 AND worker_id IS NULL`, b); n != 0 {
			t.Fatalf("%d tasks have no worker", n)
		}
	})

	e.sub("ConcurrentWorkers/workers_do_not_claim_already_processing_tasks", func(t *testing.T) {
		b := e.bank()
		for i := range 3 {
			e.insert(op{Bank: b, Payload: testRow(b, map[string]any{"index": i})})
		}
		for i := range 2 {
			e.insert(op{Bank: b, Status: "processing", Worker: "other-worker", Payload: testRow(b, map[string]any{"index": i + 10})})
		}
		if n := len(e.claim(e.poller("new-worker", nil))); n != 3 {
			t.Fatalf("claimed %d, want 3", n)
		}
		if n := e.count(`bank_id = $1 AND worker_id = 'other-worker'`, b); n != 2 {
			t.Fatalf("%d rows still with the other worker, want 2", n)
		}
	})

	e.sub("DynamicTenantDiscovery/poller_without_tenant_extension_uses_public", func(t *testing.T) {
		b := "test-worker-" + newID()[:8]
		e.exec(`INSERT INTO public.banks (bank_id, name) VALUES ($1, $1)`, b)
		e.exec(`DELETE FROM public.async_operations`)
		defer func() {
			e.exec(`DELETE FROM public.async_operations WHERE bank_id = $1`, b)
			e.exec(`DELETE FROM public.banks WHERE bank_id = $1`, b)
		}()
		for i := range 3 {
			e.exec(`INSERT INTO public.async_operations (bank_id, operation_type, status, task_payload)
				VALUES ($1, 'test', 'pending', $2::jsonb)`, b, *jsonText(t, testRow(b, map[string]any{"index": i})))
		}
		p := e.poller("test-worker-1", nil)
		p.Schema = ""
		claimed := e.claim(p)
		if len(claimed) != 3 {
			t.Fatalf("claimed %d, want 3", len(claimed))
		}
		for _, task := range claimed {
			if task.Schema != "" {
				t.Fatalf("schema %q, want the default", task.Schema)
			}
		}
	})

	e.sub("DynamicTenantDiscovery/poller_with_custom_schema", func(t *testing.T) {
		const custom = "test_custom_schema"
		e.exec(`CREATE SCHEMA IF NOT EXISTS "` + custom + `"`)
		defer e.exec(`DROP SCHEMA IF EXISTS "` + custom + `" CASCADE`)
		e.exec(`CREATE TABLE "` + custom + `".async_operations (LIKE public.async_operations INCLUDING ALL)`)
		b := "test-worker-" + newID()[:8]
		var want []string
		for i := range 3 {
			id := newID()
			want = append(want, id)
			e.exec(`INSERT INTO "`+custom+`".async_operations (operation_id, bank_id, operation_type, status, task_payload)
				VALUES ($1, $2, 'test', 'pending', $3::jsonb)`, id, b, *jsonText(t, testRow(b, map[string]any{"index": i})))
		}
		p := e.poller("test-worker-custom-schema", nil)
		p.Schema = custom
		got := claimedIDs(e.claim(p))
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("claimed %v, want %v", got, want)
		}
		var n int
		e.scan(`SELECT count(*) FROM "`+custom+`".async_operations WHERE status = 'processing' AND worker_id = 'test-worker-custom-schema'`, nil, &n)
		if n != 3 {
			t.Fatalf("%d rows processing in the custom schema", n)
		}
	})

	retainRows := func(b string, n int) {
		for range n {
			id := newID()
			e.insert(op{ID: id, Bank: b, Type: "retain", Payload: map[string]any{"type": "test", "operation_type": "retain", "operation_id": id, "bank_id": b}})
		}
	}

	e.sub("worker_fire_and_forget_nonblocking", func(t *testing.T) {
		b := e.bank()
		run := newBlockingRun()
		p := e.poller("test-worker", run.exec)
		retainRows(b, 2)
		stop := runPoller(t, p, run)
		defer stop()
		if !waitUntil(2*time.Second, func() bool { return run.count("") >= 2 }) {
			t.Fatalf("%d tasks started, want 2", run.count(""))
		}
		retainRows(b, 2)
		if !waitUntil(2*time.Second, func() bool { return run.count("") >= 4 }) {
			t.Fatalf("%d tasks started, want 4: the worker waited for the first batch", run.count(""))
		}
		p.mu.Lock()
		inFlight := p.inFlight
		p.mu.Unlock()
		if inFlight < 4 {
			t.Fatalf("in flight %d", inFlight)
		}
	})

	e.sub("worker_slot_limits_enforced", func(t *testing.T) {
		b := e.bank()
		run := newBlockingRun()
		p := e.poller("test-worker", run.exec)
		p.MaxSlots, p.Reservations = 3, nil
		retainRows(b, 10)
		stop := runPoller(t, p, run)
		defer stop()
		if !waitUntil(2*time.Second, func() bool { return run.count("") >= 3 }) {
			t.Fatalf("%d started", run.count(""))
		}
		time.Sleep(300 * time.Millisecond)
		if n := run.count(""); n != 3 {
			t.Fatalf("the worker exceeded its 3 slots: %d started", n)
		}
		for released := 0; released < 10 && run.count("") < 10; released += 3 {
			run.release(3)
			want := min(released+6, 10)
			waitUntil(2*time.Second, func() bool { return run.count("") >= want })
			if n := run.count(""); n > want {
				t.Fatalf("%d started after %d released", n, released+3)
			}
		}
		if n := run.count(""); n != 10 {
			t.Fatalf("%d started, want 10", n)
		}
	})

	e.sub("consolidation_slots_reserved_when_retain_saturates", func(t *testing.T) {
		b := e.bank()
		run := newBlockingRun()
		p := e.poller("test-worker-consolidation-reservation", run.exec)
		p.MaxSlots = 5
		retainRows(b, 10)
		c := newID()
		e.insert(op{ID: c, Bank: b, Type: "consolidation", Payload: map[string]any{"type": "test", "operation_id": c, "bank_id": b}})
		stop := runPoller(t, p, run)
		defer stop()
		waitUntil(2*time.Second, func() bool { return run.count("") >= 4 })
		time.Sleep(200 * time.Millisecond)
		if r, k := run.count("retain"), run.count("consolidation"); r != 3 || k != 1 {
			t.Fatalf("retain %d (want 3), consolidation %d (want 1)", r, k)
		}
		p.mu.Lock()
		inFlight := p.byType["consolidation"]
		p.mu.Unlock()
		if inFlight < 1 {
			t.Fatal("the consolidation is not counted under its type")
		}
	})

	e.sub("per_operation_slot_reservations", func(t *testing.T) {
		b := e.bank()
		run := newBlockingRun()
		p := e.poller("test-worker-per-op-slots", run.exec)
		p.MaxSlots = 8
		p.Reservations = []queue.Reservation{{Type: "consolidation", Limit: 2}, {Type: "retain", Limit: 3}}
		retainRows(b, 10)
		for range 2 {
			cb := e.bank()
			c := newID()
			e.insert(op{ID: c, Bank: cb, Type: "consolidation", Payload: map[string]any{"type": "test", "operation_id": c, "bank_id": cb}})
		}
		stop := runPoller(t, p, run)
		defer stop()
		waitUntil(2*time.Second, func() bool { return run.count("") >= 8 })
		time.Sleep(200 * time.Millisecond)
		if r, k := run.count("retain"), run.count("consolidation"); r != 6 || k != 2 {
			t.Fatalf("retain %d (want 6), consolidation %d (want 2)", r, k)
		}
	})

	e.sub("shared_pool_usable_by_reserved_types", func(t *testing.T) {
		b := e.bank()
		run := newBlockingRun()
		p := e.poller("test-worker-shared-overflow", run.exec)
		p.MaxSlots = 5
		p.Reservations = []queue.Reservation{{Type: "retain", Limit: 2}}
		retainRows(b, 10)
		stop := runPoller(t, p, run)
		defer stop()
		waitUntil(2*time.Second, func() bool { return run.count("") >= 5 })
		time.Sleep(200 * time.Millisecond)
		if n := run.count("retain"); n != 5 {
			t.Fatalf("retain %d, want 2 reserved + 3 shared = 5", n)
		}
	})

	e.sub("ClaimBatchRotation/max_slots_greater_than_one_backfills_when_only_one_tenant_has_work", func(t *testing.T) {
		b := e.bank()
		for range 10 {
			e.insert(op{Bank: b, Payload: testRow(b, nil)})
		}
		p := e.poller("test-rotation", nil)
		p.MaxSlots, p.Reservations = 3, nil
		c, err := e.db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		before := p.claimForSchema(ctx, c.Conn, p.Schema, nil, 1)
		after := p.claimForSchema(ctx, c.Conn, p.Schema, nil, 2)
		c.Release()
		if len(before) != 1 || len(after) != 2 {
			t.Fatalf("passes claimed %d then %d", len(before), len(after))
		}
		e.exec(`UPDATE ` + e.table + ` SET status = 'pending', worker_id = NULL, claimed_at = NULL`)
		if n := len(e.claim(p)); n != 3 {
			t.Fatalf("one claim cycle took %d, want 1 + 2 backfilled = 3", n)
		}
	})

	e.sub("ClaimBatchRotation/scan_finds_schemas_with_pending_work", func(t *testing.T) {
		b := e.bank()
		e.insert(op{Bank: b, Payload: map[string]any{"type": "test", "bank_id": b}})
		p := e.poller("test-scan", nil)
		c, err := e.db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		active, err := p.scanActive(ctx, c.Conn, p.schemas())
		if err != nil || !active[p.Schema] {
			t.Fatalf("the scan missed the schema with pending work: %v %v", active, err)
		}
	})

	routine := func(body string) func() {
		e.exec(`CREATE OR REPLACE FUNCTION public.schemas_with_pending_work() RETURNS SETOF text AS $$ ` + body + ` $$ LANGUAGE plpgsql STABLE`)
		return func() { e.exec(`DROP FUNCTION IF EXISTS public.schemas_with_pending_work()`) }
	}

	e.sub("ClaimBatchRotation/scan_uses_optional_routine_when_installed", func(t *testing.T) {
		defer routine(`BEGIN RETURN; END`)()
		b := e.bank()
		e.insert(op{Bank: b, Payload: map[string]any{"type": "test", "bank_id": b}})
		p := e.poller("test-routine", nil)
		c, err := e.db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		active, err := p.scanActive(ctx, c.Conn, p.schemas())
		if err != nil {
			t.Fatal(err)
		}
		if len(active) > 0 {
			t.Fatal("the scan ran the EXISTS fallback instead of the installed routine, which reports no schema")
		}
		if p.routine == nil || !*p.routine {
			t.Fatal("the routine probe result is not cached")
		}
	})

	e.sub("ClaimBatchRotation/scan_normalizes_public_from_optional_routine", func(t *testing.T) {
		defer routine(`BEGIN RETURN QUERY SELECT 'public'::text; END`)()
		p := e.poller("test-routine-public", nil)
		p.Schema = ""
		c, err := e.db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		if active, err := p.scanActive(ctx, c.Conn, p.schemas()); err != nil || !active[p.Schema] {
			t.Fatalf("public was not matched to the default schema: %v %v", active, err)
		}
	})

	e.sub("ClaimBatchRotation/claim_batch_only_queries_active_schemas", func(t *testing.T) {
		tracer := &beginCounter{}
		traced, err := pool.Open(ctx, pool.Options{URL: e.url, MinSize: 1, MaxSize: 2, Tracer: tracer})
		if err != nil {
			t.Fatal(err)
		}
		defer traced.Close()
		p := e.poller("test-pipeline", nil)
		p.Pool = traced
		if got := e.claim(p); len(got) != 0 || tracer.count() != 0 {
			t.Fatalf("an idle schema was claimed from: %d claimed, %d transactions", len(got), tracer.count())
		}
		b := e.bank()
		e.insert(op{Bank: b, Payload: map[string]any{"type": "test", "bank_id": b}})
		if got := e.claim(p); len(got) != 1 || tracer.count() == 0 {
			t.Fatalf("claimed %d in %d transactions, want 1", len(got), tracer.count())
		}
	})

	priorityRow := func(b string, createdAgo int) string {
		return e.insert(op{Bank: b, Type: "consolidation", CreatedAgo: createdAgo, Payload: map[string]any{"type": "consolidation", "bank_id": b}})
	}
	priority := config.BankPriority{{Pattern: "test-worker-shadow-*", Priority: 10}, {Pattern: "*", Priority: 1}}
	namedBank := func(prefix string) string {
		id := prefix + newID()[:8]
		e.ensureBank(id)
		return id
	}

	e.sub("ConsolidationBankPriority/high_priority_bank_claimed_first", func(t *testing.T) {
		high, low := namedBank("test-worker-shadow-"), namedBank("test-worker-other-")
		priorityRow(low, 10)
		highOp := priorityRow(high, 0)
		p := e.poller("test-worker-priority-1", nil)
		p.MaxSlots, p.Reservations, p.Priority = 1, []queue.Reservation{{Type: "consolidation", Limit: 1}}, priority
		claimed := e.claim(p)
		if len(claimed) != 1 || claimed[0].OperationID != highOp || claimed[0].BankID != high {
			t.Fatalf("claimed %v, want %s", claimedIDs(claimed), highOp)
		}
	})

	e.sub("ConsolidationBankPriority/wildcard_pattern_matching", func(t *testing.T) {
		meetings, people, normal := namedBank("test-worker-shadow-meetings-"), namedBank("test-worker-shadow-people-"), namedBank("test-worker-normal-")
		priorityRow(normal, 20)
		priorityRow(meetings, 10)
		priorityRow(people, 9)
		p := e.poller("test-worker-priority-2", nil)
		p.MaxSlots, p.Reservations, p.Priority = 3, []queue.Reservation{{Type: "consolidation", Limit: 3}}, priority
		claimed := e.claim(p)
		if len(claimed) != 3 {
			t.Fatalf("claimed %d, want 3", len(claimed))
		}
		first := []string{claimed[0].BankID, claimed[1].BankID}
		slices.Sort(first)
		want := []string{meetings, people}
		slices.Sort(want)
		if !slices.Equal(first, want) || claimed[2].BankID != normal {
			t.Fatalf("claim order %v %s", first, claimed[2].BankID)
		}
	})

	e.sub("ConsolidationBankPriority/catch_all_default_priority", func(t *testing.T) {
		b := namedBank("test-worker-unlisted-")
		id := priorityRow(b, 0)
		p := e.poller("test-worker-priority-3", nil)
		p.Priority = config.BankPriority{{Pattern: "some-other-bank", Priority: 10}}
		claimed := e.claim(p)
		if len(claimed) != 1 || claimed[0].OperationID != id {
			t.Fatalf("claimed %v, want %s", claimedIDs(claimed), id)
		}
	})

	e.sub("ConsolidationBankPriority/unset_priority_preserves_created_at_order", func(t *testing.T) {
		old, newer := namedBank("test-worker-old-"), namedBank("test-worker-new-")
		oldOp := priorityRow(old, 10)
		priorityRow(newer, 0)
		p := e.poller("test-worker-priority-4", nil)
		p.MaxSlots, p.Reservations = 1, []queue.Reservation{{Type: "consolidation", Limit: 1}}
		claimed := e.claim(p)
		if len(claimed) != 1 || claimed[0].OperationID != oldOp {
			t.Fatalf("claimed %v, want %s", claimedIDs(claimed), oldOp)
		}
	})

	e.sub("ConsolidationBankPriority/priority_respects_bank_serialization", func(t *testing.T) {
		high, low := namedBank("test-worker-shadow-ser-"), namedBank("test-worker-other-ser-")
		e.insert(op{Bank: high, Type: "consolidation", Status: "processing", Worker: "other-worker", Payload: map[string]any{"type": "consolidation", "bank_id": high}})
		highPending := priorityRow(high, 0)
		lowOp := priorityRow(low, 0)
		p := e.poller("test-worker-priority-5", nil)
		p.Priority = priority
		claimed := e.claim(p)
		if len(claimed) != 1 || claimed[0].OperationID != lowOp || claimed[0].BankID != low {
			t.Fatalf("claimed %v, want %s", claimedIDs(claimed), lowOp)
		}
		if s := e.status(highPending); s != "pending" {
			t.Fatalf("the busy bank's consolidation is %s", s)
		}
	})
}
