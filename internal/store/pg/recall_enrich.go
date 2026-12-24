package pg

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/budget"
)

func uuidText(v any) string {
	switch x := v.(type) {
	case uuid.UUID:
		return x.String()
	case string:
		return x
	}
	return fmt.Sprint(v)
}

// RecallObservationSourceIDs reads the bank's memories in unitIDs and returns the source ids of
// those that are observations (none: an empty list).
func (s *Store) RecallObservationSourceIDs(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string) (map[string][]string, error) {
	st, ok := s.GetMemoriesSQL(ctx, bankID, unitIDs)
	if !ok {
		return map[string][]string{}, nil
	}
	recs, err := fetchPrepared(ctx, c, st)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(recs))
	for _, r := range recs {
		if ft, _ := r.Get("fact_type").(string); ft == "observation" {
			out[uuidText(r.Get("id"))] = stringArray(r.Get("source_memory_ids"))
		}
	}
	return out, nil
}

// RecallObservationChunkIDs reads the chunk ids of each observation's sources, grouped by
// observation in the order of observationIDs.
func (s *Store) RecallObservationChunkIDs(ctx context.Context, c *tx.Conn, observationIDs []string) ([]budget.ObservationChunks, error) {
	recs, err := fetchRecall(ctx, c, s.ObservationChunkIDsSQL(ctx, observationIDs))
	if err != nil {
		return nil, err
	}
	var out []budget.ObservationChunks
	at := map[string]int{}
	for _, r := range recs {
		obs := uuidText(r.Get("obs_id"))
		cid, _ := r.Get("chunk_id").(string)
		i, ok := at[obs]
		if !ok {
			i = len(out)
			at[obs] = i
			out = append(out, budget.ObservationChunks{ObservationID: obs})
		}
		out[i].ChunkIDs = append(out[i].ChunkIDs, cid)
	}
	return out, nil
}

// RecallChunk is a chunk row of a recall's chunk read.
type RecallChunk struct {
	budget.ChunkRow
	DocumentID *string
}

// RecallChunks reads the chunks in chunkIDs by id.
func (s *Store) RecallChunks(ctx context.Context, c *tx.Conn, chunkIDs []string) (map[string]RecallChunk, error) {
	recs, err := fetchPrepared(ctx, c, s.RecallChunksSQL(ctx, chunkIDs))
	if err != nil {
		return nil, err
	}
	out := make(map[string]RecallChunk, len(recs))
	for _, r := range recs {
		id, _ := r.Get("chunk_id").(string)
		text, _ := r.Get("chunk_text").(string)
		idx, _ := r.Get("chunk_index").(int64)
		out[id] = RecallChunk{ChunkRow: budget.ChunkRow{Text: text, Index: int(idx)}, DocumentID: optString(r.Get("document_id"))}
	}
	return out, nil
}

// RecallDocumentsTags reads the tags of the bank's documents in documentIDs (sorted, distinct,
// non-empty, in batches); nothing is read when f filters nothing.
func (s *Store) RecallDocumentsTags(ctx context.Context, c *tx.Conn, bankID string, documentIDs []string, f RecallFilter) (map[string][]string, error) {
	out := map[string][]string{}
	for _, st := range s.VisibleDocumentsSQL(ctx, bankID, documentIDs, f) {
		recs, err := fetchPrepared(ctx, c, st)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			id, _ := r.Get("id").(string)
			out[id] = stringArray(r.Get("tags"))
		}
	}
	return out, nil
}

// RecallObservationSources reads each observation's source ids in the order of observationIDs;
// ids that are not observations are absent.
func (s *Store) RecallObservationSources(ctx context.Context, c *tx.Conn, observationIDs []string) ([]budget.ObservationSources, error) {
	recs, err := fetchPrepared(ctx, c, s.ObservationSourcesSQL(ctx, observationIDs))
	if err != nil {
		return nil, err
	}
	out := make([]budget.ObservationSources, 0, len(recs))
	for _, r := range recs {
		out = append(out, budget.ObservationSources{ObservationID: uuidText(r.Get("id")), SourceIDs: stringArray(r.Get("source_memory_ids"))})
	}
	return out, nil
}

// RecallSourceFacts reads the display columns of the bank's units in unitIDs, by id.
func (s *Store) RecallSourceFacts(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string) (map[string]*recall.RetrievalResult, error) {
	recs, err := fetchPrepared(ctx, c, s.SourceFactsSQL(ctx, bankID, unitIDs))
	if err != nil {
		return nil, err
	}
	out := make(map[string]*recall.RetrievalResult, len(recs))
	for _, r := range recs {
		res, err := retrievalFromRecord(r)
		if err != nil {
			return nil, err
		}
		out[res.ID] = res
	}
	return out, nil
}

// RecallEntity is one entity a unit names.
type RecallEntity struct {
	EntityID      string
	CanonicalName string
}

// RecallEntityMap reads the entities of unitIDs (observations inherit their sources'), each unit's
// list without repeats in canonical-name order (RP-3e), equal names in row order.
func (s *Store) RecallEntityMap(ctx context.Context, c *tx.Conn, unitIDs []string) (map[string][]RecallEntity, error) {
	out := map[string][]RecallEntity{}
	st, ok := s.EntityMapSQL(ctx, unitIDs)
	if !ok {
		return out, nil
	}
	recs, err := fetchPrepared(ctx, c, st)
	if err != nil {
		return nil, err
	}
	seen := make(map[[2]any]bool, len(recs))
	for _, r := range recs {
		pair := [2]any{r.Get("unit_id"), r.Get("entity_id")}
		if !seen[pair] {
			seen[pair] = true
			unit, eid := uuidText(pair[0]), uuidText(pair[1])
			name, _ := r.Get("canonical_name").(string)
			out[unit] = append(out[unit], RecallEntity{EntityID: eid, CanonicalName: name})
		}
	}
	for _, ents := range out {
		slices.SortStableFunc(ents, func(a, b RecallEntity) int { return strings.Compare(a.CanonicalName, b.CanonicalName) })
	}
	return out, nil
}
