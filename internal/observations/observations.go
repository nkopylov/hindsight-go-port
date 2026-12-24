// Package observations maintains a bank's observations: clearing them (all, or those built on one
// memory), requeueing facts whose consolidation failed, the scope histogram and the
// consolidation-strategy preview over it.
package observations

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/documents/history"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// strategyPreviewScopeCap is how many distinct scopes a strategy preview scans; past it the
// preview is incomplete and its counts are lower bounds.
const strategyPreviewScopeCap = 10_000

// Service runs the observation maintenance operations over the engine's pool.
type Service struct {
	e     *engine.Engine
	banks *banks.Service
	store *pg.Store
}

func New(e *engine.Engine, b *banks.Service) *Service {
	return &Service{e: e, banks: b, store: pg.New(e.Names)}
}

func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	return s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

// Clear deletes every observation of the bank with its history, requeues the bank's facts for
// consolidation and resets the bank's last consolidation time. It returns how many observations
// there were; nothing is queued.
func (s *Service) Clear(ctx context.Context, rc *engine.RequestContext, bankID string) (int64, error) {
	ctx, err := s.e.BankWide(ctx, rc, "clear the bank's observations", bankID, plugin.ClearObservations)
	if err != nil {
		return 0, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer c.Release()
	var n int64
	err = c.Transaction(ctx, func(ctx context.Context) error {
		var present string
		err := c.QueryRow(ctx, "SELECT bank_id FROM "+s.e.Names.Table(ctx, "banks")+" WHERE bank_id = $1 FOR NO KEY UPDATE", bankID).Scan(&present)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if n, err = s.store.ClearObservationsAndRequeue(ctx, c.Conn, bankID); err != nil {
			return err
		}
		if _, err := c.Exec(ctx, "DELETE FROM "+s.e.Names.Table(ctx, "observation_history")+" WHERE bank_id = $1", bankID); err != nil {
			return err
		}
		_, err = c.Exec(ctx, "UPDATE "+s.e.Names.Table(ctx, "banks")+" SET last_consolidated_at = NULL WHERE bank_id = $1", bankID)
		return err
	})
	if err != nil {
		return 0, err
	}
	s.banks.InvalidateStats(ctx, bankID)
	return n, nil
}

// Scopes pages the bank's distinct observation scopes, most populous first; 404 for a bank that
// was never created.
func (s *Service) Scopes(ctx context.Context, rc *engine.RequestContext, bankID string, limit, offset int) (pg.ScopeCounts, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.ListObservationScopes)
	if err != nil {
		return pg.ScopeCounts{}, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return pg.ScopeCounts{}, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return pg.ScopeCounts{}, err
	}
	defer c.Release()
	return s.store.ObservationScopeCounts(ctx, c.Conn, bankID, limit, offset, scope.Read)
}

// PreviewStrategies reports which of the bank's existing scopes each draft strategy would claim;
// strategies are the dumped strategy objects of the request. Nothing is written.
func (s *Service) PreviewStrategies(ctx context.Context, rc *engine.RequestContext, bankID string, strategies []any, sampleLimit int) (apiresp.ConsolidationStrategiesPreview, error) {
	listing, err := s.Scopes(ctx, rc, bankID, strategyPreviewScopeCap, 0)
	if err != nil {
		return apiresp.ConsolidationStrategiesPreview{}, err
	}
	scopes := make([]core.ScopeCount, len(listing.Scopes))
	for i, sc := range listing.Scopes {
		scopes[i] = core.ScopeCount{Tags: sc.Tags, Count: int(sc.Count)}
	}
	return core.PreviewStrategies(strategies, scopes, sampleLimit, listing.Total <= int64(len(scopes)))
}

// RetryFailed requeues the bank's facts whose consolidation failed for good and returns how many
// there were; no observation is deleted and nothing is queued.
func (s *Service) RetryFailed(ctx context.Context, rc *engine.RequestContext, bankID string) (int64, error) {
	ctx, err := s.e.BankWide(ctx, rc, "retry the bank's failed consolidation", bankID, plugin.RetryFailedConsolidation)
	if err != nil {
		return 0, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer c.Release()
	return s.store.RequeueFailedConsolidation(ctx, c.Conn, bankID)
}

// ClearForMemory deletes the observations built on one memory, requeues it and their surviving
// sources, and, when the bank auto-consolidates, queues a consolidation that carries an
// observations_cleared event for the memory's document. It returns the observations deleted.
func (s *Service) ClearForMemory(ctx context.Context, rc *engine.RequestContext, bankID, memoryID string) (int, error) {
	id, ok := operations.ParseUUID(memoryID)
	if !ok {
		return 0, &engine.ErrValue{Msg: fmt.Sprintf("Invalid memory_id: '%s' is not a valid UUID", memoryID)}
	}
	memoryID = id.String()
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.ClearObservationsForMemory)
	if err != nil {
		return 0, err
	}
	changes := history.NewObservationChanges()
	deleted := 0
	var clearedDoc *string
	c, err := s.acquire(ctx)
	if err != nil {
		return 0, err
	}
	err = c.Transaction(ctx, func(ctx context.Context) error {
		err := s.store.CheckMemoryWrite(ctx, c.Conn, scope, bankID, memoryID)
		if err != nil {
			return err
		}
		if deleted, err = s.store.DeleteStaleObservationsForMemories(ctx, c.Conn, bankID, []uuid.UUID{id}, changes); err != nil {
			return err
		}
		if err := s.store.RequeueSourceMemory(ctx, c.Conn, bankID, id); err != nil {
			return err
		}
		if deleted > 0 {
			found, err := s.store.GetMemories(ctx, c.Conn, bankID, []string{memoryID})
			if err != nil {
				return err
			}
			if len(found) > 0 {
				clearedDoc = found[0].DocumentID
			}
		}
		return nil
	})
	c.Release()
	if err != nil {
		return 0, err
	}
	cfg, err := s.e.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return 0, err
	}
	if pyval.Truthy(cfg.Get("enable_auto_consolidation")) {
		var events []history.Event
		if clearedDoc != nil && *clearedDoc != "" {
			ev := history.NewEvent(s.e.Clock, *clearedDoc, history.KindObservationsCleared)
			ev.FactID = &memoryID
			ev.ObservationsRemoved = history.SampleOf(changes.Removed.IDs())
			events = append(events, ev)
		}
		res, err := submit.Consolidation(ctx, s.e, rc, bankID, submit.ConsolidationOptions{})
		if err != nil {
			return 0, err
		}
		history.AppendOperationEvents(ctx, s.e, res.OperationID, events)
	}
	return deleted, nil
}
