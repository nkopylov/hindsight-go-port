// Package crud is the webhook registry of a bank: the rows of the webhooks table and the delivery
// history kept as webhook_delivery operations.
package crud

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// ErrWebhookNotFound is the deliveries read of a webhook the bank does not have.
var ErrWebhookNotFound = errors.New("Webhook not found")

// DataError is the driver refusing a query argument it cannot encode.
type DataError struct{ Msg string }

func (e *DataError) Error() string { return e.Msg }

func dataError(argNum int, value any, cause string) *DataError {
	r := pyval.Repr(value)
	if pyfmt.Len(r) > 40 {
		r = pyfmt.Slice(r, 0, 40) + "..."
	}
	return &DataError{Msg: fmt.Sprintf("invalid input for query argument $%d: %s (%s)", argNum, r, cause)}
}

// Webhook is a row as the routes read it: http_config, created_at and updated_at in their text form.
type Webhook struct {
	ID         uuid.UUID
	BankID     *string
	URL        string
	Secret     *string
	EventTypes []string
	Enabled    bool
	HTTPConfig string
	CreatedAt  string
	UpdatedAt  string
}

// Delivery is a webhook_delivery operation row as the deliveries route reads it.
type Delivery struct {
	OperationID    uuid.UUID
	Status         string
	RetryCount     int64
	NextRetryAt    *string
	ErrorMessage   *string
	TaskPayload    *string
	ResultMetadata *string
	CreatedAt      string
	UpdatedAt      string
}

// Create is a new registration; HTTPConfigJSON is the delivery configuration as JSON.
type Create struct {
	URL            string
	Secret         *string
	EventTypes     []string
	Enabled        bool
	HTTPConfigJSON string
}

// Set is one SET clause of an update, in the order the request fields are checked.
type Set struct {
	Column string
	Value  any
	Cast   string
}

// Service reads and writes a bank's webhooks.
type Service struct {
	e     *engine.Engine
	banks *banks.Service
}

// New is the webhook registry over the engine's pool.
func New(e *engine.Engine, b *banks.Service) *Service { return &Service{e: e, banks: b} }

func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	return s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

func (s *Service) table(ctx context.Context, name string) string { return s.e.Names.Table(ctx, name) }

const returning = `RETURNING id, bank_id, url, secret, event_types, enabled,
                      http_config::text, created_at::text, updated_at::text`

func scanWebhook(row pgx.Row) (*Webhook, error) {
	var w Webhook
	if err := row.Scan(&w.ID, &w.BankID, &w.URL, &w.Secret, &w.EventTypes, &w.Enabled, &w.HTTPConfig, &w.CreatedAt, &w.UpdatedAt); err != nil {
		return nil, err
	}
	return &w, nil
}

// Create inserts the webhook under a fresh id, creating the bank in the same transaction when it
// is missing (the default template is applied after the commit).
func (s *Service) Create(ctx context.Context, rc *engine.RequestContext, bankID string, in Create) (*Webhook, error) {
	ctx, err := s.e.BankWide(ctx, rc, "change the bank's webhooks", bankID, plugin.CreateWebhook)
	if err != nil {
		return nil, err
	}
	id := ids.NewUUID()
	eventTypes := in.EventTypes
	if eventTypes == nil {
		eventTypes = []string{}
	}
	var w *Webhook
	err = s.banks.WriteInBank(ctx, rc, bankID, func(ctx context.Context, c *tx.Conn) error {
		var err error
		w, err = scanWebhook(c.QueryRow(ctx, `
            INSERT INTO `+s.table(ctx, "webhooks")+`
            (id, bank_id, url, secret, event_types, enabled, http_config, created_at, updated_at)
            VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, NOW(), NOW())
            `+returning+`
            `, id, bankID, in.URL, in.Secret, eventTypes, in.Enabled, in.HTTPConfigJSON))
		return err
	})
	if err != nil {
		return nil, err
	}
	return w, nil
}

