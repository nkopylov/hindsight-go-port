//go:build integration

package worker

import (
	"context"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const precheckSchema = "worker_precheck_it"

// TestExecutePreCheck: a task whose operation was cancelled or deleted after the claim is skipped
// without running; a failed status read is logged and the task runs.
func TestExecutePreCheck(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{precheckSchema}, Configured: precheckSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	db, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + precheckSchema})
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, db, apikey.None{Schema: precheckSchema}, clock.Real{})
	x := &Executor{Engine: e, Banks: banks.New(e)}
	table := fq.TableExplicit("async_operations", precheckSchema)
	c, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(ctx, `INSERT INTO `+fq.TableExplicit("banks", precheckSchema)+` (bank_id) VALUES ('b') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	task := func(opID string) *Task {
		p := pyjson.NewOrderedMap()
		p.Set("type", "batch_retain")
		p.Set("operation_id", opID)
		return &Task{OperationID: opID, OperationType: "retain", Schema: precheckSchema, Payload: p}
	}
	status := func(opID string) string {
		t.Helper()
		var s string
		if err := c.QueryRow(ctx, `SELECT status FROM `+table+` WHERE operation_id = $1`, opID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	cancelled := ids.NewUUID().String()
	if _, err := c.Exec(ctx, `INSERT INTO `+table+` (operation_id, bank_id, operation_type, status, task_payload) VALUES ($1, 'b', 'retain', 'cancelled', '{}'::jsonb)`, cancelled); err != nil {
		t.Fatal(err)
	}
	if err := x.Execute(ctx, task(cancelled)); err != nil {
		t.Fatalf("cancelled operation ran: %v", err)
	}
	if s := status(cancelled); s != "cancelled" {
		t.Fatalf("cancelled operation is now %s", s)
	}

	if err := x.Execute(ctx, task(ids.NewUUID().String())); err != nil {
		t.Fatalf("deleted operation ran: %v", err)
	}

	// Without a bank_id the retain fails at once, which shows it ran.
	if err := x.Execute(ctx, task("not-a-uuid")); err == nil {
		t.Fatal("a task whose status read failed was skipped, want it run")
	}
}
