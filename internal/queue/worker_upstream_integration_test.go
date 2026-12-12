//go:build integration

package queue

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	idgen "github.com/nkopylov/hindsight-go-port/internal/ids"
)

const workerUpstreamSchema = "queue_worker_upstream_it"

type txCounter struct {
	mu     sync.Mutex
	begins int
}

func (c *txCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.EqualFold(strings.TrimSpace(d.SQL), "begin") {
		c.mu.Lock()
		c.begins++
		c.mu.Unlock()
	}
	return ctx
}

func (c *txCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *txCounter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.begins
}

// TestWorkerUpstreamQueue holds the ported test_worker.py tests whose code is in this package:
// the batch-parent recovery candidates, terminal operation pruning and the completion write.
func TestWorkerUpstreamQueue(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{"public", workerUpstreamSchema}, Configured: workerUpstreamSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	tracer := &txCounter{}
	db, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 2, MaxSize: 10, Tracer: tracer})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	table := fq.TableExplicit("async_operations", workerUpstreamSchema)
	exec := func(t *testing.T, q string, args ...any) {
		t.Helper()
		c, err := db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		if _, err := c.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	scan := func(t *testing.T, q string, args []any, dest ...any) {
		t.Helper()
		c, err := db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		if err := c.QueryRow(ctx, q, args...).Scan(dest...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	status := func(t *testing.T, id string) string {
		t.Helper()
		var s string
		scan(t, `SELECT status FROM `+table+` WHERE operation_id = $1`, []any{id}, &s)
		return s
	}
	exists := func(t *testing.T, id string) bool {
		t.Helper()
		var n int
		scan(t, `SELECT count(*) FROM `+table+` WHERE operation_id = $1`, []any{id}, &n)
		return n == 1
	}
	bank := func(t *testing.T) string {
		t.Helper()
		id := "test-worker-" + idgen.NewUUID().String()[:8]
		exec(t, `INSERT INTO `+fq.TableExplicit("banks", workerUpstreamSchema)+` (bank_id, name) VALUES ($1, $1)`, id)
		return id
	}
	parent := func(t *testing.T, b string) string {
		t.Helper()
		id := idgen.NewUUID().String()
		exec(t, `INSERT INTO `+table+` (operation_id, bank_id, operation_type, status) VALUES ($1, $2, 'batch_retain', 'pending')`, id, b)
		return id
	}
	child := func(t *testing.T, b, childStatus string, metadata any) string {
		t.Helper()
		md, err := json.Marshal(metadata)
		if err != nil {
			t.Fatal(err)
		}
		id := idgen.NewUUID().String()
		exec(t, `INSERT INTO `+table+` (operation_id, bank_id, operation_type, status, task_payload, result_metadata)
			VALUES ($1, $2, 'retain', $3, '{}'::jsonb, $4::jsonb)`, id, b, childStatus, string(md))
		return id
	}
	reconcile := func(t *testing.T, tbl string) int {
		t.Helper()
		n, err := ReconcileOrphanedParents(ctx, db, tbl)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	// holdParent locks the parent row until the returned release, so a reconcile that found it
	// stops at its per-parent recheck.
	holdParent := func(t *testing.T, id string) func() {
		t.Helper()
		c, err := db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := c.Raw().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT 1 FROM `+table+` WHERE operation_id = $1 FOR UPDATE`, id); err != nil {
			t.Fatal(err)
		}
		return func() {
			_ = tx.Rollback(ctx)
			c.Release()
		}
	}
	lockWaiters := func(t *testing.T, n int) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			var waiting int
			scan(t, `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE '%FOR UPDATE%'`, nil, &waiting)
			if waiting >= n {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d sessions waiting on the parent lock, want %d", waiting, n)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	reset := func(t *testing.T) {
		t.Helper()
		exec(t, `DELETE FROM `+table)
	}

	for _, childStatus := range []string{"pending", "processing", "cancelled"} {
		t.Run("BatchParentRecoveryCandidates/unfinished_children_do_not_open_parent_transactions/"+childStatus, func(t *testing.T) {
			reset(t)
			b := bank(t)
			p := parent(t, b)
			child(t, b, childStatus, map[string]any{"parent_operation_id": p})
			var before, after string
			scan(t, `SELECT row_to_json(o)::text FROM `+table+` o WHERE operation_id = $1`, []any{p}, &before)
			begins := tracer.count()
			if n := reconcile(t, table); n != 0 {
				t.Fatalf("reconciled %d", n)
			}
			if d := tracer.count() - begins; d != 0 {
				t.Fatalf("discovery opened %d per-parent transactions", d)
			}
			scan(t, `SELECT row_to_json(o)::text FROM `+table+` o WHERE operation_id = $1`, []any{p}, &after)
			if after != before {
				t.Fatalf("the parent changed:\n%s\n%s", before, after)
			}
		})
	}

	for _, relation := range []string{"canonical", "uppercase", "array", "array-object", "root-array", "null", "number", "object", "missing"} {
		t.Run("BatchParentRecoveryCandidates/discovery_preserves_exact_json_relation/"+relation, func(t *testing.T) {
			reset(t)
			b := bank(t)
			id := "a" + idgen.NewUUID().String()[1:]
			exec(t, `INSERT INTO `+table+` (operation_id, bank_id, operation_type, status) VALUES ($1, $2, 'batch_retain', 'pending')`, id, b)
			values := map[string]any{
				"canonical": id, "uppercase": strings.ToUpper(id), "array": []any{id},
				"array-object": []any{map[string]any{"parent_operation_id": id}}, "null": nil, "number": 123,
				"object": map[string]any{"id": id},
			}
			var md any
			switch relation {
			case "root-array":
				md = []any{map[string]any{"parent_operation_id": id}}
			case "missing":
				md = map[string]any{}
			default:
				md = map[string]any{"parent_operation_id": values[relation]}
			}
			child(t, b, "pending", md)
			filter, _ := json.Marshal(map[string]any{"parent_operation_id": id})
			var siblings int
			scan(t, `SELECT count(*) FROM `+table+` WHERE bank_id = $1 AND result_metadata @> $2::jsonb`, []any{b, string(filter)}, &siblings)
			want, wantStatus := 1, "failed"
			if siblings > 0 {
				want, wantStatus = 0, "pending"
			}
			if n := reconcile(t, table); n != want {
				t.Fatalf("reconciled %d, want %d (siblings %d)", n, want, siblings)
			}
			if s := status(t, id); s != wantStatus {
				t.Fatalf("parent %s, want %s", s, wantStatus)
			}
		})
	}

	t.Run("BatchParentRecoveryCandidates/other_bank_child_does_not_hide_orphan", func(t *testing.T) {
		reset(t)
		b, other := bank(t), bank(t)
		p := parent(t, b)
		c := child(t, other, "pending", map[string]any{"parent_operation_id": p})
		if n := reconcile(t, table); n != 1 {
			t.Fatalf("reconciled %d, want 1", n)
		}
		if s := status(t, c); s != "pending" {
			t.Fatalf("the other bank's child is %s", s)
		}
	})

	t.Run("BatchParentRecoveryCandidates/candidate_recheck_sees_retried_child", func(t *testing.T) {
		reset(t)
		b := bank(t)
		p := parent(t, b)
		c := child(t, b, "failed", map[string]any{"parent_operation_id": p})
		release := holdParent(t, p)
		done := make(chan int, 1)
		go func() {
			n, err := ReconcileOrphanedParents(ctx, db, table)
			if err != nil {
				t.Error(err)
			}
			done <- n
		}()
		lockWaiters(t, 1)
		exec(t, `UPDATE `+table+` SET status = 'pending' WHERE operation_id = $1`, c)
		release()
		if n := <-done; n != 0 {
			t.Fatalf("reconciled %d, want 0", n)
		}
		if s := status(t, p); s != "pending" {
			t.Fatalf("parent %s, want pending", s)
		}
	})

	t.Run("BatchParentRecoveryCandidates/child_finishing_after_snapshot_is_recovered_next_pass", func(t *testing.T) {
		reset(t)
		b := bank(t)
		p := parent(t, b)
		c := child(t, b, "pending", map[string]any{"parent_operation_id": p})
		if n := reconcile(t, table); n != 0 {
			t.Fatalf("first pass reconciled %d", n)
		}
		exec(t, `UPDATE `+table+` SET status = 'completed' WHERE operation_id = $1`, c)
		if n := reconcile(t, table); n != 1 {
			t.Fatalf("second pass reconciled %d, want 1", n)
		}
		if s := status(t, p); s != "completed" {
			t.Fatalf("parent %s", s)
		}
	})

	t.Run("BatchParentRecoveryCandidates/competing_recovery_workers_repair_parent_once", func(t *testing.T) {
		reset(t)
		p := parent(t, bank(t))
		release := holdParent(t, p)
		repairs := make(chan int, 2)
		for range 2 {
			go func() {
				n, err := ReconcileOrphanedParents(ctx, db, table)
				if err != nil {
					t.Error(err)
				}
				repairs <- n
			}()
		}
		lockWaiters(t, 2)
		release()
		if a, b := <-repairs, <-repairs; a+b != 1 || a*b != 0 {
			t.Fatalf("repairs %d and %d, want 0 and 1", a, b)
		}
	})

	t.Run("BatchParentRecoveryCandidates/discovery_and_recheck_use_supplied_tenant_schema", func(t *testing.T) {
		reset(t)
		tenant := "recovery_" + idgen.NewUUID().String()[:8]
		b := "test-worker-" + idgen.NewUUID().String()[:8]
		exec(t, `INSERT INTO public.banks (bank_id, name) VALUES ($1, $1)`, b)
		defer exec(t, `DELETE FROM public.banks WHERE bank_id = $1`, b)
		exec(t, `CREATE SCHEMA "`+tenant+`"`)
		defer exec(t, `DROP SCHEMA "`+tenant+`" CASCADE`)
		exec(t, `CREATE TABLE "`+tenant+`".async_operations (LIKE public.async_operations INCLUDING ALL)`)
		p := idgen.NewUUID().String()
		exec(t, `INSERT INTO "`+tenant+`".async_operations (operation_id, bank_id, operation_type, status) VALUES ($1, $2, 'batch_retain', 'pending')`, p, b)
		exec(t, `INSERT INTO public.async_operations (bank_id, operation_type, status, task_payload, result_metadata)
			VALUES ($1, 'retain', 'pending', '{}'::jsonb, $2::jsonb)`, b, `{"parent_operation_id": "`+p+`"}`)
		defer exec(t, `DELETE FROM public.async_operations WHERE bank_id = $1`, b)
		if n := reconcile(t, fq.TableExplicit("async_operations", tenant)); n != 1 {
			t.Fatalf("reconciled %d, want 1", n)
		}
		var s string
		scan(t, `SELECT status FROM "`+tenant+`".async_operations WHERE operation_id = $1`, []any{p}, &s)
		if s != "failed" {
			t.Fatalf("tenant parent %s", s)
		}
	})

	cutoff := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	insertAged := func(t *testing.T, id, b, st string, updated time.Time, marker string) {
		t.Helper()
		exec(t, `INSERT INTO `+table+` (operation_id, bank_id, operation_type, status, task_payload, result_metadata, created_at, updated_at)
			VALUES ($1, $2, 'retain', $3, $4::jsonb, $5::jsonb, $6, $6)`, id, b, st,
			`{"marker": "`+marker+`", "contents": ["payload must survive until expiry"]}`,
			`{"marker": "`+marker+`", "debug": "metadata must share the same TTL"}`, updated)
	}
	prune := func(t *testing.T, batch int) int {
		t.Helper()
		var n int
		if err := db.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
			var err error
			n, err = PruneTerminalOperations(ctx, c, table, cutoff, batch)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	day := 24 * time.Hour

	t.Run("TerminalOperationRetention/prune_terminal_operations_is_bounded_oldest_first_and_preserves_live_rows", func(t *testing.T) {
		reset(t)
		b := bank(t)
		prefix := "0000aaaa-0000-4000-8000-00000000000"
		id := func(n string) string { return prefix + n }
		rows := []struct {
			id, status string
			updated    time.Time
			marker     string
		}{
			{id("1"), "completed", cutoff.Add(-4 * day), "expired-completed"},
			{id("2"), "failed", cutoff.Add(-3 * day), "expired-failed"},
			{id("3"), "cancelled", cutoff.Add(-3 * day), "expired-cancelled"},
			{id("4"), "completed", cutoff.Add(-2 * day), "expired-newer"},
			{id("5"), "failed", cutoff.Add(day), "fresh-failed"},
			{id("6"), "cancelled", cutoff.Add(day), "fresh-cancelled"},
			{id("7"), "pending", cutoff.Add(-10 * day), "old-pending"},
			{id("8"), "processing", cutoff.Add(-10 * day), "old-processing"},
		}
		for _, r := range rows {
			insertAged(t, r.id, b, r.status, r.updated, r.marker)
		}
		if n := prune(t, 2); n != 2 {
			t.Fatalf("first batch deleted %d", n)
		}
		if exists(t, id("1")) || exists(t, id("2")) || !exists(t, id("3")) || !exists(t, id("4")) {
			t.Fatal("the first batch did not take the two oldest")
		}
		if n := prune(t, 100); n != 2 {
			t.Fatalf("second batch deleted %d", n)
		}
		var left string
		scan(t, `SELECT string_agg(status || '/' || (task_payload->>'marker') || '/' || (result_metadata->>'marker'), ',' ORDER BY operation_id)
			FROM `+table+` WHERE bank_id = $1`, []any{b}, &left)
		if want := "failed/fresh-failed/fresh-failed,cancelled/fresh-cancelled/fresh-cancelled,pending/old-pending/old-pending,processing/old-processing/old-processing"; left != want {
			t.Fatalf("left %s", left)
		}
	})

	t.Run("TerminalOperationRetention/concurrent_pruning_is_safe_and_idempotent", func(t *testing.T) {
		reset(t)
		b := bank(t)
		for i := range 25 {
			insertAged(t, idgen.NewUUID().String(), b, []string{"completed", "failed", "cancelled"}[i%3], cutoff.Add(-time.Duration(25-i)*time.Minute), "expired")
		}
		both := func() int {
			counts := make(chan int, 2)
			for range 2 {
				go func() { counts <- prune(t, 10) }()
			}
			return <-counts + <-counts
		}
		count := func() int {
			var n int
			scan(t, `SELECT count(*) FROM `+table+` WHERE bank_id = $1`, []any{b}, &n)
			return n
		}
		if n := both(); n != 20 || count() != 5 {
			t.Fatalf("first round deleted %d, %d left", n, count())
		}
		if n := both(); n != 5 || count() != 0 {
			t.Fatalf("second round deleted %d, %d left", n, count())
		}
		if n := prune(t, 10); n != 0 {
			t.Fatalf("an empty prune deleted %d", n)
		}
	})

	t.Run("TerminalOperationRetention/pruning_cancelled_child_cancels_parent_before_deletion_and_releases_siblings_later", func(t *testing.T) {
		reset(t)
		b := bank(t)
		p := idgen.NewUUID().String()
		exec(t, `INSERT INTO `+table+` (operation_id, bank_id, operation_type, status, result_metadata, created_at, updated_at)
			VALUES ($1, $2, 'batch_retain', 'pending', '{}'::jsonb, $3, $3)`, p, b, cutoff.Add(-5*day))
		kids := map[string]string{}
		for _, st := range []string{"failed", "completed", "cancelled"} {
			id := idgen.NewUUID().String()
			kids[st] = id
			exec(t, `INSERT INTO `+table+` (operation_id, bank_id, operation_type, status, task_payload, result_metadata, created_at, updated_at)
				VALUES ($1, $2, 'retain', $3, '{}'::jsonb, $4::jsonb, $5, $5)`, id, b, st, `{"parent_operation_id": "`+p+`"}`, cutoff.Add(-4*day))
		}
		standalone := idgen.NewUUID().String()
		insertAged(t, standalone, b, "completed", cutoff.Add(-3*day), "standalone")
		var started time.Time
		scan(t, `SELECT now()`, nil, &started)
		if n := prune(t, 100); n != 2 {
			t.Fatalf("deleted %d, want 2", n)
		}
		var st, msg string
		var updated, completed time.Time
		scan(t, `SELECT status, updated_at, completed_at, error_message FROM `+table+` WHERE operation_id = $1`, []any{p}, &st, &updated, &completed, &msg)
		if st != "cancelled" || updated.Before(started) || completed.Before(started) || msg != "Cancelled because a child operation was cancelled" {
			t.Fatalf("parent %s %s %s %q", st, updated, completed, msg)
		}
		if !exists(t, kids["failed"]) || !exists(t, kids["completed"]) || exists(t, kids["cancelled"]) || exists(t, standalone) {
			t.Fatal("the first prune deleted the wrong rows")
		}
		exec(t, `UPDATE `+table+` SET updated_at = $2 WHERE operation_id = $1`, p, cutoff.Add(-day))
		if n := prune(t, 100); n != 1 || exists(t, p) || !exists(t, kids["failed"]) || !exists(t, kids["completed"]) {
			t.Fatalf("second prune deleted %d", n)
		}
		if n := prune(t, 100); n != 2 || exists(t, kids["failed"]) || exists(t, kids["completed"]) {
			t.Fatalf("third prune deleted %d", n)
		}
	})

	markCompleted := func(t *testing.T, id string) {
		t.Helper()
		if err := MarkCompleted(ctx, db, table, id); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("WorkerMarkCompleted/mark_completed_updates_only_processing_rows_and_updates_parent", func(t *testing.T) {
		reset(t)
		b := bank(t)
		p := parent(t, b)
		c := child(t, b, "processing", map[string]any{"parent_operation_id": p})
		markCompleted(t, c)
		if s := status(t, c); s != "completed" {
			t.Fatalf("child %s", s)
		}
		if s := status(t, p); s != "completed" {
			t.Fatalf("the parent was not rolled up: %s", s)
		}
	})

	t.Run("WorkerMarkCompleted/mark_completed_does_not_overwrite_terminal_rows", func(t *testing.T) {
		reset(t)
		b := bank(t)
		p := parent(t, b)
		c := child(t, b, "failed", map[string]any{"parent_operation_id": p})
		markCompleted(t, c)
		if s := status(t, c); s != "failed" {
			t.Fatalf("a terminal row was overwritten: %s", s)
		}
		if s := status(t, p); s != "pending" {
			t.Fatalf("the parent was updated without a completed child: %s", s)
		}
	})
}
