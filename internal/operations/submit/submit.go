// Package submit enqueues async operations: one async_operations row per call, unless an
// operation already queued for the bank (or for the same payload subject) covers the work.
package submit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// Request describes the operation to enqueue.
type Request struct {
	BankID string
	// OperationType is the row's operation_type; TaskType is the payload's "type".
	OperationType, TaskType string
	// TaskPayload is merged into {"type", "operation_id", "bank_id"}; nil is empty.
	TaskPayload    *pyjson.OrderedMap
	ResultMetadata *pyjson.OrderedMap
	// DedupeByBank reuses a pending unscoped (no observation_scopes) operation of the same type in
	// the bank; with DedupeByBankIncludesProcessing a processing one counts too. A reused row
	// takes the union of its and the request's pending_refresh_tags.
	DedupeByBank                   bool
	DedupeByBankIncludesProcessing bool
	// DedupeExcludesOperationID is never reused: the operation submitting its own successor.
	DedupeExcludesOperationID *string
	// DedupeInFlightPayloadKey reuses the oldest queued operation of the type whose payload has
	// the request's value under this key; DedupeInFlightPendingOnly leaves processing ones out.
	DedupeInFlightPayloadKey  *string
	DedupeInFlightPendingOnly bool
	// SerializationKey makes the claim run at most one operation per (bank, key) at a time.
	SerializationKey *string
}

// Result is the queued operation, or the existing one that already covers the request. NoWork
// and Paused results queue nothing and carry no OperationID.
type Result struct {
	OperationID  string
	Deduplicated bool
	NoWork       bool
	Paused       bool
}

