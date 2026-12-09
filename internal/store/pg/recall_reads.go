package pg

import (
	"context"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// documentTagsBatch is how many document ids one documents read binds.
const documentTagsBatch = 1000

const storedMemoryColumns = `
    id, text, fact_type, context, document_id, chunk_id, tags, metadata,
    proof_count, event_date, occurred_start, occurred_end, mentioned_at,
    created_at, updated_at, source_memory_ids, consolidated_at, observation_scopes
`

// RecallChunksSQL reads the chunks by chunk_id; it is not bank-scoped, chunk ids are.
func (s *Store) RecallChunksSQL(ctx context.Context, chunkIDs []string) Statement {
	return Statement{SQL: `
            SELECT chunk_id, chunk_text, chunk_index, document_id
            FROM ` + s.Table(ctx, "chunks") + `
            WHERE chunk_id = ANY($1::text[])
            `, Args: []any{chunkIDs}}
}

// ObservationChunkIDsSQL reads the chunk ids of each observation's source memories, grouped by
// observation in the order of observationIDs.
func (s *Store) ObservationChunkIDsSQL(ctx context.Context, observationIDs []string) Statement {
	mu := s.Table(ctx, "memory_units")
	return Statement{SQL: `
                SELECT obs.id AS obs_id, mu.chunk_id
                FROM ` + mu + ` obs
                JOIN ` + mu + ` mu
                  ON mu.id = ANY(obs.source_memory_ids)
                WHERE obs.id = ANY($1::uuid[])
                  AND mu.chunk_id IS NOT NULL
                ORDER BY array_position($1::uuid[], obs.id)
                `, Args: []any{observationIDs}}
}

// ObservationSourcesSQL reads each observation's source_memory_ids in the order of
// observationIDs.
func (s *Store) ObservationSourcesSQL(ctx context.Context, observationIDs []string) Statement {
	return Statement{SQL: "SELECT id, source_memory_ids FROM " + s.Table(ctx, "memory_units") + " " +
		"WHERE id = ANY($1::uuid[]) AND fact_type = 'observation' " +
		"ORDER BY array_position($1::uuid[], id)", Args: []any{observationIDs}}
}

// SourceFactsSQL reads the display columns of the bank's units in unitIDs.
func (s *Store) SourceFactsSQL(ctx context.Context, bankID string, unitIDs []string) Statement {
	return Statement{SQL: "SELECT id, text, fact_type, context, occurred_start, occurred_end, " +
		"mentioned_at, document_id, chunk_id, tags, metadata " +
		"FROM " + s.Table(ctx, "memory_units") + " WHERE id = ANY($1::uuid[]) AND bank_id = $2",
		Args: []any{unitIDs, bankID}}
}

// EntityMapSQL reads the entity postings of unitIDs (observations inherit their sources'); no
// statement for no units.
func (s *Store) EntityMapSQL(ctx context.Context, unitIDs []string) (Statement, bool) {
	if len(unitIDs) == 0 {
		return Statement{}, false
	}
	return Statement{SQL: s.EntityRowsForUnitsSQL(ctx, 1), Args: []any{unitIDs}}, true
}

// GetMemoriesSQL reads the bank's stored memories in unitIDs; no statement for no units.
func (s *Store) GetMemoriesSQL(ctx context.Context, bankID string, unitIDs []string) (Statement, bool) {
	if len(unitIDs) == 0 {
		return Statement{}, false
	}
	return Statement{SQL: `
        SELECT ` + storedMemoryColumns + `
        FROM ` + s.Table(ctx, "memory_units") + `
        WHERE bank_id = $1 AND id = ANY($2::uuid[])
        `, Args: []any{bankID, unitIDs}}, true
}

func (f RecallFilter) filterActive() bool { return tags.FilterActive(f.Tags, f.TagsMatch, f.TagGroups) }

// VisibleDocumentsSQL reads the tags of the distinct non-empty documentIDs, sorted and in batches
// of documentTagsBatch, so the caller can apply f to them; nothing when f filters nothing.
func (s *Store) VisibleDocumentsSQL(ctx context.Context, bankID string, documentIDs []string, f RecallFilter) []Statement {
	ids := make([]string, 0, len(documentIDs))
	for _, d := range documentIDs {
		if d != "" {
			ids = append(ids, d)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) == 0 || !f.filterActive() {
		return nil
	}
	sql := "SELECT id, tags FROM " + s.Table(ctx, "documents") + " WHERE id = ANY($1) AND bank_id = $2"
	var out []Statement
	for start := 0; start < len(ids); start += documentTagsBatch {
		out = append(out, Statement{SQL: sql, Args: []any{ids[start:min(start+documentTagsBatch, len(ids))], bankID}})
	}
	return out
}