// List is one page of the bank's webhooks ordered by created_at then id, and the bank's total.
func (s *Service) List(ctx context.Context, rc *engine.RequestContext, bankID string, limit int64, offset *big.Int) ([]Webhook, int64, error) {
	ctx, err := s.e.BankWide(ctx, rc, "list the bank's webhooks", bankID, plugin.ListWebhooks)
	if err != nil {
		return nil, 0, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return nil, 0, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer c.Release()
	table := s.table(ctx, "webhooks")
	var total int64
	if err := c.QueryRow(ctx, "SELECT COUNT(*) AS total FROM "+table+" WHERE bank_id = $1", bankID).Scan(&total); err != nil {
		return nil, 0, err
	}
	if !offset.IsInt64() {
		return nil, 0, dataError(3, offset, "value out of int64 range")
	}
	rows, err := c.Query(ctx, `
            SELECT id, bank_id, url, secret, event_types, enabled,
                   http_config::text, created_at::text, updated_at::text
            FROM `+table+`
            WHERE bank_id = $1
            ORDER BY created_at, id
            LIMIT $2 OFFSET $3
            `, bankID, limit, offset.Int64())
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []Webhook
	for rows.Next() {
		w, err := scanWebhook(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *w)
	}
	return out, total, rows.Err()
}

// Update applies the SET clauses (plus updated_at) to the bank's webhook; nil when there is none.
func (s *Service) Update(ctx context.Context, rc *engine.RequestContext, bankID string, id uuid.UUID, sets []Set) (*Webhook, error) {
	ctx, err := s.e.BankWide(ctx, rc, "change the bank's webhooks", bankID, plugin.UpdateWebhook)
	if err != nil {
		return nil, err
	}
	params := []any{id, bankID}
	clauses := make([]string, 0, len(sets)+1)
	for _, st := range sets {
		params = append(params, st.Value)
		clauses = append(clauses, fmt.Sprintf("%s = $%d%s", st.Column, len(params), st.Cast))
	}
	clauses = append(clauses, "updated_at = NOW()")
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	w, err := scanWebhook(c.QueryRow(ctx, `
            UPDATE `+s.table(ctx, "webhooks")+`
            SET `+strings.Join(clauses, ", ")+`
            WHERE id = $1 AND bank_id = $2
            `+returning+`
            `, params...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return w, err
}

// Delete removes the bank's webhook and reports whether a row went.
func (s *Service) Delete(ctx context.Context, rc *engine.RequestContext, bankID string, id uuid.UUID) (bool, error) {
	ctx, err := s.e.BankWide(ctx, rc, "change the bank's webhooks", bankID, plugin.DeleteWebhook)
	if err != nil {
		return false, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer c.Release()
	tag, err := c.Exec(ctx, "DELETE FROM "+s.table(ctx, "webhooks")+" WHERE id = $1 AND bank_id = $2", id, bankID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// Deliveries is up to limit+1 delivery rows of the bank's webhook, newest first; ErrWebhookNotFound
// when the bank has no such webhook. A non-empty cursor is passed as text to a timestamptz
// argument, which the driver refuses.
func (s *Service) Deliveries(ctx context.Context, rc *engine.RequestContext, bankID string, id uuid.UUID, limit int64, cursor string) ([]Delivery, error) {
	ctx, err := s.e.BankWide(ctx, rc, "read the bank's webhook deliveries", bankID, plugin.ListWebhookDeliveries)
	if err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	var found uuid.UUID
	err = c.QueryRow(ctx, "SELECT id FROM "+s.table(ctx, "webhooks")+" WHERE id = $1 AND bank_id = $2", id, bankID).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrWebhookNotFound
	}
	if err != nil {
		return nil, err
	}
	if cursor != "" {
		return nil, dataError(3, cursor, "expected a datetime.date or datetime.datetime instance, got 'str'")
	}
	rows, err := c.Query(ctx, `
            SELECT operation_id, status, retry_count, next_retry_at::text,
                   error_message, task_payload, result_metadata::text, created_at::text, updated_at::text
            FROM `+s.table(ctx, "async_operations")+`
            WHERE operation_type = 'webhook_delivery'
              AND bank_id = $1
              AND task_payload->>'webhook_id' = $2
            ORDER BY created_at DESC
            LIMIT $3
            `, bankID, id.String(), limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Delivery
	for rows.Next() {
		var d Delivery
		var payload []byte
		if err := rows.Scan(&d.OperationID, &d.Status, &d.RetryCount, &d.NextRetryAt, &d.ErrorMessage, &payload,
			&d.ResultMetadata, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, err
		}
		if payload != nil {
			p := string(payload)
			d.TaskPayload = &p
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
