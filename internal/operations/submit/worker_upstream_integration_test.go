//go:build integration

package submit_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const workerSubmitSchema = "submit_worker_it"

// TestWorkerSubmitUpstream ports the submit-side tests of test_worker.py (TestBrokerTaskBackend)
// and test_graph_maintenance_submit_dedup.py: the payload store step of a submit, and graph
// maintenance treating a running job as covering the bank where consolidation does not.
func TestWorkerSubmitUpstream(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{workerSubmitSchema}, Configured: workerSubmitSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + workerSubmitSchema, "HINDSIGHT_API_LLM_PROVIDER=mock"})
	if err != nil {
		t.Fatal(err)
	}
	opts := pool.OptionsFromConfig(&cfg.Static, url, "submit-worker")
	opts.MinSize, opts.MaxSize = 1, 10
	p, err := pool.Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, p, nil, clock.Real{})
	t.Cleanup(e.Close)
	rc := &engine.RequestContext{Internal: true}
	table := workerSubmitSchema + ".async_operations"
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		c, err := p.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		if _, err := c.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	scan := func(t *testing.T, sql string, args []any, dest ...any) {
		t.Helper()
		c, err := p.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		if err := c.QueryRow(ctx, sql, args...).Scan(dest...); err != nil {
			t.Fatal(err)
		}
	}
	bank := func(t *testing.T, prefix string) string {
		t.Helper()
		id := prefix + ids.NewUUID().String()[:8]
		exec(t, `INSERT INTO `+workerSubmitSchema+`.banks (bank_id, name) VALUES ($1, $1) ON CONFLICT DO NOTHING`, id)
		return id
	}
	payloadOf := func(t *testing.T, opID string) (map[string]any, time.Time) {
		t.Helper()
		var text string
		var updated time.Time
		scan(t, `SELECT task_payload::text, updated_at FROM `+table+` WHERE operation_id = $1`, []any{opID}, &text, &updated)
		var m map[string]any
		if err := json.Unmarshal([]byte(text), &m); err != nil {
			t.Fatal(err)
		}
		return m, updated
	}
	store := func(t *testing.T, opID string, payload *pyjson.OrderedMap) {
		t.Helper()
		c, err := p.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		if err := submit.StoreTaskPayload(ctx, c.Conn, table, opID, payload); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("BrokerTaskBackend/submit_task_updates_existing_operation", func(t *testing.T) {
		b := bank(t, "test-worker-")
		opID := ids.NewUUID().String()
		exec(t, `INSERT INTO `+table+` (operation_id, bank_id, operation_type, status) VALUES ($1, $2, 'test_operation', 'pending')`, opID, b)
		payload := pyjson.NewOrderedMap()
		payload.Set("operation_id", opID)
		payload.Set("type", "test_task")
		payload.Set("bank_id", b)
		data := pyjson.NewOrderedMap()
		data.Set("key", "value")
		payload.Set("data", data)
		store(t, opID, payload)
		var status string
		scan(t, `SELECT status FROM `+table+` WHERE operation_id = $1`, []any{opID}, &status)
		got, _ := payloadOf(t, opID)
		if status != "pending" || got["type"] != "test_task" || got["data"].(map[string]any)["key"] != "value" {
			t.Fatalf("status %s, payload %v", status, got)
		}
	})

	t.Run("BrokerTaskBackend/submit_task_creates_new_operation", func(t *testing.T) {
		b := bank(t, "test-worker-")
		payload := pyjson.NewOrderedMap()
		payload.Set("node_ids", []any{"node1", "node2"})
		res, err := submit.Submit(ctx, e, submit.Request{BankID: b, OperationType: "graph_maintenance", TaskType: "graph_maintenance", TaskPayload: payload})
		if err != nil {
			t.Fatal(err)
		}
		var opType, status string
		scan(t, `SELECT operation_type, status FROM `+table+` WHERE bank_id = $1`, []any{b}, &opType, &status)
		got, _ := payloadOf(t, res.OperationID)
		nodes, _ := got["node_ids"].([]any)
		if opType != "graph_maintenance" || status != "pending" || len(nodes) != 2 || nodes[0] != "node1" || nodes[1] != "node2" {
			t.Fatalf("%s %s %v", opType, status, got)
		}
	})

	t.Run("BrokerTaskBackend/submit_task_preserves_existing_payload", func(t *testing.T) {
		b := bank(t, "test-worker-")
		opID := ids.NewUUID().String()
		exec(t, `INSERT INTO `+table+` (operation_id, bank_id, operation_type, status, task_payload)
			VALUES ($1, $2, 'test_operation', 'pending', $3::jsonb)`, opID, b, `{"type": "test_task", "bank_id": "`+b+`", "version": "inserted"}`)
		_, before := payloadOf(t, opID)
		payload := pyjson.NewOrderedMap()
		payload.Set("operation_id", opID)
		payload.Set("type", "test_task")
		payload.Set("bank_id", b)
		payload.Set("version", "resubmitted")
		store(t, opID, payload)
		got, after := payloadOf(t, opID)
		if got["version"] != "inserted" || !after.Equal(before) {
			t.Fatalf("payload %v, updated_at %s -> %s", got, before, after)
		}
	})

	queueOne := func(t *testing.T, bankID string) {
		t.Helper()
		exec(t, `INSERT INTO `+workerSubmitSchema+`.graph_maintenance_queue (bank_id, unit_id) VALUES ($1, $2)`, bankID, ids.NewUUID().String())
	}
	setStatus := func(t *testing.T, opID, status string) {
		t.Helper()
		exec(t, `UPDATE `+table+` SET status = $2 WHERE operation_id = $1::uuid`, opID, status)
	}
	countOps := func(t *testing.T, bankID, opType string) int {
		t.Helper()
		var n int
		scan(t, `SELECT count(*) FROM `+table+` WHERE bank_id = $1 AND operation_type = $2`, []any{bankID, opType}, &n)
		return n
	}
	graphMaint := func(t *testing.T, bankID string) *submit.Result {
		t.Helper()
		r, err := submit.GraphMaintenance(ctx, e, rc, bankID, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	consolidation := func(t *testing.T, bankID string) *submit.Result {
		t.Helper()
		r, err := submit.Consolidation(ctx, e, rc, bankID, submit.ConsolidationOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	t.Run("GraphMaintenanceSubmitDedup/pending_job_dedupes_a_second_submit", func(t *testing.T) {
		b := bank(t, "gm-dedup-")
		queueOne(t, b)
		first, second := graphMaint(t, b), graphMaint(t, b)
		if !second.Deduplicated || second.OperationID != first.OperationID || countOps(t, b, "graph_maintenance") != 1 {
			t.Fatalf("first %+v, second %+v", first, second)
		}
	})

	t.Run("GraphMaintenanceSubmitDedup/processing_job_dedupes_a_new_submit", func(t *testing.T) {
		b := bank(t, "gm-dedup-")
		queueOne(t, b)
		first := graphMaint(t, b)
		setStatus(t, first.OperationID, "processing")
		second := graphMaint(t, b)
		if !second.Deduplicated || second.OperationID != first.OperationID || countOps(t, b, "graph_maintenance") != 1 {
			t.Fatalf("first %+v, second %+v", first, second)
		}
	})

	t.Run("GraphMaintenanceSubmitDedup/sustained_triggers_do_not_stack_jobs", func(t *testing.T) {
		b := bank(t, "gm-dedup-")
		queueOne(t, b)
		first := graphMaint(t, b)
		setStatus(t, first.OperationID, "processing")
		for range 25 {
			queueOne(t, b)
			graphMaint(t, b)
		}
		if n := countOps(t, b, "graph_maintenance"); n != 1 {
			t.Fatalf("%d jobs, want 1", n)
		}
	})

	t.Run("GraphMaintenanceSubmitDedup/completed_job_does_not_dedupe", func(t *testing.T) {
		b := bank(t, "gm-dedup-")
		queueOne(t, b)
		first := graphMaint(t, b)
		setStatus(t, first.OperationID, "completed")
		second := graphMaint(t, b)
		if second.Deduplicated || second.OperationID == first.OperationID || countOps(t, b, "graph_maintenance") != 2 {
			t.Fatalf("first %+v, second %+v", first, second)
		}
	})

	t.Run("GraphMaintenanceSubmitDedup/consolidation_still_ignores_processing", func(t *testing.T) {
		b := bank(t, "gm-dedup-")
		first := consolidation(t, b)
		setStatus(t, first.OperationID, "processing")
		second := consolidation(t, b)
		if second.Deduplicated || second.OperationID == first.OperationID || countOps(t, b, "consolidation") != 2 {
			t.Fatalf("first %+v, second %+v", first, second)
		}
	})
}
