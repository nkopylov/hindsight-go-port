//go:build integration

package worker

import (
	"context"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

const outcomeSchema = "worker_outcome_it"

// TestPollerOutcomeWrites runs the worker's terminal writes on a real row: a lost append race
// is deferred with a rising counter, a shedding store is deferred with its own counter, a
// RetryAt counts a retry, and any other error fails the row with its formatted text.
func TestPollerOutcomeWrites(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{outcomeSchema}, Configured: outcomeSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	db, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	table := fq.TableExplicit("async_operations", outcomeSchema)
	now := time.Date(2026, 3, 14, 12, 0, 0, 0, time.UTC)
	c, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(ctx, `DELETE FROM `+table); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO `+fq.TableExplicit("banks", outcomeSchema)+` (bank_id) VALUES ('b') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	var opID string
	if err := c.QueryRow(ctx, `INSERT INTO `+table+` (bank_id, operation_type, status, task_payload) VALUES ('b', 'retain', 'processing', '{}'::jsonb) RETURNING operation_id::text`).Scan(&opID); err != nil {
		t.Fatal(err)
	}
	type row struct {
		status, errMsg, md string
		retries            int
		next               *time.Time
	}
	read := func() row {
		t.Helper()
		var r row
		var e *string
		if err := c.QueryRow(ctx, `SELECT status, error_message, COALESCE(result_metadata::text, ''), retry_count, next_retry_at FROM `+table+` WHERE operation_id = $1`, opID).
			Scan(&r.status, &e, &r.md, &r.retries, &r.next); err != nil {
			t.Fatal(err)
		}
		if e != nil {
			r.errMsg = *e
		}
		return r
	}
	reset := func() {
		if _, err := c.Exec(ctx, `UPDATE `+table+` SET status = 'processing' WHERE operation_id = $1`, opID); err != nil {
			t.Fatal(err)
		}
	}
	run := func(err error) row {
		t.Helper()
		reset()
		payload := pyjson.NewOrderedMap()
		payload.Set("type", "batch_retain")
		p := &Poller{Pool: db, Clock: clock.NewFixed(now), Schema: outcomeSchema, BackpressureDefer: 120 * time.Second,
			Uniform: func(float64, float64) float64 { return 1 },
			Execute: func(context.Context, *Task) error { return err }}
		p.run(ctx, &Task{OperationID: opID, OperationType: "retain", BankID: "b", Schema: outcomeSchema, Payload: payload})
		return read()
	}

	conflict := &pipeline.ConcurrentAppendConflictError{Msg: "document moved"}
	for n := 1; n <= 2; n++ {
		r := run(conflict)
		want := now.Add(time.Duration(2<<(n-1)) * time.Second)
		if r.status != "pending" || r.next == nil || !r.next.Equal(want) || r.retries != 0 {
			t.Fatalf("append conflict %d: %+v, want pending until %s", n, r, want)
		}
		if r.md != `{"append_conflict_defers": `+string(rune('0'+n))+`}` {
			t.Fatalf("append conflict %d metadata %s", n, r.md)
		}
	}
	shed := &pyerrors.Error{Class: "RuntimeError", Msg: "write failed", Cause: &pyerrors.Error{Class: "Exception", Msg: "writes are shed"}}
	if r := run(shed); r.status != "pending" || !r.next.Equal(now.Add(120*time.Second)) ||
		r.md != `{"append_conflict_defers": 2, "store_backpressure_defers": 1}` {
		t.Fatalf("store backpressure: %+v", r)
	}
	if r := run(&RetryAt{At: now.Add(time.Minute), Msg: "ValueError: x"}); r.status != "pending" || r.retries != 1 || r.errMsg != "ValueError: x" {
		t.Fatalf("retry: %+v", r)
	}
	if r := run(&pyerrors.Error{Class: "ValueError", Msg: "bad"}); r.status != "failed" || r.errMsg != "ValueError: bad" {
		t.Fatalf("failure: %+v", r)
	}
}
