//go:build integration

package worker_test

import (
	"context"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
)

const opCancelSchema = "worker_opcancel_it"

type opCancelEnv struct {
	t      *testing.T
	e      *engine.Engine
	schema string
}

func (c *opCancelEnv) s() string {
	if c.schema == "" {
		return opCancelSchema
	}
	return c.schema
}

func (c *opCancelEnv) count(sql string, args ...any) int {
	c.t.Helper()
	conn, err := c.e.Pool.Acquire(context.Background())
	if err != nil {
		c.t.Fatal(err)
	}
	defer conn.Release()
	var n int
	if err := conn.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	return n
}

func (c *opCancelEnv) exec(sql string, args ...any) {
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

// row reads status and error_message; found is false when the row is gone.
func (c *opCancelEnv) row(table, idCol, id string) (status, errMsg *string, found bool) {
	c.t.Helper()
	conn, err := c.e.Pool.Acquire(context.Background())
	if err != nil {
		c.t.Fatal(err)
	}
	defer conn.Release()
	var n int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM `+c.s()+`.`+table+` WHERE `+idCol+` = $1`, id).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	if n == 0 || table != "async_operations" {
		return nil, nil, n > 0
	}
	if err := conn.QueryRow(context.Background(), `SELECT status, error_message FROM `+c.s()+`.async_operations WHERE operation_id = $1`, id).Scan(&status, &errMsg); err != nil {
		c.t.Fatal(err)
	}
	return status, errMsg, true
}

func (c *opCancelEnv) bank() string {
	c.t.Helper()
	id := "test-op-cancel-" + ids.NewUUID().String()[:8]
	c.exec(`INSERT INTO `+c.s()+`.banks (bank_id, name) VALUES ($1, $1) ON CONFLICT DO NOTHING`, id)
	return id
}

func (c *opCancelEnv) op(bankID, status string) string {
	c.t.Helper()
	id := ids.NewUUID().String()
	c.exec(`INSERT INTO `+c.s()+`.async_operations (operation_id, bank_id, operation_type, status)
		VALUES ($1, $2, 'consolidation', $3)`, id, bankID, status)
	return id
}

// TestOpCancellationUpstream ports the upstream cancellation tests that need no consolidation
// job: the bank delete cascade, the liveness check, and the completion and failure writes on a
// missing or cancelled row.
func TestOpCancellationUpstream(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{opCancelSchema}, Configured: opCancelSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + opCancelSchema})
	if err != nil {
		t.Fatal(err)
	}
	p, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	e := engine.New(cfg, p, apikey.None{Schema: opCancelSchema}, clock.Real{})
	env := &opCancelEnv{t: t, e: e}
	rc := &engine.RequestContext{Internal: true}
	alive := func(id string) bool { return operations.CheckOpAlive(ctx, e, id) }

	t.Run("CascadeDeleteOnBankDeletion/bank_deletion_cascades_to_async_operations", func(t *testing.T) {
		b := env.bank()
		id := env.op(b, "processing")
		if _, _, found := env.row("async_operations", "operation_id", id); !found {
			t.Fatal("op missing before the delete")
		}
		env.exec(`DELETE FROM `+opCancelSchema+`.banks WHERE bank_id = $1`, b)
		if _, _, found := env.row("async_operations", "operation_id", id); found {
			t.Fatal("async_operations row should be deleted by CASCADE")
		}
	})

	t.Run("CascadeDeleteOnBankDeletion/bank_deletion_cascades_to_webhooks", func(t *testing.T) {
		b := env.bank()
		id := ids.NewUUID().String()
		env.exec(`INSERT INTO `+opCancelSchema+`.webhooks (id, bank_id, url, event_types) VALUES ($1, $2, 'https://example.com/hook', '{}')`, id, b)
		if _, _, found := env.row("webhooks", "id", id); !found {
			t.Fatal("webhook missing before the delete")
		}
		env.exec(`DELETE FROM `+opCancelSchema+`.banks WHERE bank_id = $1`, b)
		if _, _, found := env.row("webhooks", "id", id); found {
			t.Fatal("webhooks row should be deleted by CASCADE")
		}
	})

	t.Run("CheckOpAlive/returns_true_when_op_exists", func(t *testing.T) {
		if !alive(env.op(env.bank(), "processing")) {
			t.Fatal("want alive")
		}
	})

	t.Run("CheckOpAlive/returns_false_when_op_deleted", func(t *testing.T) {
		id := env.op(env.bank(), "processing")
		env.exec(`DELETE FROM `+opCancelSchema+`.async_operations WHERE operation_id = $1`, id)
		if alive(id) {
			t.Fatal("want not alive")
		}
	})

	t.Run("CheckOpAlive/returns_false_after_bank_cascade_delete", func(t *testing.T) {
		b := env.bank()
		id := env.op(b, "processing")
		if _, err := banks.New(e).DeleteBank(ctx, rc, b, true); err != nil {
			t.Fatal(err)
		}
		if alive(id) {
			t.Fatal("want not alive")
		}
	})

	t.Run("CheckOpAlive/returns_false_when_op_cancelled", func(t *testing.T) {
		id := env.op(env.bank(), "processing")
		if !alive(id) {
			t.Fatal("want alive before the cancel")
		}
		env.exec(`UPDATE `+opCancelSchema+`.async_operations SET status = 'cancelled' WHERE operation_id = $1`, id)
		if alive(id) {
			t.Fatal("want not alive")
		}
	})

	t.Run("MarkOperationGracefulOnMissingRow/mark_completed_does_not_raise_when_row_missing", func(t *testing.T) {
		operations.MarkCompleted(ctx, e, ids.NewUUID().String())
	})

	t.Run("MarkOperationGracefulOnMissingRow/mark_failed_does_not_raise_when_row_missing", func(t *testing.T) {
		operations.MarkFailed(ctx, e, ids.NewUUID().String(), "some error", "traceback here")
	})

	t.Run("MarkOperationGracefulOnMissingRow/mark_failed_does_not_overwrite_cancelled", func(t *testing.T) {
		id := env.op(env.bank(), "cancelled")
		operations.MarkFailed(ctx, e, id, "boom", "traceback here")
		status, errMsg, _ := env.row("async_operations", "operation_id", id)
		if *status != "cancelled" || errMsg != nil {
			t.Fatalf("status %s, error_message %v", *status, errMsg)
		}
	})

	t.Run("ConsolidationCheckpoint/stops_on_a_cancelled_or_deleted_op", func(t *testing.T) {
		b := env.bank()
		id := env.op(b, "processing")
		if consolidation.Cancelled(ctx, e, b, id) || consolidation.Cancelled(ctx, e, b, "") {
			t.Fatal("a live op, or no op, must not stop the job")
		}
		env.exec(`UPDATE `+opCancelSchema+`.async_operations SET status = 'cancelled' WHERE operation_id = $1`, id)
		if !consolidation.Cancelled(ctx, e, b, id) {
			t.Fatal("a cancelled op must stop the job")
		}
		if !consolidation.Cancelled(ctx, e, b, ids.NewUUID().String()) {
			t.Fatal("a deleted op must stop the job")
		}
	})

	t.Run("MarkOperationGracefulOnMissingRow/mark_completed_does_not_overwrite_cancelled", func(t *testing.T) {
		id := env.op(env.bank(), "cancelled")
		operations.MarkCompleted(ctx, e, id)
		if status, _, _ := env.row("async_operations", "operation_id", id); *status != "cancelled" {
			t.Fatalf("status %s", *status)
		}
	})
}
