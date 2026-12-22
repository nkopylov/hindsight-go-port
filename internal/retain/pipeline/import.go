package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/embed"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entities"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
	"github.com/nkopylov/hindsight-go-port/internal/retain/links"
	"github.com/nkopylov/hindsight-go-port/internal/retain/store"
)

// importEmbedBatch bounds the texts of one embedding call of an import.
const importEmbedBatch = 128

// NoChunk is the ChunkIndex of an imported fact that names no chunk.
const NoChunk = math.MinInt

// FactLifecycle is an imported fact's creation time and consolidation state.
type FactLifecycle struct {
	CreatedAt, ConsolidatedAt, FailedAt *time.Time
}

// ImportDocument is a document whose facts are already extracted. LegacyRelations (causal
// relations of the retired types) and Lifecycles have one entry per fact.
type ImportDocument struct {
	ID              string
	Text            string
	RetainParams    *pyjson.OrderedMap
	Tags            []string
	CreatedAt       *time.Time
	Chunks          []extract.ChunkMetadata
	Facts           []extract.ExtractedFact
	LegacyRelations [][]extract.CausalRelation
	Lifecycles      []FactLifecycle
}

// EmbedInBatches embeds texts in slices of a bounded size, in order.
func (p *Pipeline) EmbedInBatches(ctx context.Context, texts []string) ([][]float64, error) {
	out := make([][]float64, 0, len(texts))
	for start := 0; start < len(texts); start += importEmbedBatch {
		vs, err := p.Embedder.Embed(ctx, texts[start:min(start+importEmbedBatch, len(texts))], embeddings.Document)
		if err != nil {
			return nil, err
		}
		out = append(out, vs...)
	}
	return out, nil
}

// ImportDocuments embeds the documents' facts and stores the documents in one write, each as a
// content of its own; a stored document with the same id is replaced. It returns the unit id of
// every fact, "" for one that was dropped.
func (p *Pipeline) ImportDocuments(ctx context.Context, bankID string, docs []ImportDocument, set *Settings, outbox OutboxFunc) ([][]string, error) {
	var texts []string
	for _, d := range docs {
		texts = append(texts, embed.AugmentTextsWithDates(d.Facts)...)
	}
	vectors, err := p.EmbedInBatches(ctx, texts)
	if err != nil {
		return nil, err
	}
	if len(vectors) != len(texts) {
		return nil, fmt.Errorf("import: %d embeddings for %d facts", len(vectors), len(texts))
	}
	b := &batch{}
	retained := make([][]int, len(docs))
	offsets := make([]int, len(docs)+1)
	for i, d := range docs {
		fb, err := embed.ProcessExtractedFacts(d.Facts, vectors[:len(d.Facts)])
		if err != nil {
			return nil, err
		}
		vectors = vectors[len(d.Facts):]
		retained[i] = fb.RetainedIndexByOriginal
		b.contents = append(b.contents, Content{Content: d.Text})
		for j, f := range fb.Facts {
			f.ContentIndex = i
			for k := range f.CausalRelations {
				f.CausalRelations[k].TargetFactIndex += offsets[i]
			}
			b.extracted = append(b.extracted, f)
			b.processed = append(b.processed, processedFact(f, fb.Embeddings[j]))
		}
		offsets[i+1] = len(b.processed)
	}
	var ids [][]string
	err = p.writeWithRetry(ctx, func(ctx context.Context) error {
		ids, err = p.importWrite(ctx, bankID, docs, b, retained, offsets, set, outbox)
		return err
	})
	if err != nil {
		return nil, err
	}
	out := make([][]string, len(docs))
	for i := range docs {
		out[i] = make([]string, len(retained[i]))
		for ordinal, r := range retained[i] {
			if r >= 0 {
				out[i][ordinal] = ids[i][r]
			}
		}
	}
	return out, nil
}

