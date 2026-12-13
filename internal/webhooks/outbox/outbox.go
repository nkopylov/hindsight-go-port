// Package outbox queues webhook deliveries as pending webhook_delivery operations inside the
// caller's transaction (the transactional outbox); delivering them is the worker's job.
package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// EventRetainCompleted is the event a committed retain fires once per content item.
const EventRetainCompleted = "retain.completed"

// EventConsolidationCompleted and EventMentalModelRefreshed are the other engine events.
const (
	EventConsolidationCompleted = "consolidation.completed"
	EventMentalModelRefreshed   = "mental_model.refreshed"
	EventMemoryDefenseTriggered = "memory_defense.triggered"
)

// HTTPConfig is a webhook's delivery request shape.
type HTTPConfig struct {
	Method         string
	TimeoutSeconds int64
	Headers        *pyjson.OrderedMap
	Params         *pyjson.OrderedMap
}

// DefaultHTTPConfig is a POST with a 30 s timeout and no extra headers or parameters.
func DefaultHTTPConfig() HTTPConfig {
	return HTTPConfig{Method: "POST", TimeoutSeconds: 30, Headers: pyjson.NewOrderedMap(), Params: pyjson.NewOrderedMap()}
}

func (h HTTPConfig) toMap() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("method", h.Method)
	m.Set("timeout_seconds", h.TimeoutSeconds)
	m.Set("headers", h.Headers)
	m.Set("params", h.Params)
	return m
}

// Webhook is one subscription: the env-configured global one (empty ID, nil BankID) or a row of
// the webhooks table.
type Webhook struct {
	ID         string
	BankID     *string
	URL        string
	Secret     *string
	EventTypes []string
	Enabled    bool
	HTTPConfig HTTPConfig
}

// Event is one webhook event. Data is the event's payload object, its null fields already left out.
type Event struct {
	EventID     string
	Event       string
	BankID      string
	OperationID string
	Status      string
	Timestamp   time.Time
	Data        *pyjson.OrderedMap
}

// NewEvent is an event with a fresh event id.
func NewEvent(event, bankID, operationID, status string, at time.Time, data *pyjson.OrderedMap) Event {
	return Event{EventID: ids.NewUUID().String(), Event: event, BankID: bankID, OperationID: operationID,
		Status: status, Timestamp: at, Data: data}
}

// JSON is the event as the delivery body carries it: compact, non-ASCII kept, null fields left
// out, the timestamp in UTC with a Z suffix.
func (ev Event) JSON() (string, error) {
	m := pyjson.NewOrderedMap()
	m.Set("event_id", ev.EventID)
	m.Set("event", ev.Event)
	m.Set("bank_id", ev.BankID)
	m.Set("operation_id", ev.OperationID)
	m.Set("status", ev.Status)
	m.Set("timestamp", isoZ(ev.Timestamp))
	data := ev.Data
	if data == nil {
		data = pyjson.NewOrderedMap()
	}
	m.Set("data", data)
	sep := [2]string{",", ":"}
	return pyjson.Dumps(m, pyjson.Options{Separators: &sep})
}

func isoZ(t time.Time) string {
	t = t.UTC()
	s := t.Format("2006-01-02T15:04:05")
	if us := t.Nanosecond() / 1000; us != 0 {
		s += fmt.Sprintf(".%06d", us)
	}
	return s + "Z"
}

// Manager fires events to the global webhook and the bank's webhooks.
type Manager struct {
	Clock  clock.Clock
	Global []Webhook
}

// NewManager is the engine's manager: the global webhook when HINDSIGHT_API_WEBHOOK_URL is set.
func NewManager(e *engine.Engine) *Manager {
	m := &Manager{Clock: e.Clock}
	s := &e.Config.Static
	if s.WebhookURL != nil && *s.WebhookURL != "" {
		m.Global = []Webhook{{URL: *s.WebhookURL, Secret: s.WebhookSecret, EventTypes: s.WebhookEventTypes,
			Enabled: true, HTTPConfig: DefaultHTTPConfig()}}
	}
	return m
}

func (m *Manager) now() time.Time {
	if m.Clock == nil {
		return clock.Real{}.Now()
	}
	return m.Clock.Now()
}

// FireEventWithConn queues one pending webhook_delivery row per enabled webhook subscribed to the
// event, on c, in the schema ctx was authenticated for (unqualified without one). An error
// leaves c's transaction aborted; the caller must roll back.
func (m *Manager) FireEventWithConn(ctx context.Context, c *tx.Conn, ev Event) error {
	schema := fq.CurrentSchema(ctx)
	now := m.now().UTC()
	err := m.fire(ctx, c, ev, fq.TableExplicit("webhooks", schema), fq.TableExplicit("async_operations", schema), now)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Failed to queue webhook deliveries (in-transaction) for event %s: %v. "+
			"CRITICAL: The enclosing database transaction is now aborted and will roll back all changes.", ev.Event, err))
	}
	return err
}

