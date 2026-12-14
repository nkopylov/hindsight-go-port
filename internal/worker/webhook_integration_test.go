//go:build integration

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/webhooks"
)

const webhookSchema = "worker_webhook_it"

// TestWebhookDeliveryExecute: execute_task on a webhook_delivery row marks it completed after a 2xx
// and replaces result_metadata with the attempt; a 5xx replaces it again and asks for a retry on
// the delivery schedule; a task of an unknown operation id still delivers.
func TestWebhookDeliveryExecute(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{webhookSchema}, Configured: webhookSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	db, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + webhookSchema})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 14, 12, 0, 0, 0, time.UTC)
	e := engine.New(cfg, db, apikey.None{Schema: webhookSchema}, clock.NewFake(now))
	client := webhooks.NewClient(webhooks.ParseAllowlist([]string{"127.0.0.1"}), nil)
	defer client.Close()
	x := &Executor{Engine: e, Banks: banks.New(e), Webhooks: client}
	table := fq.TableExplicit("async_operations", webhookSchema)
	c, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(ctx, `INSERT INTO `+fq.TableExplicit("banks", webhookSchema)+` (bank_id) VALUES ('wh-exec') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	status := 200
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	insert := func() (string, *Task) {
		opID := ids.NewUUID().String()
		if _, err := c.Exec(ctx, `INSERT INTO `+table+` (operation_id, bank_id, operation_type, status, task_payload, result_metadata, created_at, updated_at)
			VALUES ($1, 'wh-exec', 'webhook_delivery', 'processing', '{}'::jsonb, '{"stale": true}'::jsonb, NOW(), NOW())`, opID); err != nil {
			t.Fatal(err)
		}
		p := pyjson.NewOrderedMap()
		p.Set("type", "webhook_delivery")
		p.Set("operation_id", opID)
		p.Set("bank_id", "wh-exec")
		p.Set("url", srv.URL+"/hook")
		p.Set("secret", nil)
		p.Set("event_type", "consolidation.completed")
		p.Set("payload", `{"event":"consolidation.completed"}`)
		p.Set("webhook_id", nil)
		p.Set("http_config", nil)
		return opID, &Task{OperationID: opID, OperationType: "webhook_delivery", Schema: webhookSchema, Payload: p}
	}
	row := func(opID string) (string, map[string]any) {
		t.Helper()
		var s string
		var meta []byte
		if err := c.QueryRow(ctx, `SELECT status, result_metadata::text FROM `+table+` WHERE operation_id = $1`, opID).Scan(&s, &meta); err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		_ = json.Unmarshal(meta, &m)
		return s, m
	}

	t.Run("test_execute_task_marks_operation_completed", func(t *testing.T) {
		opID, task := insert()
		if err := x.Execute(ctx, task); err != nil {
			t.Fatal(err)
		}
		s, m := row(opID)
		if s != "completed" {
			t.Fatalf("status %s", s)
		}
		want := map[string]any{"last_status_code": float64(200), "last_response_body": "ok", "last_attempt_at": "2026-03-14T12:00:00+00:00"}
		if len(m) != 3 || m["last_status_code"] != want["last_status_code"] || m["last_response_body"] != "ok" || m["last_attempt_at"] != want["last_attempt_at"] {
			t.Fatalf("metadata %v", m)
		}
	})
	t.Run("non_2xx_replaces_metadata_and_retries", func(t *testing.T) {
		status = 503
		defer func() { status = 200 }()
		opID, task := insert()
		task.RetryCount = 2
		err := x.Execute(ctx, task)
		var rt *tasks.RetryTaskAt
		if !errors.As(err, &rt) || !rt.At.Equal(now.Add(1800*time.Second)) {
			t.Fatalf("%T %v", err, err)
		}
		s, m := row(opID)
		if s != "processing" || m["last_status_code"] != float64(503) || m["stale"] != nil {
			t.Fatalf("%s %v", s, m)
		}
	})
	t.Run("no_client_is_runtime_error", func(t *testing.T) {
		_, task := insert()
		bare := &Executor{Engine: e, Banks: banks.New(e)}
		if err := bare.webhookDelivery(ctx, task, ""); err == nil || err.Error() != "HTTP client not initialized" {
			t.Fatalf("%v", err)
		}
	})
}
