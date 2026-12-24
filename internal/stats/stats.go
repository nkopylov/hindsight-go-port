// Package stats is the bank statistics surface: the stats payload and its table-backed cache, the
// memories timeseries and the tag listing.
package stats

import (
	"context"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// mmRefreshPausedSQL selects the mental models the automatic refresh triggers skip.
const mmRefreshPausedSQL = "last_refresh_failed_at IS NOT NULL AND (last_refreshed_at IS NULL OR last_refresh_failed_at > last_refreshed_at)"

// Service runs the statistics endpoints over the engine's pool.
type Service struct {
	e     *engine.Engine
	banks *banks.Service
	store *pg.Store
	Cache *Cache
}

func New(e *engine.Engine, b *banks.Service) *Service {
	return &Service{e: e, banks: b, store: pg.New(e.Names), Cache: NewCache(e, e.Config.Static.BankStatsCacheTTLSeconds)}
}

func (s *Service) withConn(ctx context.Context, fn func(*tx.Conn) error) error {
	return withConn(ctx, s.e, fn)
}

func (c *Cache) withConn(ctx context.Context, fn func(*tx.Conn) error) error {
	return withConn(ctx, c.e, fn)
}

func withConn(ctx context.Context, e *engine.Engine, fn func(*tx.Conn) error) error {
	c, err := e.Pool.AcquireWithRetry(ctx, time.Duration(e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
	if err != nil {
		return err
	}
	defer c.Release()
	return fn(c.Conn)
}

// BankStats is the bank's statistics payload, from the cache unless forceRefresh. Its keys and
// value shapes are those the cache table holds, so a row written by either implementation reads
// back the same.
func (s *Service) BankStats(ctx context.Context, rc *engine.RequestContext, bankID string, forceRefresh bool) (*pyjson.OrderedMap, error) {
	ctx, err := s.e.BankWide(ctx, rc, "read the bank's statistics", bankID, plugin.GetBankStats)
	if err != nil {
		return nil, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return nil, err
	}
	return s.Cache.GetOrLoad(ctx, s.e.Names.Schema(ctx), bankID, func(ctx context.Context) (*pyjson.OrderedMap, error) {
		return s.computeBankStats(ctx, bankID)
	}, forceRefresh)
}

func isoOrNil(t *time.Time) any {
	if t == nil {
		return nil
	}
	return pyfmt.Isoformat(*t)
}

func (s *Service) computeBankStats(ctx context.Context, bankID string) (*pyjson.OrderedMap, error) {
	out := pyjson.NewOrderedMap()
	err := s.withConn(ctx, func(c *tx.Conn) error {
		nodeCounts, err := s.store.CountMemories(ctx, c, bankID)
		if err != nil {
			return err
		}
		linkCounts, err := s.store.LinkCounts(ctx, c, bankID)
		if err != nil {
			return err
		}
		rows, err := c.Query(ctx, `
                SELECT status, COUNT(*) as count
                FROM `+s.e.Names.Table(ctx, "async_operations")+`
                WHERE bank_id = $1
                GROUP BY status
                `, bankID)
		if err != nil {
			return err
		}
		ops := pyjson.NewOrderedMap()
		for rows.Next() {
			var status string
			var n int64
			if err := rows.Scan(&status, &n); err != nil {
				rows.Close()
				return err
			}
			ops.Set(status, n)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		totalDocuments, err := s.store.CountBankDocuments(ctx, c, bankID)
		if err != nil {
			return err
		}
		fresh, err := s.store.ConsolidationFreshness(ctx, c, bankID)
		if err != nil {
			return err
		}
		var paused int64
		if err := c.QueryRow(ctx, "SELECT COUNT(*) FROM "+s.e.Names.Table(ctx, "mental_models")+" WHERE bank_id = $1 AND "+mmRefreshPausedSQL, bankID).Scan(&paused); err != nil {
			return err
		}
		observations, ok := nodeCounts.Get("observation")
		if !ok {
			observations = int64(0)
		}
		out.Set("bank_id", bankID)
		out.Set("node_counts", nodeCounts)
		out.Set("link_counts", linkCounts)
		out.Set("link_counts_by_fact_type", pyjson.NewOrderedMap())
		out.Set("link_breakdown", []any{})
		out.Set("operations", ops)
		out.Set("total_documents", totalDocuments)
		out.Set("last_consolidated_at", isoOrNil(fresh.LastConsolidatedAt))
		out.Set("last_memory_write_at", isoOrNil(fresh.LastMemoryWriteAt))
		out.Set("pending_consolidation", fresh.Pending)
		out.Set("failed_consolidation", fresh.Failed)
		out.Set("total_observations", observations)
		out.Set("paused_mental_models", paused)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
