package pg

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

// HasPendingConsolidation is whether the bank holds a world or experience fact consolidation
// will still pick up.
func (s *Store) HasPendingConsolidation(ctx context.Context, c *tx.Conn, bankID string) (bool, error) {
	var one int
	err := c.QueryRow(ctx, `
        SELECT 1 FROM `+s.Table(ctx, "memory_units")+`
        WHERE bank_id = $1
          AND consolidated_at IS NULL
          AND consolidation_failed_at IS NULL
          AND fact_type IN ('experience', 'world')
        ORDER BY created_at DESC
        LIMIT 1
        `, bankID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// LiveSourceIDs is LiveMemoryIDs for string ids, dropping those that do not parse: no row locks.
func (s *Store) LiveSourceIDs(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string) (map[string]bool, error) {
	parsed := make([]uuid.UUID, 0, len(unitIDs))
	for _, id := range unitIDs {
		if u, err := uuid.Parse(id); err == nil {
			parsed = append(parsed, u)
		}
	}
	return s.LiveMemoryIDs(ctx, c, bankID, parsed)
}

// LiveMemoryIDs are the ids among unitIDs still present in the bank's live memories.
func (s *Store) LiveMemoryIDs(ctx context.Context, c *tx.Conn, bankID string, unitIDs []uuid.UUID) (map[string]bool, error) {
	if len(unitIDs) == 0 {
		return map[string]bool{}, nil
	}
	rows, err := c.Query(ctx, "SELECT id FROM "+s.Table(ctx, "memory_units")+" WHERE bank_id = $1 AND id = ANY($2::uuid[])",
		bankID, uuidTexts(unitIDs))
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id.String()] = true
	}
	return out, nil
}
