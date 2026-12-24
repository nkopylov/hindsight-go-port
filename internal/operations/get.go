package operations

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// Child is one sub-batch of a batch parent in a status answer.
type Child struct {
	OperationID, Status       string
	SubBatchIndex, ItemsCount *int64
	ErrorMessage              *string
}

// Status is one operation's state. OperationID is the id as the caller wrote it; a missing
// operation has Status "not_found" and nothing else set.
type Status struct {
	OperationID, Status  string
	Type                 *string
	MentalModelID        *string
	CreatedAt, UpdatedAt *string
	StartedAt            *string
	CompletedAt          *string
	ErrorMessage         *string
	RetryCount           *int64
	NextRetryAt          *string
	Progress             *Progress
	Details              *Details
	ResultMetadata       *pyjson.OrderedMap
	Children             []Child
	IsParent             bool
	TaskPayload          *pyjson.OrderedMap
}

// Get reads an operation of the bank. A batch parent comes with its children by sub-batch index,
// and a pending parent whose children all completed or failed is set to its final state here.
func (s *Service) Get(ctx context.Context, rc *engine.RequestContext, bankID, operationID string, includePayload bool) (*Status, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.GetOperationStatus)
	if err != nil {
		return nil, err
	}
	// A payload is the raw request, which can hold text the key may not see.
	includePayload = includePayload && !scope.Limited()
	opUUID, err := parseID(operationID)
	if err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	table := s.table(ctx)
	payloadColumn := ""
	if includePayload {
		payloadColumn = ", task_payload"
	}
	rows, err := c.Query(ctx, `
                SELECT operation_id, operation_type, created_at, updated_at, claimed_at, completed_at, status,
                       error_message, result_metadata, retry_count, next_retry_at`+payloadColumn+`
                FROM `+table+`
                WHERE operation_id = $1 AND bank_id = $2
                `, opUUID.String(), bankID)
	if err != nil {
		return nil, err
	}
	recs, err := pg.CollectRecords(rows)
	if err != nil {
		return nil, err
	}
	if len(recs) == 0 {
		return &Status{OperationID: operationID, Status: "not_found"}, nil
	}
	r := recs[0]
	md, err := parseMetadata(r.Get("result_metadata").(string))
	if err != nil {
		return nil, err
	}
	typ := r.Get("operation_type").(string)
	st := &Status{
		OperationID:    operationID,
		Status:         r.Get("status").(string),
		Type:           &typ,
		ResultMetadata: md,
	}
	isParent := false
	if v, ok := md.Get("is_parent"); ok {
		isParent = pyval.Truthy(v)
	}
	if includePayload {
		if text, ok := r.Get("task_payload").(string); ok {
			v, err := pyjson.LoadsString(text)
			if err != nil {
				return nil, err
			}
			m, ok := v.(*pyjson.OrderedMap)
			if v != nil && !ok {
				return nil, invalid("task_payload", v)
			}
			st.TaskPayload = m
		}
	}
	if isParent {
		st.IsParent = true
		filter, err := childFilter(operationID)
		if err != nil {
			return nil, err
		}
		children, err := c.Query(ctx, `
                        SELECT operation_id, status, error_message, result_metadata, claimed_at
                        FROM `+table+`
                        WHERE bank_id = $1
                        AND result_metadata::jsonb @> $2::jsonb
                        ORDER BY (result_metadata->>'sub_batch_index')::int
                        `, bankID, filter)
		if err != nil {
			return nil, err
		}
		crecs, err := pg.CollectRecords(children)
		if err != nil {
			return nil, err
		}
		var startedAt time.Time
		allDone, anyFailed := true, false
		st.Children = make([]Child, 0, len(crecs))
		for _, cr := range crecs {
			cmd, err := parseMetadata(cr.Get("result_metadata").(string))
			if err != nil {
				return nil, err
			}
			ch := Child{
				OperationID:  cr.Get("operation_id").(uuid.UUID).String(),
				Status:       cr.Get("status").(string),
				ErrorMessage: strPtr(cr.Get("error_message")),
			}
			if ch.SubBatchIndex, err = optInt("sub_batch_index", get(cmd, "sub_batch_index")); err != nil {
				return nil, err
			}
			if ch.ItemsCount, err = optInt("items_count", get(cmd, "items_count")); err != nil {
				return nil, err
			}
			st.Children = append(st.Children, ch)
			if t, ok := cr.Get("claimed_at").(time.Time); ok && (startedAt.IsZero() || t.Before(startedAt)) {
				startedAt = t
			}
			if ch.Status != "completed" && ch.Status != "failed" {
				allDone = false
			}
			if ch.Status == "failed" {
				anyFailed = true
			}
		}
		if allDone && st.Status == "pending" {
			correct := "completed"
			if anyFailed {
				correct = "failed"
			}
			slog.WarnContext(ctx, fmt.Sprintf("Parent operation %s status out of sync (DB: pending, should be: %s). Fixing.", operationID, correct))
			if _, err := c.Exec(ctx, `
                            UPDATE `+table+`
                            SET status = $2, updated_at = NOW(), completed_at = NOW()
                            WHERE operation_id = $1
                            `, opUUID.String(), correct); err != nil {
				return nil, err
			}
			st.Status = correct
		}
		if !startedAt.IsZero() {
			st.StartedAt = isoPtr(startedAt)
		}
	}
	if st.MentalModelID, err = optStr("mental_model_id", get(md, "mental_model_id")); err != nil {
		return nil, err
	}
	st.CreatedAt = isoPtr(r.Get("created_at"))
	st.UpdatedAt = isoPtr(r.Get("updated_at"))
	if !isParent {
		st.StartedAt = isoPtr(r.Get("claimed_at"))
	}
	st.CompletedAt = isoPtr(r.Get("completed_at"))
	st.ErrorMessage = strPtr(r.Get("error_message"))
	var retries int64
	if n, ok := r.Get("retry_count").(int64); ok {
		retries = n
	}
	st.RetryCount = &retries
	st.NextRetryAt = isoPtr(r.Get("next_retry_at"))
	if st.Progress, err = progressOf(md); err != nil {
		return nil, err
	}
	st.Details = OperationDetails(typ, md)
	return st, nil
}