// FireEvent queues the deliveries like FireEventWithConn, on a connection outside any
// transaction; a failure is logged, never returned.
func (m *Manager) FireEvent(ctx context.Context, c *tx.Conn, ev Event) {
	schema := fq.CurrentSchema(ctx)
	if err := m.fire(ctx, c, ev, fq.TableExplicit("webhooks", schema), fq.TableExplicit("async_operations", schema), m.now().UTC()); err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Failed to queue webhook deliveries for event %s: %v", ev.Event, err))
	}
}

func (m *Manager) fire(ctx context.Context, c *tx.Conn, ev Event, webhookTable, opsTable string, now time.Time) error {
	payload, err := ev.JSON()
	if err != nil {
		return err
	}
	rows, err := c.Query(ctx, `
            SELECT id, bank_id, url, secret, event_types, enabled, http_config::text
            FROM `+webhookTable+`
            WHERE (bank_id = $1 OR bank_id IS NULL) AND enabled = true
            `, ev.BankID)
	if err != nil {
		return err
	}
	var db []Webhook
	for rows.Next() {
		var w Webhook
		var httpConfig *string
		if err := rows.Scan(&w.ID, &w.BankID, &w.URL, &w.Secret, &w.EventTypes, &w.Enabled, &httpConfig); err != nil {
			rows.Close()
			return err
		}
		if w.HTTPConfig, err = parseHTTPConfig(httpConfig); err != nil {
			rows.Close()
			return err
		}
		db = append(db, w)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	matched := 0
	for _, w := range append(append([]Webhook{}, m.Global...), db...) {
		if !w.Enabled || !contains(w.EventTypes, ev.Event) {
			continue
		}
		opID := ids.NewUUID().String()
		var webhookID any
		if w.ID != "" {
			webhookID = w.ID
		}
		var secret any
		if w.Secret != nil {
			secret = *w.Secret
		}
		p := pyjson.NewOrderedMap()
		p.Set("type", "webhook_delivery")
		p.Set("operation_id", opID)
		p.Set("event_id", ev.EventID)
		p.Set("bank_id", ev.BankID)
		p.Set("url", w.URL)
		p.Set("secret", secret)
		p.Set("event_type", ev.Event)
		p.Set("payload", payload)
		p.Set("webhook_id", webhookID)
		p.Set("http_config", w.HTTPConfig.toMap())
		text, err := pyjson.Dumps(p, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return err
		}
		if _, err := c.Exec(ctx, `
            INSERT INTO `+opsTable+`
              (operation_id, bank_id, operation_type, status, task_payload, result_metadata, created_at, updated_at)
            VALUES ($1, $2, 'webhook_delivery', 'pending', $3::jsonb, '{}'::jsonb, $4, $4)
            `, opID, ev.BankID, text, now); err != nil {
			return err
		}
		matched++
	}
	slog.DebugContext(ctx, fmt.Sprintf("Fired webhook event %s for bank %s: %d delivery(ies) queued (in-transaction)", ev.Event, ev.BankID, matched))
	return nil
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// parseHTTPConfig reads the http_config column; NULL is the default configuration.
func parseHTTPConfig(text *string) (HTTPConfig, error) {
	h := DefaultHTTPConfig()
	if text == nil {
		return h, nil
	}
	v, err := pyjson.LoadsString(*text)
	if err != nil {
		return h, err
	}
	return ParseHTTPConfig(v)
}

// ParseHTTPConfig validates a decoded http_config value; nil is the default configuration.
func ParseHTTPConfig(v any) (HTTPConfig, error) {
	h := DefaultHTTPConfig()
	if v == nil {
		return h, nil
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return h, pyval.ValueError("http_config: want an object")
	}
	if x, ok := m.Get("method"); ok {
		s, isStr := x.(string)
		if !isStr {
			return h, pyval.ValueError("http_config.method: want a string")
		}
		h.Method = s
	}
	if x, ok := m.Get("timeout_seconds"); ok {
		n, err := laxInt(x)
		if err != nil {
			return h, err
		}
		h.TimeoutSeconds = n
	}
	for _, k := range []string{"headers", "params"} {
		x, ok := m.Get(k)
		if !ok {
			continue
		}
		d, isMap := x.(*pyjson.OrderedMap)
		if !isMap {
			return h, pyval.ValueError("http_config." + k + ": want an object")
		}
		for _, val := range d.All() {
			if _, isStr := val.(string); !isStr {
				return h, pyval.ValueError("http_config." + k + ": want string values")
			}
		}
		if k == "headers" {
			h.Headers = d
		} else {
			h.Params = d
		}
	}
	return h, nil
}

func laxInt(v any) (int64, error) {
	switch x := v.(type) {
	case int64:
		return x, nil
	case float64:
		if x == float64(int64(x)) {
			return int64(x), nil
		}
	case string:
		if n, err := strconv.ParseInt(x, 10, 64); err == nil {
			return n, nil
		}
	}
	return 0, pyval.ValueError("http_config.timeout_seconds: want an integer")
}