func (p *Pipeline) importWrite(ctx context.Context, bankID string, docs []ImportDocument, b *batch, retained [][]int,
	offsets []int, set *Settings, outbox OutboxFunc) ([][]string, error) {
	stats := &entities.Stats{}
	ph, err := p.phase1(ctx, bankID, b, set, stats)
	if err != nil {
		return nil, err
	}
	if len(b.processed) > 0 {
		if ph.SemanticANN, err = p.deltaANN(ctx, bankID, b, set.SemanticThreshold); err != nil {
			return nil, err
		}
	}
	var ids [][]string
	err = p.Engine.Pool.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
		for i, d := range docs {
			if err := p.importDocumentRow(ctx, c, bankID, d, b, offsets[i], offsets[i+1], set); err != nil {
				return err
			}
		}
		if ids, err = p.insertFactsAndLinks(ctx, c, bankID, b, ph, stats, outbox, true, set.SemanticThreshold); err != nil {
			return err
		}
		return p.importFactState(ctx, c, bankID, docs, retained, ids)
	})
	if err != nil {
		return nil, err
	}
	if err := p.Entities.FlushPendingStats(ctx, nil, stats); err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("[transfer] Entity stats flush failed for %d imported document(s)", len(docs)), "error", err)
	}
	return ids, nil
}

// importDocumentRow writes the row and the chunks of d and points its facts, from:to of b, at them.
func (p *Pipeline) importDocumentRow(ctx context.Context, c *tx.Conn, bankID string, d ImportDocument, b *batch, from, to int, set *Settings) error {
	if err := p.Store.HandleDocumentTracking(ctx, c, store.DocumentTracking{BankID: bankID, DocumentID: d.ID, Content: d.Text,
		IsFirstBatch: true, RetainParams: d.RetainParams, DocumentTags: d.Tags, StoreDocumentText: set.StoreDocumentText}); err != nil {
		return err
	}
	if d.CreatedAt != nil {
		if _, err := c.Exec(ctx, "UPDATE "+p.Engine.Names.StoreTable(ctx, "documents")+" SET created_at = $1 WHERE id = $2 AND bank_id = $3",
			*d.CreatedAt, d.ID, bankID); err != nil {
			return err
		}
	}
	chunkIDs, err := p.Store.StoreChunksBatch(ctx, c, bankID, d.ID, d.Chunks, set.StoreDocumentText)
	if err != nil {
		return err
	}
	for i := from; i < to; i++ {
		b.processed[i].DocumentID = &d.ID
		if id, ok := chunkIDs[b.extracted[i].ChunkIndex]; ok {
			b.processed[i].ChunkID = &id
		}
	}
	return nil
}

// importFactState writes the facts' legacy causal links and their lifecycles. A consolidated
// fact is never also a failed one.
func (p *Pipeline) importFactState(ctx context.Context, c *tx.Conn, bankID string, docs []ImportDocument, retained [][]int, ids [][]string) error {
	var units []string
	var created, consolidated, failed []*time.Time
	for i, d := range docs {
		legacy, err := links.CausalLinks(ids[i], embed.RemapCausalRelations(d.LegacyRelations, retained[i]), links.LegacyCausalTypes)
		if err != nil {
			return err
		}
		if err := links.InsertLinks(ctx, p.Store.PG, c, legacy, bankID, links.InsertChunkSize); err != nil {
			return err
		}
		for ordinal, l := range d.Lifecycles {
			if r := retained[i][ordinal]; r >= 0 && l != (FactLifecycle{}) {
				units = append(units, ids[i][r])
				created = append(created, l.CreatedAt)
				consolidated = append(consolidated, l.ConsolidatedAt)
				failed = append(failed, l.FailedAt)
			}
		}
	}
	if len(units) == 0 {
		return nil
	}
	_, err := c.Exec(ctx, "UPDATE "+p.Engine.Names.StoreTable(ctx, "memory_units")+` mu
            SET created_at = COALESCE(s.created_at, mu.created_at), consolidated_at = s.consolidated_at,
                consolidation_failed_at = CASE WHEN s.consolidated_at IS NULL THEN s.failed_at END
            FROM unnest($1::text[]::uuid[], $2::timestamptz[], $3::timestamptz[], $4::timestamptz[])
                 AS s(id, created_at, consolidated_at, failed_at)
            WHERE mu.id = s.id AND mu.bank_id = $5`, units, created, consolidated, failed, bankID)
	return err
}
