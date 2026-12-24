// Package backlog keeps the gauges of waiting work up to date (HINDSIGHT_API_METRICS_BACKLOG_ENABLED).
package backlog

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

const refreshInterval = 30 * time.Second

// Run counts the backlog now and every 30 seconds until ctx is done.
func Run(ctx context.Context, p *pool.Pool, store *pg.Store, r *metrics.Registry) {
	t := time.NewTicker(refreshInterval)
	defer t.Stop()
	for {
		if b, err := Count(ctx, p, store, r.PerBank()); err != nil {
			slog.DebugContext(ctx, "Backlog metrics refresh failed", "error", err)
		} else {
			r.SetBacklog(b)
		}
		select {
		case <-t.C:
		case <-ctx.Done():
			return
		}
	}
}

// Count counts every schema that holds Hindsight's tables; a count that fails is left out.
func Count(ctx context.Context, p *pool.Pool, store *pg.Store, perBank bool) (metrics.Backlog, error) {
	var b metrics.Backlog
	c, err := p.Acquire(ctx)
	if err != nil {
		return b, err
	}
	defer c.Release()
	rows, err := c.Query(ctx, "SELECT table_schema::text FROM information_schema.tables WHERE table_name = 'memory_units'")
	if err != nil {
		return b, err
	}
	schemas, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return b, err
	}
	for _, schema := range schemas {
		ops, err := operations(ctx, c.Conn, schema, perBank)
		if err != nil {
			slog.DebugContext(ctx, "Async-ops queue query failed for schema "+schema, "error", err)
		}
		b.Operations = append(b.Operations, ops...)
		sctx := fq.WithSchema(ctx, schema)
		for _, m := range []struct {
			count func(context.Context, *tx.Conn, bool) (map[string]int, error)
			into  *[]metrics.MemoryCount
		}{{store.CountConsolidationBacklog, &b.Unconsolidated}, {store.CountConsolidationFailed, &b.FailedConsolidated}} {
			counts, err := m.count(sctx, c.Conn, perBank)
			if err != nil {
				slog.DebugContext(ctx, "Consolidation backlog query failed for schema "+schema, "error", err)
				continue
			}
			for bank, n := range counts {
				*m.into = append(*m.into, metrics.MemoryCount{Schema: schema, BankID: bank, N: n})
			}
		}
	}
	return b, nil
}

func operations(ctx context.Context, c *tx.Conn, schema string, perBank bool) ([]metrics.OperationCount, error) {
	bank, group := "''", ""
	if perBank {
		bank, group = "bank_id", ", bank_id"
	}
	rows, err := c.Query(ctx, "SELECT COALESCE(NULLIF(operation_type, ''), 'unknown'), status, "+bank+", COUNT(*) FROM "+
		fq.TableExplicit("async_operations", schema)+
		" WHERE status IN ('pending', 'processing', 'failed') GROUP BY 1, status"+group)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (metrics.OperationCount, error) {
		o := metrics.OperationCount{Schema: schema}
		err := row.Scan(&o.Type, &o.Status, &o.BankID, &o.N)
		return o, err
	})
}
