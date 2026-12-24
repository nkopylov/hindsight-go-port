package banks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// DeleteResult counts what a bank delete or clear removed.
type DeleteResult struct {
	MemoryUnitsDeleted, EntitiesDeleted, DocumentsDeleted int64
	BankDeleted                                           bool
}

// DeleteFailedError is a bank delete whose transaction failed and rolled back.
type DeleteFailedError struct{ Err error }

func (e *DeleteFailedError) Error() string {
	return fmt.Sprintf("Failed to delete agent data: %s: %s", errorTypeName(e.Err), e.Err.Error())
}

func (e *DeleteFailedError) Unwrap() error { return e.Err }

func errorTypeName(err error) string {
	if pe, ok := err.(*pyval.Exception); ok {
		return pe.Class
	}
	return fmt.Sprintf("%T", err)
}

// DeleteBank removes every memory, entity and document of the bank and, with deleteProfile,
// its LLM request history, the bank row and its vector indexes. Without deleteProfile (a clear)
// the bank row, config and aliases stay.
func (s *Service) DeleteBank(ctx context.Context, rc *engine.RequestContext, bankID string, deleteProfile bool) (*DeleteResult, error) {
	ctx, err := s.beginDelete(ctx, rc, bankID)
	if err != nil {
		return nil, err
	}
	return s.deleteBank(ctx, rc, bankID, deleteProfile)
}

// DeleteKnowledgeBank is DeleteBank with deleteProfile for a knowledge bank.
func (s *Service) DeleteKnowledgeBank(ctx context.Context, rc *engine.RequestContext, bankID string) (*DeleteResult, error) {
	ctx, err := s.e.Authenticate(ctx, rc)
	if err != nil {
		return nil, err
	}
	return s.deleteBank(ctx, rc, bankID, true)
}

