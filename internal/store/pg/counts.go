package pg

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// maxLinksPerEntity caps the derived entity links of one unit per shared entity.
const maxLinksPerEntity = 10

// countsByKey reads (key, count) rows into a dict in row order.
func countsByKey(rows pgx.Rows) (*pyjson.OrderedMap, error) {
	defer rows.Close()
	out := pyjson.NewOrderedMap()
	for rows.Next() {
		var k string
		var n int64
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out.Set(k, n)
	}
	return out, rows.Err()
}

// CountMemories is the live memory count per fact_type, in the order of the GROUP BY.
func (s *Store) CountMemories(ctx context.Context, c *tx.Conn, bankID string) (*pyjson.OrderedMap, error) {
	rows, err := c.Query(ctx, `
        SELECT fact_type, COUNT(*) as count
        FROM `+s.Table(ctx, "memory_units")+`
        WHERE bank_id = $1
        GROUP BY fact_type
        `, bankID)
	if err != nil {
		return nil, err
	}
	return countsByKey(rows)
}

// LinkCounts is {link_type: count} of the bank's stored links in the order of the GROUP BY, plus
// the derived "entity" count when it is positive.
func (s *Store) LinkCounts(ctx context.Context, c *tx.Conn, bankID string) (*pyjson.OrderedMap, error) {
	rows, err := c.Query(ctx, `
        SELECT link_type, COUNT(*) as count
        FROM `+s.Table(ctx, "memory_links")+`
        WHERE bank_id = $1
        GROUP BY link_type
        `, bankID)
	if err != nil {
		return nil, err
	}
	counts, err := countsByKey(rows)
	if err != nil {
		return nil, err
	}
	var entity int64
	err = c.QueryRow(ctx, `
        WITH per_entity AS (
            SELECT ue.entity_id, COUNT(*) AS n
            FROM `+s.Table(ctx, "unit_entities")+` ue
            JOIN `+s.Table(ctx, "memory_units")+` mu ON mu.id = ue.unit_id
            WHERE mu.bank_id = $1
            GROUP BY ue.entity_id
        )
        -- Each of the n units sharing an entity links to up to LEAST(n - 1, cap) others.
        SELECT COALESCE(SUM(n * LEAST(n - 1, $2)), 0)::bigint AS count
        FROM per_entity
        `, bankID, maxLinksPerEntity).Scan(&entity)
	if err != nil {
		return nil, err
	}
	if entity > 0 {
		counts.Set("entity", entity)
	}
	return counts, nil
}

// Freshness is the bank's last consolidation, its write watermark and the facts consolidation
// will still pick up (pending) or gave up on (failed); the two counts are disjoint.
type Freshness struct {
	LastConsolidatedAt, LastMemoryWriteAt *time.Time
	Pending, Failed                       int64
}

// ConsolidationFreshness reads Freshness in one scan of the bank's memories.
func (s *Store) ConsolidationFreshness(ctx context.Context, c *tx.Conn, bankID string) (Freshness, error) {
	var f Freshness
	var pending, failed *int64
	err := c.QueryRow(ctx, `
        SELECT
            MAX(consolidated_at) AS last_consolidated_at,
            MAX(updated_at) AS last_memory_write_at,
            COUNT(*) FILTER (
                WHERE consolidated_at IS NULL
                  AND consolidation_failed_at IS NULL
                  AND fact_type IN ('experience', 'world')
            ) AS pending,
            COUNT(*) FILTER (WHERE consolidation_failed_at IS NOT NULL AND fact_type IN ('experience', 'world')) AS failed
        FROM `+s.Table(ctx, "memory_units")+`
        WHERE bank_id = $1
        `, bankID).Scan(&f.LastConsolidatedAt, &f.LastMemoryWriteAt, &pending, &failed)
	if err != nil {
		return Freshness{}, err
	}
	for _, t := range []**time.Time{&f.LastConsolidatedAt, &f.LastMemoryWriteAt} {
		if *t != nil {
			u := (*t).UTC()
			*t = &u
		}
	}
	if pending != nil {
		f.Pending = *pending
	}
	if failed != nil {
		f.Failed = *failed
	}
	return f, nil
}

// CountBankDocuments is how many documents the bank holds.
func (s *Store) CountBankDocuments(ctx context.Context, c *tx.Conn, bankID string) (int64, error) {
	var n int64
	err := c.QueryRow(ctx, "SELECT COUNT(*) as count FROM "+s.Table(ctx, "documents")+" WHERE bank_id = $1", bankID).Scan(&n)
	return n, err
}

// TimeseriesRow is one (bucket, fact_type) count; Bucket is the truncated UTC wall time.
type TimeseriesRow struct {
	Bucket   time.Time
	FactType string
	Count    int64
}

// MemoriesTimeseries buckets the bank's memories since since by timeField truncated to trunc and
// by fact_type, ordered by bucket. timeField and trunc are interpolated: callers whitelist them.
// Event-time fields fall back to created_at per row.
func (s *Store) MemoriesTimeseries(ctx context.Context, c *tx.Conn, bankID, timeField, trunc string, since time.Time, groups []tags.Group) ([]TimeseriesRow, error) {
	bucketExpr := timeField
	if timeField != "created_at" {
		bucketExpr = "COALESCE(" + timeField + ", created_at)"
	}
	window := bucketExpr + " >= $2"
	if timeField == "created_at" {
		// updated_at is never earlier than created_at; the extra bound lets the planner use the updated_at index.
		window += " AND updated_at >= $2"
	}
	gc, err := tags.GroupsWhereClause(groups, 3, "")
	if err != nil {
		return nil, err
	}
	rows, err := c.Query(ctx, `
        SELECT date_trunc('`+trunc+`', `+bucketExpr+` AT TIME ZONE 'UTC') AS bucket,
               fact_type, COUNT(*) AS count
        FROM `+s.Table(ctx, "memory_units")+`
        WHERE bank_id = $1 AND `+window+` `+gc.SQL+`
        GROUP BY bucket, fact_type
        ORDER BY bucket
        `, append([]any{bankID, since}, gc.Params...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TimeseriesRow
	for rows.Next() {
		var r TimeseriesRow
		if err := rows.Scan(&r.Bucket, &r.FactType, &r.Count); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
