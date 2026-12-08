package pg

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

const documentsTagsBatch = 1000

// DocumentsTags maps each of documentIDs that has a row in the bank to its tags (NULL reads as an
// empty list), read in groups of 1000 ids.
func (s *Store) DocumentsTags(ctx context.Context, c *tx.Conn, bankID string, documentIDs []string) (map[string][]string, error) {
	out := map[string][]string{}
	sql := "SELECT id, tags FROM " + s.Table(ctx, "documents") + " WHERE id = ANY($1) AND bank_id = $2"
	for start := 0; start < len(documentIDs); start += documentsTagsBatch {
		rows, err := c.Query(ctx, sql, documentIDs[start:min(start+documentsTagsBatch, len(documentIDs))], bankID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			var tags []string
			if err := rows.Scan(&id, &tags); err != nil {
				rows.Close()
				return nil, err
			}
			if tags == nil {
				tags = []string{}
			}
			out[id] = tags
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// AttachmentStorageKeys is where the documents' attachments are stored, distinct keys.
func (s *Store) AttachmentStorageKeys(ctx context.Context, c *tx.Conn, bankID string, documentIDs []string) ([]string, error) {
	rows, err := c.Query(ctx, "SELECT DISTINCT storage_key FROM "+s.Table(ctx, "attachments")+" "+
		"WHERE bank_id = $1 AND document_id = ANY($2::text[])", bankID, documentIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}
