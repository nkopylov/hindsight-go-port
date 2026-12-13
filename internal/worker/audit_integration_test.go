//go:build integration

package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/audit"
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
	"github.com/nkopylov/hindsight-go-port/internal/webhooks"
)

const taskAuditSchema = "worker_task_audit_it"

// TestTaskAudit: every dispatched task leaves one "system" audit_log row with its payload and, when it
// completed or was dropped with its bank, the outcome; with auditing off it leaves none.
func TestTaskAudit(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{taskAuditSchema}, Configured: taskAuditSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	db, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	c, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(ctx, `INSERT INTO `+fq.TableExplicit("banks", taskAuditSchema)+` (bank_id) VALUES ('audit') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer srv.Close()
	client := webhooks.NewClient(webhooks.ParseAllowlist([]string{"127.0.0.1"}), nil)
	defer client.Close()
	now := time.Date(2026, 3, 14, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name, taskType, enabled string
		status                  int
		rows                    int
		response                string // "" for NULL
	}{
		{"completed", "webhook_delivery", "true", 200, 1, "completed"},
		{"retried", "webhook_delivery", "true", 500, 1, ""},
		{"bank deleted meanwhile", "refresh_mental_model", "true", 200, 1, "dropped"},
		{"unknown type", "no_such_task", "true", 200, 1, ""},
		{"auditing off", "webhook_delivery", "false", 200, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + taskAuditSchema, "HINDSIGHT_API_AUDIT_LOG_ENABLED=" + tc.enabled})
			if err != nil {
				t.Fatal(err)
			}
			e := engine.New(cfg, db, apikey.None{Schema: taskAuditSchema}, clock.NewFake(now))
			logger := audit.NewLogger(e)
			x := &Executor{Engine: e, Banks: banks.New(e), Webhooks: client, Audit: logger,
				RefreshMentalModel: func(context.Context, *Task, string) error { return &banks.BankDeletedError{Msg: "gone"} }}
			status = tc.status
			opID := ids.NewUUID().String()
			if _, err := c.Exec(ctx, `INSERT INTO `+fq.TableExplicit("async_operations", taskAuditSchema)+` (operation_id, bank_id, operation_type, status, task_payload, result_metadata, created_at, updated_at)
				VALUES ($1, 'audit', $2, 'processing', '{}'::jsonb, '{}'::jsonb, NOW(), NOW())`, opID, tc.taskType); err != nil {
				t.Fatal(err)
			}
			p := pyjson.NewOrderedMap()
			p.Set("type", tc.taskType)
			p.Set("operation_id", opID)
			p.Set("bank_id", "audit")
			p.Set("url", srv.URL+"/hook")
			p.Set("event_type", "retain.completed")
			p.Set("payload", "{}")
			_ = x.Execute(ctx, &Task{OperationID: opID, OperationType: tc.taskType, Schema: taskAuditSchema, Payload: p})
			logger.Drain()

			rows, err := c.Query(ctx, `SELECT action, transport, bank_id, started_at, ended_at, request->>'url', COALESCE(response->>'status', ''),
				COALESCE(response->>'operation_id', '') FROM `+fq.TableExplicit("audit_log", taskAuditSchema)+` WHERE request->>'operation_id' = $1`, opID)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			n := 0
			for rows.Next() {
				n++
				var action, transport, bankID, reqURL, outcome, op string
				var started, ended time.Time
				if err := rows.Scan(&action, &transport, &bankID, &started, &ended, &reqURL, &outcome, &op); err != nil {
					t.Fatal(err)
				}
				if action != tc.taskType || transport != "system" || bankID != "audit" || reqURL != srv.URL+"/hook" || !started.Equal(now) || !ended.Equal(now) {
					t.Errorf("row %s %s %s %s %s %s", action, transport, bankID, started, ended, reqURL)
				}
				if outcome != tc.response || (outcome != "") != (op == opID) {
					t.Errorf("response status %q operation %q, want status %q", outcome, op, tc.response)
				}
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if n != tc.rows {
				t.Errorf("%d audit rows, want %d", n, tc.rows)
			}
		})
	}
}
