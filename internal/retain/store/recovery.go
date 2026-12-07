package store

import (
	"context"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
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
