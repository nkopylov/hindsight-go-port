package pg

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

// MemoryHead is a live memory's fact type and current source ids (canonical strings).
type MemoryHead struct {
	FactType        string
	SourceMemoryIDs []string
}

// ObservationHead is the live memory's head, or nil when the bank has no such live memory.
func (s *Store) ObservationHead(ctx context.Context, c *tx.Conn, bankID string, unitID uuid.UUID) (*MemoryHead, error) {
	rows, err := c.Query(ctx, fmt.Sprintf(`
        SELECT fact_type, source_memory_ids
        FROM %s
        WHERE id = $1 AND bank_id = $2
        `, s.Table(ctx, "memory_units")), unitID, bankID)
	if err != nil {
		return nil, err
	}
	recs, err := CollectRecords(rows)
	if err != nil || len(recs) == 0 {
		return nil, err
	}
	return &MemoryHead{FactType: recs[0].Get("fact_type").(string), SourceMemoryIDs: stringArray(recs[0].Get("source_memory_ids"))}, nil
}

// SourceFact is the text, fact type and context of one memory.
type SourceFact struct {
	ID, Text, FactType string
	Context            *string
}

// SourceFactSummaries reads the given live memories that exist, in any bank, in the order the
// database returns them.
func (s *Store) SourceFactSummaries(ctx context.Context, c *tx.Conn, unitIDs []uuid.UUID) ([]SourceFact, error) {
	rows, err := c.Query(ctx, fmt.Sprintf(`
        SELECT id, text, fact_type, context
        FROM %s
        WHERE id = ANY($1::uuid[])
        `, s.Table(ctx, "memory_units")), idTexts(unitIDs))
	if err != nil {
		return nil, err
	}
	recs, err := CollectRecords(rows)
	if err != nil {
		return nil, err
	}
	out := make([]SourceFact, len(recs))
	for i, r := range recs {
		out[i] = SourceFact{ID: r.Get("id").(uuid.UUID).String(), Text: r.Get("text").(string),
			FactType: r.Get("fact_type").(string), Context: optString(r.Get("context"))}
	}
	return out, nil
}
