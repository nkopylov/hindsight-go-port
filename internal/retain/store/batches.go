package store

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Operation is the result_metadata of a queued retain as extraction uses it (extract.Operation).
type Operation struct {
	Store *Store
	ID    string
}

// Batch is the state SaveBatch kept under key, nil without one.
func (o Operation) Batch(ctx context.Context, key string) (*pyjson.OrderedMap, error) {
	op, err := operationUUID(o.ID)
	if err != nil {
		return nil, err
	}
	c, err := o.Store.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	rows, err := c.Query(ctx, "SELECT result_metadata->'batches'->$2 FROM "+o.Store.OperationsTable(ctx)+" WHERE operation_id = $1", op.String(), key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var raw *string
	for rows.Next() {
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil || raw == nil {
		return nil, err
	}
	v, err := pyjson.LoadsString(*raw)
	m, _ := v.(*pyjson.OrderedMap)
	return m, err
}

// SaveBatch keeps the state under batches.<key>, and at the top level, where recovery and Hindsight look.
func (o Operation) SaveBatch(ctx context.Context, key string, state *pyjson.OrderedMap) error {
	text, err := dumps(state)
	if err != nil {
		return err
	}
	return o.update(ctx, "jsonb_set(result_metadata || $2::jsonb, '{batches}', "+
		"COALESCE(result_metadata->'batches', '{}'::jsonb) || jsonb_build_object($3::text, $2::jsonb))", text, key)
}

// ForgetBatch drops the state under batches.<key>.
func (o Operation) ForgetBatch(ctx context.Context, key string) error {
	return o.update(ctx, "result_metadata #- ARRAY['batches', $2::text]", key)
}

// SaveExtractionErrors replaces the extraction errors: a resumed batch counts all of its own again.
func (o Operation) SaveExtractionErrors(ctx context.Context, e operations.RetainExtractionErrors) error {
	text, err := dumps(e.ToMap())
	if err != nil {
		return err
	}
	return o.update(ctx, "COALESCE(result_metadata, '{}'::jsonb) || $2::jsonb", text)
}

func (o Operation) update(ctx context.Context, value string, args ...any) error {
	op, err := operationUUID(o.ID)
	if err != nil {
		return err
	}
	c, err := o.Store.Acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	_, err = c.Exec(ctx, "UPDATE "+o.Store.OperationsTable(ctx)+" SET result_metadata = "+value+
		", updated_at = now() WHERE operation_id = $1", append([]any{op.String()}, args...)...)
	return err
}
