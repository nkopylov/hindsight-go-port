package stats

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Cache is the table-backed TTL cache of the stats payload, shared by every process on the
// schema. Every database touch is best-effort: a failure computes without caching. A TTL ≤ 0
// disables it.
type Cache struct {
	e   *engine.Engine
	ttl float64
}

func NewCache(e *engine.Engine, ttlSeconds float64) *Cache { return &Cache{e: e, ttl: ttlSeconds} }

func (c *Cache) Enabled() bool { return c.ttl > 0 }

func qualified(schema, table string) string {
	if schema == "" {
		return table
	}
	return fq.Quote(schema) + "." + table
}

// GetOrLoad returns the bank's fresh cached payload, or runs load and stores its result while the
// bank counted still exists. forceRefresh ignores the cached row.
func (c *Cache) GetOrLoad(ctx context.Context, schema, bankID string, load func(context.Context) (*pyjson.OrderedMap, error), forceRefresh bool) (*pyjson.OrderedMap, error) {
	if !c.Enabled() {
		return load(ctx)
	}
	var started time.Time
	var payload *string
	err := c.withConn(ctx, func(conn *tx.Conn) error {
		return conn.QueryRow(ctx, "SELECT now() AS started, (SELECT payload::text FROM "+qualified(schema, "bank_stats_cache")+" WHERE bank_id = $1 "+
			"AND computed_at > now() - make_interval(secs => $2::double precision)) AS payload", bankID, c.ttl).Scan(&started, &payload)
	})
	if err != nil {
		slog.DebugContext(ctx, fmt.Sprintf("bank_stats_cache read failed for %s.%s (%v); computing uncached", schema, bankID, err))
		return load(ctx)
	}
	if payload != nil && !forceRefresh {
		v, err := pyjson.LoadsString(*payload)
		if err != nil {
			return nil, err
		}
		m, ok := v.(*pyjson.OrderedMap)
		if !ok {
			return nil, errors.New("bank_stats_cache payload is not an object")
		}
		return m, nil
	}
	value, err := load(ctx)
	if err != nil {
		return nil, err
	}
	err = c.withConn(ctx, func(conn *tx.Conn) error {
		text, err := pyjson.Dumps(value, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return err
		}
		_, err = conn.Exec(ctx, "INSERT INTO "+qualified(schema, "bank_stats_cache")+" (bank_id, payload, computed_at) SELECT $1, $2::jsonb, now() "+
			"WHERE EXISTS (SELECT 1 FROM "+qualified(schema, "banks")+" WHERE bank_id = $1 AND created_at <= $3) "+
			"ON CONFLICT (bank_id) DO UPDATE SET payload = EXCLUDED.payload, computed_at = now()", bankID, text, started)
		return err
	})
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("bank_stats_cache write failed for %s.%s (%v)", schema, bankID, err))
	}
	return value, nil
}

// Invalidate drops the bank's cached row so the next read recomputes.
func (c *Cache) Invalidate(ctx context.Context, schema, bankID string) {
	if !c.Enabled() {
		return
	}
	err := c.withConn(ctx, func(conn *tx.Conn) error {
		_, err := conn.Exec(ctx, "DELETE FROM "+qualified(schema, "bank_stats_cache")+" WHERE bank_id = $1", bankID)
		return err
	})
	if err != nil {
		slog.DebugContext(ctx, fmt.Sprintf("bank_stats_cache invalidate failed for %s.%s (%v)", schema, bankID, err))
	}
}
