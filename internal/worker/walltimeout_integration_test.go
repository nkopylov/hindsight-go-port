//go:build integration

package worker

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const wallSchema = "worker_walltimeout_it"

// TestWallTimeoutNotifications fails tasks through the poller with a wall timeout: a consolidation
// queues its failed consolidation.completed delivery, a refresh stamps the model (unless the ceiling
// hit a backoff), adds a failure history row trimmed to the cap and queues its failed
// mental_model.refreshed delivery, and a retain notifies nothing.
func TestWallTimeoutNotifications(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{wallSchema}, Configured: wallSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	db, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + wallSchema, "HINDSIGHT_API_MENTAL_MODEL_HISTORY_MAX_ENTRIES=2"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 14, 12, 0, 0, 0, time.UTC)
	x := &Executor{Engine: engine.New(cfg, db, apikey.None{Schema: wallSchema}, clock.NewFixed(now))}
	table := func(name string) string { return fq.TableExplicit(name, wallSchema) }
	c, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := c.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"async_operations", "mental_model_history", "mental_models", "webhooks"} {
		exec(`DELETE FROM ` + table(name))
	}
	exec(`INSERT INTO ` + table("banks") + ` (bank_id) VALUES ('b') ON CONFLICT DO NOTHING`)
	exec(`INSERT INTO ` + table("webhooks") + ` (bank_id, url, event_types) VALUES ('b', 'http://127.0.0.1:9/hook', ARRAY['consolidation.completed', 'mental_model.refreshed'])`)
	exec(`INSERT INTO ` + table("mental_models") + ` (id, bank_id, name, source_query, content) VALUES ('mm-1', 'b', 'Model', 'q', '')`)

	run := func(taskType, stage string) string {
		t.Helper()
		var opID string
		if err := c.QueryRow(ctx, `INSERT INTO `+table("async_operations")+` (bank_id, operation_type, status, task_payload) VALUES ('b', $1, 'processing', '{}'::jsonb) RETURNING operation_id::text`,
			taskType).Scan(&opID); err != nil {
			t.Fatal(err)
		}
		payload := pyjson.NewOrderedMap()
		payload.Set("type", taskType)
		payload.Set("operation_id", opID)
		payload.Set("bank_id", "b")
		payload.Set("mental_model_id", "mm-1")
		p := &Poller{Pool: db, Clock: clock.NewFixed(now), Schema: wallSchema, OnWallTimeout: x.OnWallTimeout,
			Execute: func(context.Context, *Task) error {
				return &WallTimeoutError{Message: "_WallTimeoutExceeded: ran past 600s", Stage: stage}
			}}
		p.run(ctx, &Task{OperationID: opID, OperationType: taskType, BankID: "b", Schema: wallSchema, Payload: payload})
		var status string
		if err := c.QueryRow(ctx, `SELECT status FROM `+table("async_operations")+` WHERE operation_id = $1`, opID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status != "failed" {
			t.Fatalf("%s: status %s", taskType, status)
		}
		return opID
	}
	deliveries := func() []string {
		t.Helper()
		rows, err := c.Query(ctx, `SELECT (task_payload->>'event_type') || ' ' || ((task_payload->>'payload')::jsonb->>'status') || ' ' ||
			((task_payload->>'payload')::jsonb->'data'->>'error_message') FROM `+table("async_operations")+
			` WHERE operation_type = 'webhook_delivery' ORDER BY created_at, task_payload->>'event_type'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return out
	}
	stamped := func() bool {
		t.Helper()
		var at *time.Time
		if err := c.QueryRow(ctx, `SELECT last_refresh_failed_at FROM `+table("mental_models")+` WHERE id = 'mm-1'`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at != nil
	}
	history := func() int {
		t.Helper()
		var n int
		if err := c.QueryRow(ctx, `SELECT count(*) FROM `+table("mental_model_history")+` WHERE mental_model_id = 'mm-1' AND content->>'kind' = 'refresh_failed'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	run("batch_retain", "retain.extract")
	if d := deliveries(); len(d) != 0 {
		t.Fatalf("retain queued deliveries %v", d)
	}
	run("consolidation", "consolidation.batch")
	if d := deliveries(); len(d) != 1 || d[0] != "consolidation.completed failed _WallTimeoutExceeded: ran past 600s" {
		t.Fatalf("consolidation deliveries %v", d)
	}
	run("refresh_mental_model", "refresh.llm.backoff")
	if stamped() || history() != 1 {
		t.Fatalf("backoff timeout: stamped %t, %d history rows; want unstamped, 1", stamped(), history())
	}
	run("refresh_mental_model", "refresh.llm")
	run("refresh_mental_model", "refresh.llm")
	if !stamped() || history() != 2 {
		t.Fatalf("refresh timeouts: stamped %t, %d history rows; want stamped, 2 (cap)", stamped(), history())
	}
	d := deliveries()
	refreshed := 0
	for _, s := range d {
		if strings.HasPrefix(s, "mental_model.refreshed failed _WallTimeoutExceeded") {
			refreshed++
		}
	}
	if len(d) != 4 || refreshed != 3 {
		t.Fatalf("deliveries %v; want 1 consolidation and 3 refresh failures", d)
	}
}
