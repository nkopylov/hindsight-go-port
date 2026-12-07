package pg

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

// ListBankRows is every bank matching whereClause (on alias b) with its document and memory
// write watermarks, by bank_id.
func (s *Store) ListBankRows(ctx context.Context, c *tx.Conn, whereClause string, params ...any) ([]Record, error) {
	rows, err := c.Query(ctx, `
            SELECT
                b.bank_id, b.name, b.disposition, b.mission,
                b.created_at, b.updated_at,
                d.last_document_at,
                d.last_document_write_at,
                `+"(SELECT MAX(m.updated_at) FROM "+s.Table(ctx, "memory_units")+" m WHERE m.bank_id = b.bank_id)"+` AS last_fact_at
            FROM `+s.Table(ctx, "banks")+` b
            LEFT JOIN (
                SELECT bank_id,
                       MAX(created_at) AS last_document_at,
                       MAX(updated_at) AS last_document_write_at
                FROM `+s.Table(ctx, "documents")+`
                GROUP BY bank_id
            ) d ON d.bank_id = b.bank_id
            `+whereClause+`
            ORDER BY b.bank_id
            `, params...)
	if err != nil {
		return nil, err
	}
	return CollectRecords(rows)
}

// BankFactCounts is the number of memory_units rows of each named bank that has any.
func (s *Store) BankFactCounts(ctx context.Context, c *tx.Conn, bankIDs []string) (map[string]int64, error) {
	rows, err := c.Query(ctx, `
            SELECT bank_id, COUNT(*) AS fact_count
            FROM `+s.Table(ctx, "memory_units")+`
            WHERE bank_id = ANY($1)
            GROUP BY bank_id
            `, bankIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var n int64
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// BankProfileSQL reads one bank's name, disposition and mission from the banks table.
func BankProfileSQL(banks string) string {
	return `
        SELECT name, disposition, mission
        FROM ` + banks + ` WHERE bank_id = $1
        `
}

// BankExistsSQL probes the banks table for one bank row.
func BankExistsSQL(banks string) string {
	return "SELECT 1 FROM " + banks + " WHERE bank_id = $1"
}

// BankAliasTargetSQL reads the bank an alias names from the bank_aliases table.
func BankAliasTargetSQL(aliases string) string {
	return "SELECT bank_id FROM " + aliases + " WHERE alias = $1"
}