func (s *Service) deleteBank(ctx context.Context, rc *engine.RequestContext, bankID string, deleteProfile bool) (*DeleteResult, error) {
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	if _, err := c.Exec(ctx, "SET SESSION CHARACTERISTICS AS TRANSACTION READ WRITE"); err != nil {
		return nil, err
	}
	res := &DeleteResult{}
	var del deletedBank
	err = c.Transaction(ctx, func(ctx context.Context) error {
		if err := s.deleteBankRows(ctx, c.Conn, bankID, deleteProfile, res, &del); err != nil {
			return &DeleteFailedError{Err: err}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if del.internalID != "" {
		if err := retryWithBackoff(ctx, 7, 10, func(ctx context.Context) error {
			return schema.DropBankVectorIndexes(ctx, c.Conn, s.e.Names.Schema(ctx), del.internalID)
		}); err != nil {
			return nil, err
		}
	}
	prefix := s.bankStoragePrefix(ctx, bankID)
	prefixes := []string{prefix}
	if !deleteProfile {
		prefixes = []string{prefix + "documents/", prefix + "attachments/", prefix + "files/"}
	}
	s.DeleteFilesQuietly(ctx, del.legacyKeys, prefixes)
	s.InvalidateStats(ctx, bankID)
	if deleteProfile {
		s.Info.Invalidate(ctx, bankID)
		for _, a := range del.freedAliases {
			s.InvalidateAlias(ctx, a)
		}
	}
	if !deleteProfile && s.SubmitVectorIndexMaintenance != nil {
		s.SubmitVectorIndexMaintenance(ctx, rc, bankID)
	}
	return res, nil
}

// beginDelete authenticates and refuses knowledge banks, which have their own delete route.
func (s *Service) beginDelete(ctx context.Context, rc *engine.RequestContext, bankID string) (context.Context, error) {
	ctx, err := s.e.BankWide(ctx, rc, "delete or clear the bank", bankID, plugin.DeleteBank)
	if err != nil {
		return ctx, err
	}
	kind, err := s.Kind(ctx, bankID)
	if err != nil {
		return ctx, err
	}
	if kind != nil && *kind == "knowledge" {
		return ctx, &engine.ErrValidation{Status: 400,
			Reason: fmt.Sprintf("'%s' is a knowledge bank; delete it through /v1/default/knowledge-banks", bankID)}
	}
	return ctx, nil
}

type deletedBank struct {
	legacyKeys, freedAliases []string
	internalID               string
}

func (s *Service) deleteBankRows(ctx context.Context, c *tx.Conn, bankID string, deleteProfile bool, res *DeleteResult, out *deletedBank) error {
	var present string
	err := c.QueryRow(ctx, "SELECT bank_id FROM "+s.e.Names.Table(ctx, "banks")+" WHERE bank_id = $1 FOR NO KEY UPDATE", bankID).Scan(&present)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	counts, err := s.store.CountBankContents(ctx, c, bankID)
	if err != nil {
		return err
	}
	if out.legacyKeys, err = s.store.PurgeBankRows(ctx, c, bankID); err != nil {
		return err
	}
	res.MemoryUnitsDeleted, res.EntitiesDeleted, res.DocumentsDeleted = counts.MemoryUnits, counts.Entities, counts.Documents
	if !deleteProfile {
		return nil
	}
	llm := s.e.Names.Table(ctx, "llm_requests")
	if _, err := c.Exec(ctx, "WITH target AS MATERIALIZED (SELECT id FROM "+llm+" WHERE bank_id = $1 ORDER BY id FOR UPDATE) "+
		"DELETE FROM "+llm+" t USING target WHERE t.id = target.id", bankID); err != nil {
		return err
	}
	rows, err := c.Query(ctx, "SELECT alias FROM "+s.e.Names.Table(ctx, "bank_aliases")+" WHERE bank_id = $1", bankID)
	if err != nil {
		return err
	}
	if out.freedAliases, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return err
	}
	var id uuid.UUID
	err = c.QueryRow(ctx, "DELETE FROM "+s.e.Names.Table(ctx, "banks")+" WHERE bank_id = $1 RETURNING internal_id", bankID).Scan(&id)
	switch {
	case err == nil:
		out.internalID = id.String()
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	res.BankDeleted = true
	return nil
}

// InvalidateStats drops the bank's cached stats; a failure is logged.
func (s *Service) InvalidateStats(ctx context.Context, bankID string) {
	if s.e.Config.Static.BankStatsCacheTTLSeconds <= 0 {
		return
	}
	c, err := s.acquire(ctx)
	if err == nil {
		_, err = c.Exec(ctx, "DELETE FROM "+fq.Quote(s.e.Names.Schema(ctx))+".bank_stats_cache WHERE bank_id = $1", bankID)
		c.Release()
	}
	if err != nil {
		slog.DebugContext(ctx, fmt.Sprintf("bank_stats_cache invalidate failed for %s.%s (%v)", s.e.Names.Schema(ctx), bankID, err))
	}
}

// retryWithBackoff is pool.Retry with its own retry count and delay cap.
func retryWithBackoff(ctx context.Context, maxRetries int, maxDelay float64, fn func(ctx context.Context) error) error {
	var last error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		err := fn(ctx)
		if err == nil {
			return nil
		}
		if !pool.IsRetryable(err) || ctx.Err() != nil {
			return err
		}
		last = err
		if attempt == maxRetries {
			slog.Error(fmt.Sprintf("Database operation failed after %d attempts: %v", maxRetries+1, err))
			break
		}
		ceil := min(0.5*float64(int(1)<<attempt), maxDelay)
		delay := time.Duration((ceil/2 + rand.Float64()*ceil/2) * float64(time.Second))
		slog.Warn(fmt.Sprintf("Database operation failed (attempt %d/%d): %v. Retrying in %.1fs...", attempt+1, maxRetries+1, err, delay.Seconds()))
		t := time.NewTimer(delay)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		}
	}
	return last
}
