package pg

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

// CountConsolidationBacklog is the source memories of the current schema still queued for consolidation,
// by bank, or as one count under "".
func (s *Store) CountConsolidationBacklog(ctx context.Context, c *tx.Conn, perBank bool) (map[string]int, error) {
	return s.countSources(ctx, c, "consolidated_at IS NULL AND consolidation_failed_at IS NULL", perBank)
}

// CountConsolidationFailed is CountConsolidationBacklog for the memories whose consolidation failed for good.
func (s *Store) CountConsolidationFailed(ctx context.Context, c *tx.Conn, perBank bool) (map[string]int, error) {
	return s.countSources(ctx, c, "consolidation_failed_at IS NOT NULL", perBank)
}

// countSources reads through the partial indexes; without statistics the planner would scan the table.
func (s *Store) countSources(ctx context.Context, c *tx.Conn, where string, perBank bool) (map[string]int, error) {
	bank, group := "''", ""
	if perBank {
		bank, group = "bank_id", " GROUP BY bank_id"
	}
	out := map[string]int{}
	err := c.Transaction(ctx, func(ctx context.Context) error {
		if _, err := c.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
			return err
		}
		rows, err := c.Query(ctx, "SELECT "+bank+", COUNT(*) FROM "+s.Table(ctx, "memory_units")+
			" WHERE "+where+" AND fact_type IN ('experience', 'world')"+group)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var n int
			if err := rows.Scan(&id, &n); err != nil {
				return err
			}
			out[id] = n
		}
		return rows.Err()
	})
	return out, err
}
