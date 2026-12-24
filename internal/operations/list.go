package operations

import (
	"context"
	"fmt"
	"math/big"
	"strings"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// ListOptions filters and pages a bank's operations; an empty Status or Type does not filter.
type ListOptions struct {
	Status, Type   string
	Limit          int64
	Offset         *big.Int
	ExcludeParents bool
}

// Operation is one row of the operations list.
type Operation struct {
	ID, Type                            string
	ItemsCount                          int64
	DocumentID, Filename, MentalModelID *string
	Details                             *Details
	CreatedAt                           string
	UpdatedAt                           *string
	StartedAt, CompletedAt              *string
	Status                              string
	ErrorMessage                        *string
	RetryCount                          int64
	NextRetryAt                         *string
	Progress                            *Progress
}

// List is a page of the bank's operations, newest first, and the number matching the filters.
func (s *Service) List(ctx context.Context, rc *engine.RequestContext, bankID string, o ListOptions) (int64, []Operation, error) {
	ctx, err := s.e.BankWide(ctx, rc, "list the bank's operations", bankID, plugin.ListOperations)
	if err != nil {
		return 0, nil, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return 0, nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer c.Release()
	where := []string{"bank_id = $1"}
	params := []any{bankID}
	if o.Status != "" {
		where = append(where, fmt.Sprintf("status = $%d", len(params)+1))
		params = append(params, o.Status)
	}
	if o.Type != "" {
		where = append(where, fmt.Sprintf("operation_type = $%d", len(params)+1))
		params = append(params, o.Type)
	}
	if o.ExcludeParents {
		where = append(where, `NOT (result_metadata::jsonb @> '{"is_parent": true}'::jsonb)`)
	}
	whereClause := strings.Join(where, " AND ")
	table := s.table(ctx)
	var total int64
	if err := c.QueryRow(ctx, "SELECT COUNT(*) as total FROM "+table+" WHERE "+whereClause, params...).Scan(&total); err != nil {
		return 0, nil, err
	}
	if o.Offset == nil || !o.Offset.IsInt64() {
		return 0, nil, fmt.Errorf("invalid input for query argument $%d: %v (value out of int64 range)", len(params)+2, o.Offset)
	}
	rows, err := c.Query(ctx, fmt.Sprintf(`
                SELECT operation_id, operation_type, created_at, updated_at, claimed_at, completed_at,
                       status, error_message, result_metadata, retry_count, next_retry_at
                FROM %s
                WHERE %s
                ORDER BY created_at DESC
                LIMIT $%d OFFSET $%d
                `, table, whereClause, len(params)+1, len(params)+2), append(params, o.Limit, o.Offset.Int64())...)
	if err != nil {
		return 0, nil, err
	}
	recs, err := pg.CollectRecords(rows)
	if err != nil {
		return 0, nil, err
	}
	ops := make([]Operation, 0, len(recs))
	for _, r := range recs {
		op, err := listItem(r)
		if err != nil {
			return 0, nil, err
		}
		ops = append(ops, op)
	}
	return total, ops, nil
}

func listItem(r pg.Record) (Operation, error) {
	md, err := parseMetadata(r.Get("result_metadata").(string))
	if err != nil {
		return Operation{}, err
	}
	typ := r.Get("operation_type").(string)
	op := Operation{
		ID:           r.Get("operation_id").(uuid.UUID).String(),
		Type:         typ,
		Details:      OperationDetails(typ, md),
		CreatedAt:    pg.IsoOrEmpty(r.Get("created_at")),
		UpdatedAt:    isoPtr(r.Get("updated_at")),
		StartedAt:    isoPtr(r.Get("claimed_at")),
		CompletedAt:  isoPtr(r.Get("completed_at")),
		Status:       r.Get("status").(string),
		ErrorMessage: strPtr(r.Get("error_message")),
		NextRetryAt:  isoPtr(r.Get("next_retry_at")),
	}
	items, ok := md.Get("items_count")
	if !ok {
		items = int64(0)
	}
	if op.ItemsCount, err = reqInt("items_count", items); err != nil {
		return op, err
	}
	if op.DocumentID, err = optStr("document_id", get(md, "document_id")); err != nil {
		return op, err
	}
	if op.Filename, err = optStr("filename", get(md, "original_filename")); err != nil {
		return op, err
	}
	if op.MentalModelID, err = optStr("mental_model_id", get(md, "mental_model_id")); err != nil {
		return op, err
	}
	if n, ok := r.Get("retry_count").(int64); ok {
		op.RetryCount = n
	}
	op.Progress, err = progressOf(md)
	return op, err
}

func isoPtr(v any) *string {
	if s, ok := pg.Iso(v).(string); ok {
		return &s
	}
	return nil
}

func strPtr(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}
