package banks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// ClearMemoriesOfType deletes the bank's live and archived memories of one fact type, with the
// observations built on deleted source facts (and, for observations, the bank's observation
// history); the bank, its entities and documents stay. It returns the live memories deleted.
func (s *Service) ClearMemoriesOfType(ctx context.Context, rc *engine.RequestContext, bankID, factType string) (int64, error) {
	ctx, err := s.beginDelete(ctx, rc, bankID)
	if err != nil {
		return 0, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer c.Release()
	if _, err := c.Exec(ctx, "SET SESSION CHARACTERISTICS AS TRANSACTION READ WRITE"); err != nil {
		return 0, err
	}
	var count int64
	invalidated := 0
	err = c.Transaction(ctx, func(ctx context.Context) error {
		var present string
		err := c.QueryRow(ctx, "SELECT bank_id FROM "+s.e.Names.Table(ctx, "banks")+" WHERE bank_id = $1 FOR NO KEY UPDATE", bankID).Scan(&present)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return &DeleteFailedError{Err: err}
		}
		ids, n, err := s.store.BankMemoriesOfType(ctx, c.Conn, bankID, factType)
		if err != nil {
			return &DeleteFailedError{Err: err}
		}
		count = n
		if len(ids) > 0 {
			if invalidated, err = s.store.DeleteStaleObservationsForMemories(ctx, c.Conn, bankID, ids, nil); err != nil {
				return &DeleteFailedError{Err: err}
			}
		}
		if err := s.store.DeleteBankMemoriesOfType(ctx, c.Conn, bankID, factType, ids); err != nil {
			return &DeleteFailedError{Err: err}
		}
		if factType == "observation" {
			if _, err := c.Exec(ctx, "DELETE FROM "+s.e.Names.Table(ctx, "observation_history")+" WHERE bank_id = $1", bankID); err != nil {
				return &DeleteFailedError{Err: err}
			}
		}
		if len(ids) > 0 {
			more, err := s.store.DeleteStaleObservationsForMemories(ctx, c.Conn, bankID, ids, nil)
			if err != nil {
				return &DeleteFailedError{Err: err}
			}
			invalidated += more
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	s.InvalidateStats(ctx, bankID)
	if invalidated > 0 {
		cfg, err := s.e.Resolver.Resolve(ctx, bankID, true)
		if err != nil {
			return 0, err
		}
		if pyval.Truthy(cfg.Get("enable_auto_consolidation")) && s.SubmitConsolidation != nil {
			if err := s.SubmitConsolidation(ctx, rc, bankID); err != nil {
				slog.WarnContext(ctx, fmt.Sprintf("Failed to submit consolidation after bank deletion for bank %s: %v", bankID, err))
			}
		}
	}
	if s.SubmitVectorIndexMaintenance != nil {
		s.SubmitVectorIndexMaintenance(ctx, rc, bankID)
	}
	return count, nil
}
