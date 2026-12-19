package store

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// Acquire takes a pool connection the way acquire_with_retry does.
func (s *Store) Acquire(ctx context.Context) (*pool.Conn, error) {
	return s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

// RecoveredDocumentID is result_metadata.document_ids[0] of the operation: the document id an
// earlier attempt of the same retain generated. ok is false when there is none.
func (s *Store) RecoveredDocumentID(ctx context.Context, operationID string) (id string, ok bool, err error) {
	op, err := operationUUID(operationID)
	if err != nil {
		return "", false, err
	}
	c, err := s.Acquire(ctx)
	if err != nil {
		return "", false, err
	}
	defer c.Release()
	var raw *string
	err = c.QueryRow(ctx, "SELECT result_metadata FROM "+s.OperationsTable(ctx)+" WHERE operation_id = $1", op.String()).Scan(&raw)
	if err != nil || raw == nil {
		return "", false, err
	}
	meta, err := pyjson.LoadsString(*raw)
	if err != nil {
		return "", false, err
	}
	m, isMap := meta.(*pyjson.OrderedMap)
	if !isMap || m.Len() == 0 {
		return "", false, nil
	}
	v, _ := m.Get("document_ids")
	l, _ := v.([]any)
	if len(l) == 0 {
		return "", false, nil
	}
	id, ok = l[0].(string)
	return id, ok, nil
}

// PersistDocumentID records documentID on the operation on a connection of its own.
func (s *Store) PersistDocumentID(ctx context.Context, operationID, documentID string) error {
	c, err := s.Acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	return PersistOperationDocumentID(ctx, c.Conn, s.OperationsTable(ctx), operationID, documentID)
}

// ReadDocumentBase is the stored body and hash an append builds on, read on a connection of its own.
func (s *Store) ReadDocumentBase(ctx context.Context, bankID, documentID string) (*pg.DocumentBase, error) {
	c, err := s.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return s.PG.ReadDocumentBase(ctx, c.Conn, bankID, documentID)
}

// DocumentUpdatedAt is the document row's updated_at read on a connection of its own; nil when
// there is no row.
func (s *Store) DocumentUpdatedAt(ctx context.Context, bankID, documentID string) (*time.Time, error) {
	c, err := s.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return s.PG.DocumentUpdatedAt(ctx, c.Conn, bankID, documentID)
}

// FactsAlreadyCommitted reports whether an earlier attempt of the operation committed the facts of
// documentID: listed in facts_committed_document_ids, or the legacy facts_committed flag of an
// operation with at most this one document.
func (s *Store) FactsAlreadyCommitted(ctx context.Context, operationID, documentID string) (bool, error) {
	op, err := operationUUID(operationID)
	if err != nil {
		return false, err
	}
	c, err := s.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer c.Release()
	var raw *string
	err = c.QueryRow(ctx, "SELECT result_metadata FROM "+s.OperationsTable(ctx)+" WHERE operation_id = $1", op.String()).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && raw == nil {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	meta, err := pyjson.LoadsString(*raw)
	if err != nil {
		return false, err
	}
	m, isMap := meta.(*pyjson.OrderedMap)
	if !isMap || m.Len() == 0 {
		return false, nil
	}
	list := func(key string) []any {
		v, _ := m.Get(key)
		l, _ := v.([]any)
		return l
	}
	committed, docs := list("facts_committed_document_ids"), list("document_ids")
	for _, d := range committed {
		if d == documentID {
			return true, nil
		}
	}
	flag, _ := m.Get("facts_committed")
	return pyval.Truthy(flag) && len(committed) == 0 && len(docs) <= 1, nil
}

// AppliedAppendOperations are those of the queued appends whose text the document's stored body
// already holds: documentID is in their appended_document_ids or facts_committed_document_ids.
func (s *Store) AppliedAppendOperations(ctx context.Context, operationIDs []string, documentID string) (map[string]bool, error) {
	var ids []string
	for _, id := range operationIDs {
		u, err := operationUUID(id)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(ids, u.String()) {
			ids = append(ids, u.String())
		}
	}
	applied := map[string]bool{}
	if len(ids) == 0 {
		return applied, nil
	}
	c, err := s.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	rows, err := c.Query(ctx, "SELECT operation_id, result_metadata FROM "+s.OperationsTable(ctx)+" WHERE operation_id = ANY($1)", ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var raw *string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if raw == nil {
			continue
		}
		meta, err := pyjson.LoadsString(*raw)
		if err != nil {
			return nil, err
		}
		m, _ := meta.(*pyjson.OrderedMap)
		if m == nil {
			continue
		}
		for _, key := range []string{"appended_document_ids", "facts_committed_document_ids"} {
			v, _ := m.Get(key)
			l, _ := v.([]any)
			if slices.Contains(l, any(documentID)) {
				applied[id.String()] = true
			}
		}
	}
	return applied, rows.Err()
}