// Submit enqueues req in one transaction. A missing bank is a 404 error. When a dedupe rule
// applies, the bank row is locked FOR NO KEY UPDATE, which serializes concurrent submits for the
// bank without blocking other inserts that reference it.
func Submit(ctx context.Context, e *engine.Engine, req Request) (*Result, error) {
	opID := ids.NewUUID().String()
	full := pyjson.NewOrderedMap()
	full.Set("type", req.TaskType)
	full.Set("operation_id", opID)
	full.Set("bank_id", req.BankID)
	if req.TaskPayload != nil {
		for k, v := range req.TaskPayload.All() {
			full.Set(k, v)
		}
	}
	SetCaller(ctx, full)
	c, err := e.Pool.AcquireWithRetry(ctx, time.Duration(e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
	if err != nil {
		return nil, err
	}
	defer c.Release()
	table := e.Names.Table(ctx, "async_operations")
	var res *Result
	err = c.Transaction(ctx, func(ctx context.Context) error {
		serialize := req.DedupeByBank || req.DedupeInFlightPayloadKey != nil
		lock := ""
		if serialize {
			lock = " FOR NO KEY UPDATE"
		}
		var one int
		err := c.QueryRow(ctx, "SELECT 1 FROM "+e.Names.Table(ctx, "banks")+" WHERE bank_id = $1"+lock, req.BankID).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return engine.BankNotFound(req.BankID)
		}
		if err != nil {
			return err
		}
		if req.DedupeByBank {
			if res, err = dedupeByBank(ctx, c.Conn, table, req, full); err != nil || res != nil {
				return err
			}
		}
		if key := req.DedupeInFlightPayloadKey; key != nil {
			if !isIdentifier(*key) {
				return &engine.ErrValue{Msg: "dedupe_in_flight_payload_key must be an identifier: " + pyval.Repr(*key)}
			}
			statusFilter := "status IN ('pending', 'processing')"
			if req.DedupeInFlightPendingOnly {
				statusFilter = "status = 'pending'"
			}
			var subject any
			if req.TaskPayload != nil {
				subject, _ = req.TaskPayload.Get(*key)
			}
			var existing string
			err := c.QueryRow(ctx, `
                        SELECT operation_id FROM `+table+`
                        WHERE bank_id = $1 AND operation_type = $2
                          AND `+statusFilter+`
                          AND task_payload->>'`+*key+`' = $3
                        ORDER BY created_at
                        LIMIT 1
                        `, req.BankID, req.OperationType, subject).Scan(&existing)
			if err == nil {
				slog.DebugContext(ctx, fmt.Sprintf("%s task already in flight for bank_id=%s %s=%v, skipping duplicate (existing operation_id=%s)",
					req.OperationType, req.BankID, *key, subject, existing))
				res = &Result{OperationID: existing, Deduplicated: true}
				return nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		md := req.ResultMetadata
		if md == nil {
			md = pyjson.NewOrderedMap()
		}
		mdText, err := pyjson.Dumps(md, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return err
		}
		payloadText, err := pyjson.Dumps(full, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return err
		}
		_, err = c.Exec(ctx, `
                    INSERT INTO `+table+`
                        (operation_id, bank_id, operation_type, result_metadata, status,
                         task_payload, serialization_key)
                    VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7)
                    `, opID, req.BankID, req.OperationType, mdText, "pending", payloadText, req.SerializationKey)
		return err
	})
	if err != nil {
		return nil, err
	}
	if res != nil {
		return res, nil
	}
	if err := StoreTaskPayload(ctx, c.Conn, table, opID, full); err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, fmt.Sprintf("%s task queued for bank_id=%s, operation_id=%s", req.OperationType, req.BankID, opID))
	return &Result{OperationID: opID}, nil
}

// SetCaller writes the user and key of ctx into a task's payload.
func SetCaller(ctx context.Context, payload *pyjson.OrderedMap) {
	c := apikey.CallerFrom(ctx)
	if c.TenantID != "" {
		payload.Set("_tenant_id", c.TenantID)
	}
	if c.KeyID != "" {
		payload.Set("_api_key_id", c.KeyID)
	}
}

// StoreTaskPayload is the task backend's store step: it sets the payload of an operation that
// has none and leaves one that has it, updated_at included, untouched.
func StoreTaskPayload(ctx context.Context, c *tx.Conn, table, operationID string, payload *pyjson.OrderedMap) error {
	text, err := pyjson.Dumps(payload, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return err
	}
	_, err = c.Exec(ctx, `
                    UPDATE `+table+`
                    SET task_payload = $1::jsonb, updated_at = now()
                    WHERE operation_id = $2 AND task_payload IS NULL
                    `, text, operationID)
	return err
}

type queued struct {
	id, status string
	payload    *string
}

func dedupeByBank(ctx context.Context, c *tx.Conn, table string, req Request, full *pyjson.OrderedMap) (*Result, error) {
	statusFilter := "status = 'pending'"
	if req.DedupeByBankIncludesProcessing {
		statusFilter = "status IN ('pending', 'processing')"
	}
	rows, err := c.Query(ctx, `
                        SELECT operation_id, task_payload, status FROM `+table+`
                        WHERE bank_id = $1 AND operation_type = $2 AND `+statusFilter+`
                          AND task_payload IS NOT NULL
                        `, req.BankID, req.OperationType)
	if err != nil {
		return nil, err
	}
	var pending []queued
	for rows.Next() {
		var q queued
		if err := rows.Scan(&q.id, &q.payload, &q.status); err != nil {
			rows.Close()
			return nil, err
		}
		pending = append(pending, q)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, q := range pending {
		if req.DedupeExcludesOperationID != nil && q.id == *req.DedupeExcludesOperationID {
			continue
		}
		row := pyjson.NewOrderedMap()
		if q.payload != nil {
			v, err := pyjson.LoadsString(*q.payload)
			if err != nil {
				return nil, err
			}
			if pyval.Truthy(v) {
				m, ok := v.(*pyjson.OrderedMap)
				if !ok {
					return nil, &pyval.Exception{Class: "AttributeError", Msg: fmt.Sprintf("'%s' object has no attribute 'get'", pyval.TypeName(v))}
				}
				row = m
			}
		}
		if scopes, _ := row.Get("observation_scopes"); scopes != nil {
			continue
		}
		incoming, _ := full.Get("pending_refresh_tags")
		if pyval.Truthy(incoming) {
			existing, _ := row.Get("pending_refresh_tags")
			if !pyval.Truthy(existing) {
				existing = []any{}
			}
			merged, err := sortedUnion(existing, incoming)
			if err != nil {
				return nil, err
			}
			if !sameStrings(merged, existing) {
				row.Set("pending_refresh_tags", merged)
				text, err := pyjson.Dumps(row, pyjson.Options{EnsureASCII: true})
				if err != nil {
					return nil, err
				}
				if _, err := c.Exec(ctx, `
                                        UPDATE `+table+`
                                        SET task_payload = $1::jsonb, updated_at = now()
                                        WHERE operation_id = $2
                                        `, text, q.id); err != nil {
					return nil, err
				}
			}
		}
		slog.DebugContext(ctx, fmt.Sprintf("%s task already %s for bank_id=%s, skipping duplicate (existing operation_id=%s)",
			req.OperationType, q.status, req.BankID, q.id))
		return &Result{OperationID: q.id, Deduplicated: true}, nil
	}
	return nil, nil
}

// sortedUnion is sorted(set(a) | set(b)) for lists of tag strings.
func sortedUnion(a, b any) ([]any, error) {
	seen := map[string]bool{}
	var out []string
	for _, l := range []any{a, b} {
		items, ok := l.([]any)
		if !ok {
			return nil, &pyval.Exception{Class: "TypeError", Msg: "pending_refresh_tags must be a list of strings"}
		}
		for _, x := range items {
			s, ok := x.(string)
			if !ok {
				return nil, &pyval.Exception{Class: "TypeError", Msg: "pending_refresh_tags must be a list of strings"}
			}
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	slices.Sort(out)
	res := make([]any, len(out))
	for i, s := range out {
		res[i] = s
	}
	return res, nil
}

func sameStrings(a []any, b any) bool {
	l, ok := b.([]any)
	if !ok || len(l) != len(a) {
		return false
	}
	for i := range a {
		if a[i] != l[i] {
			return false
		}
	}
	return true
}

// isIdentifier is str.isidentifier() for the letters, digits and underscore an identifier holds.
func isIdentifier(s string) bool {
	for i, r := range s {
		if r != '_' && !unicode.IsLetter(r) && (i == 0 || !unicode.IsDigit(r)) {
			return false
		}
	}
	return s != ""
}
