package store

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// scanAllPage is the page size of a scan walked to its end.
const scanAllPage = 1000

func operationUUID(operationID string) (uuid.UUID, error) {
	id, err := uuid.Parse(operationID)
	if err != nil {
		return uuid.UUID{}, &engine.ErrValue{Msg: "badly formed hexadecimal UUID string"}
	}
	return id, nil
}

// PersistOperationDocumentID adds documentID to the operation's result_metadata.document_ids
// unless it is there; table is the async_operations table.
func PersistOperationDocumentID(ctx context.Context, c *tx.Conn, table, operationID, documentID string) error {
	return persistOperationListID(ctx, c, table, operationID, documentID, "document_ids")
}

// PersistAppendApplied records, in the transaction that writes the document's body, that the
// body holds the text of these queued appends (result_metadata.appended_document_ids), in id order.
func PersistAppendApplied(ctx context.Context, c *tx.Conn, table string, operationIDs []string, documentID string) error {
	ids := slices.Sorted(slices.Values(operationIDs))
	for _, id := range ids {
		if err := persistOperationListID(ctx, c, table, id, documentID, "appended_document_ids"); err != nil {
			return err
		}
	}
	return nil
}

func persistOperationListID(ctx context.Context, c *tx.Conn, table, operationID, documentID, listKey string) error {
	op, err := operationUUID(operationID)
	if err != nil {
		return err
	}
	ids, err := dumps([]any{documentID})
	if err != nil {
		return err
	}
	_, err = c.Exec(ctx, `
        UPDATE `+table+`
        SET result_metadata = jsonb_set(
            COALESCE(result_metadata, '{}'::jsonb),
            '{`+listKey+`}',
            CASE
                WHEN COALESCE(result_metadata->'`+listKey+`', '[]'::jsonb) @> $1::jsonb
                    THEN result_metadata->'`+listKey+`'
                ELSE COALESCE(result_metadata->'`+listKey+`', '[]'::jsonb) || $1::jsonb
            END,
            true
        ),
        updated_at = now()
        WHERE operation_id = $2
        `, ids, op.String())
	return err
}

// PersistFactsCommittedCheckpoint records the crash-recovery checkpoint of a streaming retain:
// facts_committed and unit_ids_count, and documentID added to facts_committed_document_ids.
func PersistFactsCommittedCheckpoint(ctx context.Context, c *tx.Conn, table, operationID, documentID string, unitIDsCount int) error {
	op, err := operationUUID(operationID)
	if err != nil {
		return err
	}
	cp := pyjson.NewOrderedMap()
	cp.Set("facts_committed", true)
	cp.Set("unit_ids_count", unitIDsCount)
	checkpoint, err := dumps(cp)
	if err != nil {
		return err
	}
	ids, err := dumps([]any{documentID})
	if err != nil {
		return err
	}
	_, err = c.Exec(ctx, `
        UPDATE `+table+`
        SET result_metadata = jsonb_set(
            result_metadata || $1::jsonb,
            '{facts_committed_document_ids}',
            CASE
                WHEN COALESCE(result_metadata->'facts_committed_document_ids', '[]'::jsonb) @> $2::jsonb
                    THEN result_metadata->'facts_committed_document_ids'
                ELSE COALESCE(result_metadata->'facts_committed_document_ids', '[]'::jsonb) || $2::jsonb
            END,
            true
        ),
        updated_at = now()
        WHERE operation_id = $3
        `, checkpoint, ids, op.String())
	return err
}

// WriteOperationProgress merges {"progress": snapshot} into the operation's result_metadata.
func WriteOperationProgress(ctx context.Context, c *tx.Conn, table, operationID string, snapshot *pyjson.OrderedMap) error {
	op, err := operationUUID(operationID)
	if err != nil {
		return err
	}
	m := pyjson.NewOrderedMap()
	m.Set("progress", snapshot)
	body, err := dumps(m)
	if err != nil {
		return err
	}
	_, err = c.Exec(ctx, "UPDATE "+table+" "+
		"SET result_metadata = COALESCE(result_metadata, '{}'::jsonb) || $2::jsonb, "+
		"updated_at = now() WHERE operation_id = $1", op.String(), body)
	return err
}

// PriorChunkDates is when each of a document's chunk texts was first retained, read before a
// re-extraction: ByHash maps a chunk content hash to the earliest mentioned_at of its facts;
// Fallback is for a chunk matching no stored text.
type PriorChunkDates struct {
	ByHash   map[string]time.Time
	Fallback *time.Time
}

// ForChunk is the first-retained date of a chunk with this hash.
func (p *PriorChunkDates) ForChunk(chunkHash string) *time.Time {
	if t, ok := p.ByHash[chunkHash]; ok {
		return &t
	}
	return p.Fallback
}

// LoadPriorChunkDates reads the document's stored chunks and experience/world facts. The fallback
// is the newest stored date when the stored body hash equals newContentHash, else nil.
func (s *Store) LoadPriorChunkDates(ctx context.Context, bankID, documentID, newContentHash string) (*PriorChunkDates, error) {
	c, err := s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
	if err != nil {
		return nil, err
	}
	defer c.Release()
	out := &PriorChunkDates{ByHash: map[string]time.Time{}}
	chunks, err := s.PG.LoadExistingChunks(ctx, c.Conn, bankID, documentID, nil)
	if err != nil || len(chunks) == 0 {
		return out, err
	}
	hashByChunk := map[string]string{}
	for _, ch := range chunks {
		if ch.ContentHash != nil && *ch.ContentHash != "" {
			hashByChunk[ch.ChunkID] = *ch.ContentHash
		}
	}
	docID := documentID
	token := ""
	for {
		recs, next, err := s.PG.ScanMemories(ctx, c.Conn, pg.ScanQuery{BankID: bankID, FactTypes: []string{"experience", "world"},
			DocumentID: &docID, Limit: scanAllPage, PageToken: token})
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			chunkID, _ := r.Get("chunk_id").(string)
			h, ok := hashByChunk[chunkID]
			m, isTime := r.Get("mentioned_at").(time.Time)
			if !ok || !isTime {
				continue
			}
			if known, seen := out.ByHash[h]; !seen || m.Before(known) {
				out.ByHash[h] = m
			}
		}
		if token = next; token == "" {
			break
		}
	}
	stored, err := s.PG.CurrentDocumentHash(ctx, c.Conn, bankID, documentID)
	if err != nil {
		return nil, err
	}
	if len(out.ByHash) > 0 && stored != nil && *stored == newContentHash {
		var latest time.Time
		for _, t := range out.ByHash {
			if t.After(latest) {
				latest = t
			}
		}
		out.Fallback = &latest
	}
	return out, nil
}

// OperationsTable is the async_operations table of the request's schema.
func (s *Store) OperationsTable(ctx context.Context) string {
	return s.e.Names.Table(ctx, "async_operations")
}
