package pg

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

// BankContentCounts is how many memories, entities and documents a bank holds.
type BankContentCounts struct {
	MemoryUnits, Entities, Documents int64
}

// CountBankContents counts a bank's memories, entities and documents.
func (s *Store) CountBankContents(ctx context.Context, c *tx.Conn, bankID string) (BankContentCounts, error) {
	var out BankContentCounts
	for _, q := range []struct {
		table string
		dst   *int64
	}{{"memory_units", &out.MemoryUnits}, {"entities", &out.Entities}, {"documents", &out.Documents}} {
		if err := c.QueryRow(ctx, "SELECT COUNT(*) FROM "+s.Table(ctx, q.table)+" WHERE bank_id = $1", bankID).Scan(q.dst); err != nil {
			return BankContentCounts{}, err
		}
	}
	return out, nil
}

// PurgeBankRows deletes every row the bank holds in the store's tables and its side tables; it
// returns the file keys stored before keys carried the tenant prefix, read before the rows go.
func (s *Store) PurgeBankRows(ctx context.Context, c *tx.Conn, bankID string) ([]string, error) {
	rows, err := c.Query(ctx, "SELECT storage_key FROM "+s.Table(ctx, "attachments")+" "+
		"WHERE bank_id = $1 AND storage_key NOT LIKE 'tenants/%' "+
		"UNION ALL SELECT file_storage_key FROM "+s.Table(ctx, "documents")+" "+
		"WHERE bank_id = $1 AND file_storage_key IS NOT NULL "+
		"AND file_storage_key NOT LIKE 'tenants/%'", bankID)
	if err != nil {
		return nil, err
	}
	legacy, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	for _, table := range []string{"documents", "attachments", "memory_units", "observation_history",
		"invalidated_memory_units", "entities", "graph_maintenance_queue", "entity_maintenance_queue"} {
		if _, err := c.Exec(ctx, "DELETE FROM "+s.Table(ctx, table)+" WHERE bank_id = $1", bankID); err != nil {
			return nil, err
		}
	}
	return legacy, nil
}
