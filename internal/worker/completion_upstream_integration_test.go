//go:build integration

package worker_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/webhooks/outbox"
)

const completionSchema = "worker_completion_it"

type fakeWebhooks struct {
	failInTx bool
	inTx     []outbox.Event
	outside  []outbox.Event
}

func (f *fakeWebhooks) FireEventWithConn(_ context.Context, _ *tx.Conn, ev outbox.Event) error {
	f.inTx = append(f.inTx, ev)
	if f.failInTx {
		return errors.New("outbox insert failed")
	}
	return nil
}

func (f *fakeWebhooks) FireEvent(_ context.Context, _ *tx.Conn, ev outbox.Event) {
	f.outside = append(f.outside, ev)
}

func completionEngine(t *testing.T) (*engine.Engine, *opCancelEnv) {
	t.Helper()
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{completionSchema}, Configured: completionSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + completionSchema})
	if err != nil {
		t.Fatal(err)
	}
	p, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	e := engine.New(cfg, p, apikey.None{Schema: completionSchema}, clock.Real{})
	return e, &opCancelEnv{t: t, e: e, schema: completionSchema}
}

// TestMarkOperationCompletedAndFireWebhookUpstream ports the completion side-effect tests: a
// failed outbox insert never leaves the operation unfinished, and a terminal row fires nothing.
func TestMarkOperationCompletedAndFireWebhookUpstream(t *testing.T) {
	ctx := context.Background()
	e, env := completionEngine(t)
	status := func(id string) string {
		s, _, found := env.row("async_operations", "operation_id", id)
		if !found {
			t.Fatalf("operation %s is gone", id)
		}
		return *s
	}
	withParent := func(bankID, childStatus string) (parent, child string) {
		parent, child = ids.NewUUID().String(), ids.NewUUID().String()
		env.exec(`INSERT INTO `+completionSchema+`.async_operations (operation_id, bank_id, operation_type, status, result_metadata)
			VALUES ($1, $2, 'batch_retain', 'pending', '{"is_parent": true}')`, parent, bankID)
		env.exec(`INSERT INTO `+completionSchema+`.async_operations (operation_id, bank_id, operation_type, status, result_metadata, task_payload)
			VALUES ($1, $2, 'retain', $3, jsonb_build_object('parent_operation_id', $4::text), '{}')`, child, bankID, childStatus, parent)
		return parent, child
	}
	result := pyjson.NewOrderedMap()
	result.Set("observations_created", int64(2))

	t.Run("happy_path_uses_outbox_and_does_not_double_fire", func(t *testing.T) {
		b := env.bank()
		parent, op := withParent(b, "processing")
		wh := &fakeWebhooks{}
		operations.MarkCompletedAndFireWebhook(ctx, e, wh, operations.Completion{OperationID: op, BankID: b, Status: "completed", Result: result})
		if s := status(op); s != "completed" {
			t.Fatalf("status %s", s)
		}
		if s := status(parent); s != "completed" {
			t.Fatalf("parent status %s, want the rollup to run", s)
		}
		if len(wh.inTx) != 1 || len(wh.outside) != 0 {
			t.Fatalf("in-transaction %d, best-effort %d", len(wh.inTx), len(wh.outside))
		}
		body, err := wh.inTx[0].JSON()
		if err != nil {
			t.Fatal(err)
		}
		if ev := wh.inTx[0]; ev.Event != outbox.EventConsolidationCompleted || ev.OperationID != op || ev.Status != "completed" {
			t.Fatalf("event %+v", ev)
		}
		if want := `"data":{"observations_created":2}`; !strings.Contains(body, want) {
			t.Fatalf("body %s, want %s", body, want)
		}
	})

	t.Run("webhook_failure_falls_back_to_completion_and_best_effort_webhook", func(t *testing.T) {
		b := env.bank()
		parent, op := withParent(b, "processing")
		wh := &fakeWebhooks{failInTx: true}
		operations.MarkCompletedAndFireWebhook(ctx, e, wh, operations.Completion{OperationID: op, BankID: b, Status: "completed"})
		if s := status(op); s != "completed" {
			t.Fatalf("status %s, want the fallback commit", s)
		}
		if s := status(parent); s != "completed" {
			t.Fatalf("parent status %s", s)
		}
		if len(wh.inTx) != 1 || len(wh.outside) != 1 {
			t.Fatalf("in-transaction %d, best-effort %d", len(wh.inTx), len(wh.outside))
		}
		if ev := wh.outside[0]; ev.Event != outbox.EventConsolidationCompleted || ev.OperationID != op || ev.Status != "completed" {
			t.Fatalf("best-effort event %+v", ev)
		}
	})

	t.Run("fallback_rollup_failure_still_fires_best_effort_webhook", func(t *testing.T) {
		b := env.bank()
		op := ids.NewUUID().String()
		env.exec(`INSERT INTO `+completionSchema+`.async_operations (operation_id, bank_id, operation_type, status, result_metadata, task_payload)
			VALUES ($1, $2, 'retain', 'processing', '[1]', '{}')`, op, b)
		wh := &fakeWebhooks{}
		operations.MarkCompletedAndFireWebhook(ctx, e, wh, operations.Completion{OperationID: op, BankID: b, Status: "completed"})
		if s := status(op); s != "processing" {
			t.Fatalf("status %s, want both transactions rolled back", s)
		}
		if len(wh.inTx) != 0 || len(wh.outside) != 1 {
			t.Fatalf("in-transaction %d, best-effort %d", len(wh.inTx), len(wh.outside))
		}
		if ev := wh.outside[0]; ev.Event != outbox.EventConsolidationCompleted || ev.OperationID != op {
			t.Fatalf("best-effort event %+v", ev)
		}
	})

	t.Run("already_terminal_row_is_a_noop", func(t *testing.T) {
		b := env.bank()
		parent, op := withParent(b, "completed")
		wh := &fakeWebhooks{}
		operations.MarkCompletedAndFireWebhook(ctx, e, wh, operations.Completion{OperationID: op, BankID: b, Status: "completed"})
		if s := status(parent); s != "pending" {
			t.Fatalf("parent status %s, want no rollup", s)
		}
		if len(wh.inTx) != 0 || len(wh.outside) != 0 {
			t.Fatalf("in-transaction %d, best-effort %d", len(wh.inTx), len(wh.outside))
		}
	})

	t.Run("a_given_event_is_queued_and_falls_back_as_itself", func(t *testing.T) {
		b := env.bank()
		op := env.op(b, "processing")
		data := pyjson.NewOrderedMap()
		data.Set("mental_model_id", "mm-1")
		ev := outbox.NewEvent(outbox.EventMentalModelRefreshed, b, op, "completed", e.Clock.Now().UTC(), data)
		wh := &fakeWebhooks{failInTx: true}
		operations.MarkCompletedAndFireWebhook(ctx, e, wh, operations.Completion{OperationID: op, BankID: b, Status: "completed", Event: &ev})
		if len(wh.inTx) != 1 || wh.inTx[0].EventID != ev.EventID {
			t.Fatalf("queued %+v, want the given event", wh.inTx)
		}
		if len(wh.outside) != 1 || wh.outside[0].EventID != ev.EventID {
			t.Fatalf("best-effort %+v, want the given event", wh.outside)
		}
	})

	t.Run("mark_completed_and_fire_webhook_does_not_raise_when_row_missing", func(t *testing.T) {
		wh := &fakeWebhooks{}
		operations.MarkCompletedAndFireWebhook(ctx, e, wh, operations.Completion{OperationID: ids.NewUUID().String(), BankID: "nonexistent-bank", Status: "completed"})
		if len(wh.inTx) != 0 || len(wh.outside) != 0 {
			t.Fatalf("in-transaction %d, best-effort %d", len(wh.inTx), len(wh.outside))
		}
	})

	t.Run("outbox_row_commits_with_the_completion", func(t *testing.T) {
		b := env.bank()
		op := env.op(b, "processing")
		env.exec(`INSERT INTO `+completionSchema+`.webhooks (id, bank_id, url, event_types) VALUES ($1, $2, 'https://example.com/hook', '{consolidation.completed}')`, ids.NewUUID().String(), b)
		ctx := fq.WithSchema(ctx, completionSchema)
		operations.MarkCompletedAndFireWebhook(ctx, e, outbox.NewManager(e), operations.Completion{OperationID: op, BankID: b, Status: "completed", Result: result})
		if s := status(op); s != "completed" {
			t.Fatalf("status %s", s)
		}
		if n := env.count(`SELECT count(*) FROM `+completionSchema+`.async_operations WHERE bank_id = $1 AND operation_type = 'webhook_delivery'`, b); n != 1 {
			t.Fatalf("%d webhook_delivery rows, want 1", n)
		}
	})
}
