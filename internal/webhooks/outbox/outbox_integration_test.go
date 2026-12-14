//go:build integration

package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const outboxSchema = "webhooks_outbox_it"

func makeEvent(bankID string) Event {
	data := pyjson.NewOrderedMap()
	data.Set("observations_created", int64(1))
	return NewEvent(EventConsolidationCompleted, bankID, ids.NewHex(), "completed", clock.Real{}.Now().UTC(), data)
}

// TestFireEvent ports TestFireEvent and TestFireEventWithConn: matching against the bank's rows
// and the global webhooks, one event id across deliveries, and the outbox insert rolling back
// with the caller's transaction.
func TestFireEvent(t *testing.T) {
	ctx := fq.WithSchema(context.Background(), outboxSchema)
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{outboxSchema}, Configured: outboxSchema, Dim: 1536, RunMigrations: true}); err != nil {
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
	ops := fq.TableExplicit("async_operations", outboxSchema)
	hooks := fq.TableExplicit("webhooks", outboxSchema)
	bank := func(prefix string) string {
		id := prefix + "-" + ids.NewHex()[:8]
		if _, err := c.Exec(ctx, `INSERT INTO `+fq.TableExplicit("banks", outboxSchema)+` (bank_id, name) VALUES ($1, $1) ON CONFLICT DO NOTHING`, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	hook := func(bankID, url string, events []string) string {
		id := ids.NewUUID().String()
		if _, err := c.Exec(ctx, `INSERT INTO `+hooks+` (id, bank_id, url, secret, event_types, enabled, created_at, updated_at)
			VALUES ($1, $2, $3, NULL, $4, true, NOW(), NOW())`, id, bankID, url, events); err != nil {
			t.Fatal(err)
		}
		return id
	}
	type row struct {
		opID, status string
		payload      map[string]any
	}
	deliveries := func(bankID string) []row {
		t.Helper()
		rs, err := c.Query(ctx, `SELECT operation_id::text, status, task_payload::text FROM `+ops+
			` WHERE operation_type = 'webhook_delivery' AND bank_id = $1`, bankID)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		var out []row
		for rs.Next() {
			var r row
			var p string
			if err := rs.Scan(&r.opID, &r.status, &p); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(p), &r.payload); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		return out
	}
	m := &Manager{Clock: clock.Real{}}

	t.Run("test_fire_event_creates_delivery", func(t *testing.T) {
		b := bank("wh-test")
		id := hook(b, "https://example.com/hook", []string{EventConsolidationCompleted})
		m.FireEvent(ctx, c.Conn, makeEvent(b))
		got := deliveries(b)
		if len(got) != 1 || got[0].status != "pending" || got[0].payload["webhook_id"] != id ||
			got[0].payload["event_type"] != EventConsolidationCompleted {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("test_fire_event_global_webhook", func(t *testing.T) {
		b := bank("wh-global")
		g := &Manager{Clock: clock.Real{}, Global: []Webhook{{URL: "https://global.example.com/hook",
			EventTypes: []string{EventConsolidationCompleted}, Enabled: true, HTTPConfig: DefaultHTTPConfig()}}}
		g.FireEvent(ctx, c.Conn, makeEvent(b))
		got := deliveries(b)
		if len(got) != 1 || got[0].status != "pending" || got[0].payload["url"] != "https://global.example.com/hook" {
			t.Fatalf("%+v", got)
		}
		if v, ok := got[0].payload["webhook_id"]; !ok || v != nil {
			t.Fatalf("webhook_id %v", v)
		}
	})
	t.Run("test_fire_event_shares_one_event_id_across_webhooks", func(t *testing.T) {
		b := bank("wh-evid")
		var global []Webhook
		for _, u := range []string{"https://global.example.com/hook-0", "https://global.example.com/hook-1"} {
			global = append(global, Webhook{URL: u, EventTypes: []string{EventConsolidationCompleted}, Enabled: true,
				HTTPConfig: DefaultHTTPConfig()})
		}
		ev := makeEvent(b)
		(&Manager{Clock: clock.Real{}, Global: global}).FireEvent(ctx, c.Conn, ev)
		got := deliveries(b)
		if len(got) != 2 || got[0].opID == got[1].opID {
			t.Fatalf("%+v", got)
		}
		for _, r := range got {
			var body map[string]any
			_ = json.Unmarshal([]byte(r.payload["payload"].(string)), &body)
			if r.payload["event_id"] != ev.EventID || body["event_id"] != ev.EventID {
				t.Fatalf("%+v", r.payload)
			}
		}
	})
	t.Run("test_fire_event_no_match_if_event_type_mismatch", func(t *testing.T) {
		b := bank("wh-mismatch")
		hook(b, "https://example.com/other-hook", []string{"other.event"})
		m.FireEvent(ctx, c.Conn, makeEvent(b))
		if got := deliveries(b); len(got) != 0 {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("test_fire_event_with_conn_queues_delivery", func(t *testing.T) {
		b := bank("wh-conn")
		id := hook(b, "https://example.com/conn-hook", []string{EventConsolidationCompleted})
		if err := c.Transaction(ctx, func(ctx context.Context) error {
			return m.FireEventWithConn(ctx, c.Conn, makeEvent(b))
		}); err != nil {
			t.Fatal(err)
		}
		got := deliveries(b)
		if len(got) != 1 || got[0].status != "pending" || got[0].payload["webhook_id"] != id {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("test_fire_event_with_conn_rolls_back_on_transaction_abort", func(t *testing.T) {
		b := bank("wh-rollback")
		hook(b, "https://example.com/rollback-hook", []string{EventConsolidationCompleted})
		abort := errors.New("abort")
		err := c.Transaction(ctx, func(ctx context.Context) error {
			if err := m.FireEventWithConn(ctx, c.Conn, makeEvent(b)); err != nil {
				return err
			}
			return abort
		})
		if !errors.Is(err, abort) {
			t.Fatal(err)
		}
		if got := deliveries(b); len(got) != 0 {
			t.Fatalf("%d delivery rows after rollback", len(got))
		}
	})
}
