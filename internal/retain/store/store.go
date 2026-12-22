// Package store is the retain pipeline's storage step: the document row (full replace with its
// observation sweep and graph-maintenance queueing, the recovery upsert), the chunks (upsert,
// cascade delete), the fact insert, the async-operation checkpoints and the prior chunk dates a
// re-extraction keeps. The SQL lives in internal/store/pg.
package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/attachments"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/documents/history"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/chunking"
	"github.com/nkopylov/hindsight-go-port/internal/retain/embed"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// outgoingPage is the page size of the walk over a replaced document's outgoing memories.
const outgoingPage = 500

// EntityRef is an entity a fact mentions.
type EntityRef struct {
	Name          string
	CanonicalName *string
	EntityID      *string
}

// ProcessedFact is a fact ready for storage.
type ProcessedFact struct {
	FactText          string
	FactType          string
	Embedding         []float32
	OccurredStart     *pyiso.Zoned
	OccurredEnd       *pyiso.Zoned
	MentionedAt       *pyiso.Zoned
	Context           string
	Metadata          *pyjson.OrderedMap
	Where             *string
	Entities          []EntityRef
	CausalRelations   []extract.CausalRelation
	AttachmentIDs     []string
	ChunkID           *string
	DocumentID        *string
	UnitID            *string
	ContentIndex      int
	Tags              []string
	ObservationScopes any
}

// Store runs the retain storage step against the engine's schema.
type Store struct {
	PG           *pg.Store
	e            *engine.Engine
	searchVector string
}

func New(e *engine.Engine) *Store {
	s := &e.Config.Static
	return &Store{
		PG:           pg.New(e.Names),
		e:            e,
		searchVector: pg.SearchVectorExpr(s.TextSearchExtension, s.TextSearchExtensionNativeLanguage, true, "text", "context", "text_signals"),
	}
}

func dumps(v any) (string, error) { return pyjson.Dumps(v, pyjson.Options{EnsureASCII: true}) }

func contentHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func parseUUIDs(ids []string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, len(ids))
	for i, s := range ids {
		id, err := uuid.Parse(s)
		if err != nil {
			return nil, err
		}
		out[i] = id
	}
	return out, nil
}

// DocumentTracking is a full-replace document write: content is the combined content of the
// document's items, RetainParams the params dict (nil or empty stores NULL), Filenames the short
// attachment id -> filename pairs the write restates, in the caller's order.
type DocumentTracking struct {
	BankID, DocumentID string
	Content            string
	IsFirstBatch       bool
	RetainParams       *pyjson.OrderedMap
	DocumentTags       []string
	StoreDocumentText  bool
	Filenames          [][2]string
	// Changes notes the observations the replace sweeps (nil: not tracked).
	Changes *history.ObservationChanges
}

// HandleDocumentTracking writes the document row. On the first batch it first sweeps the
// observations of the document's outgoing memories, queues their relink victims and entity prune
// candidates, and deletes the links, memories and row, keeping the row's created_at.
func (s *Store) HandleDocumentTracking(ctx context.Context, c *tx.Conn, d DocumentTracking) error {
	content := llm.SanitizeText(d.Content)
	hash := contentHash(content)
	var preserved *time.Time
	if d.IsFirstBatch {
		docID := d.DocumentID
		var existing []string
		token := ""
		for {
			recs, next, err := s.PG.ScanMemories(ctx, c, pg.ScanQuery{BankID: d.BankID, FactTypes: []string{"experience", "world"},
				DocumentID: &docID, Limit: outgoingPage, PageToken: token})
			if err != nil {
				return err
			}
			for _, r := range recs {
				existing = append(existing, r.Get("id").(uuid.UUID).String())
			}
			if token = next; token == "" {
				break
			}
		}
		outgoing, err := parseUUIDs(existing)
		if err != nil {
			return err
		}
		if len(outgoing) > 0 {
			n, err := s.PG.DeleteStaleObservationsForMemories(ctx, c, d.BankID, outgoing, d.Changes)
			if err != nil {
				return err
			}
			if n > 0 {
				slog.InfoContext(ctx, fmt.Sprintf("[RETAIN] Document %s re-ingested: invalidated %d observation(s) derived from %d outgoing memory_units",
					d.DocumentID, n, len(outgoing)))
			} else {
				slog.DebugContext(ctx, fmt.Sprintf("[RETAIN] Document %s re-ingested: no observations derived from %d outgoing memory_units",
					d.DocumentID, len(outgoing)))
			}
			if _, err := s.PG.EnqueueRelinkVictims(ctx, c, d.BankID, outgoing, false); err != nil {
				return err
			}
			if _, err := s.PG.EnqueueEntityPruneCandidates(ctx, c, d.BankID, outgoing); err != nil {
				return err
			}
		}
		if preserved, err = s.PG.DeleteDocumentForReplace(ctx, c, d.BankID, d.DocumentID, outgoing); err != nil {
			return err
		}
	}
	return s.upsertDocumentRow(ctx, c, d.BankID, d.DocumentID, content, hash, d.RetainParams, d.DocumentTags, preserved, d.StoreDocumentText, d.Filenames)
}

// UpsertDocumentMetadata writes the document row without touching its facts or chunks.
func (s *Store) UpsertDocumentMetadata(ctx context.Context, c *tx.Conn, d DocumentTracking) error {
	content := llm.SanitizeText(d.Content)
	return s.upsertDocumentRow(ctx, c, d.BankID, d.DocumentID, content, contentHash(content), d.RetainParams, d.DocumentTags, nil, d.StoreDocumentText, d.Filenames)
}

func (s *Store) upsertDocumentRow(ctx context.Context, c *tx.Conn, bankID, documentID, content, hash string, params *pyjson.OrderedMap,
	tags []string, preserved *time.Time, storeText bool, filenames [][2]string) error {
	var text *string
	if storeText {
		text = &content
	}
	var paramsJSON *string
	if params != nil && params.Len() > 0 {
		j, err := dumps(params)
		if err != nil {
			return err
		}
		paramsJSON = &j
	}
	if err := s.PG.UpsertDocumentRow(ctx, c, bankID, documentID, text, hash, paramsJSON, tags, preserved); err != nil {
		return err
	}
	return s.syncDocumentAttachments(ctx, c, bankID, documentID, content, filenames)
}

func (s *Store) syncDocumentAttachments(ctx context.Context, c *tx.Conn, bankID, documentID, text string, filenames [][2]string) error {
	referenced := attachments.PlaceholderIDs(text)
	slices.Sort(referenced)
	referenced = slices.Compact(referenced)
	var restated [][2]string
	for _, f := range filenames {
		if f[1] != "" && slices.Contains(referenced, f[0]) {
			restated = append(restated, f)
		}
	}
	return s.PG.SyncDocumentAttachments(ctx, c, bankID, documentID, referenced, restated)
}

// StoreChunksBatch upserts the chunk rows (empty text when storeText is false, the hash always
// of the real text) and maps each chunk index to its chunk id.
func (s *Store) StoreChunksBatch(ctx context.Context, c *tx.Conn, bankID, documentID string, chunks []extract.ChunkMetadata, storeText bool) (map[int]string, error) {
	if len(chunks) == 0 {
		return map[int]string{}, nil
	}
	var r pg.ChunkRows
	out := make(map[int]string, len(chunks))
	for _, ch := range chunks {
		id := chunking.BuildChunkID(bankID, documentID, ch.ChunkIndex)
		text := ""
		if storeText {
			text = ch.ChunkText
		}
		r.ChunkIDs = append(r.ChunkIDs, id)
		r.DocumentIDs = append(r.DocumentIDs, documentID)
		r.BankIDs = append(r.BankIDs, bankID)
		r.Texts = append(r.Texts, text)
		r.Indices = append(r.Indices, ch.ChunkIndex)
		r.ContentHashes = append(r.ContentHashes, chunking.ComputeChunkHash(ch.ChunkText))
		out[ch.ChunkIndex] = id
	}
	return out, s.PG.BulkUpsertChunks(ctx, c, r)
}

// DeleteChunksByIDs deletes the bank's named chunks with the facts and links they own, after
// sweeping the facts' observations and queueing their entity prune candidates and relink
// victims; it returns the number of observations deleted (noted on changes when non-nil).
func (s *Store) DeleteChunksByIDs(ctx context.Context, c *tx.Conn, chunkIDs []string, bankID string, changes *history.ObservationChanges) (int, error) {
	if len(chunkIDs) == 0 {
		return 0, nil
	}
	ids, err := s.PG.MemoryIDsForChunks(ctx, c, bankID, chunkIDs)
	if err != nil {
		return 0, err
	}
	invalidated := 0
	if len(ids) > 0 {
		outgoing, err := parseUUIDs(ids)
		if err != nil {
			return 0, err
		}
		if invalidated, err = s.PG.DeleteStaleObservationsForMemories(ctx, c, bankID, outgoing, changes); err != nil {
			return 0, err
		}
		if _, err := s.PG.EnqueueEntityPruneCandidates(ctx, c, bankID, outgoing); err != nil {
			return 0, err
		}
		if _, err := s.PG.EnqueueRelinkVictims(ctx, c, bankID, outgoing, false); err != nil {
			return 0, err
		}
	}
	return invalidated, s.PG.DeleteChunks(ctx, c, bankID, chunkIDs)
}

func zonedTime(z *pyiso.Zoned) *time.Time {
	if z == nil {
		return nil
	}
	t := z.Time()
	return &t
}

func nonEmpty(s *string) bool { return s != nil && *s != "" }

// InsertFactsBatch inserts the facts and returns their unit ids in order; a fact without its own
// document id takes documentID.
func (s *Store) InsertFactsBatch(ctx context.Context, c *tx.Conn, bankID string, facts []ProcessedFact, documentID *string) ([]string, error) {
	if len(facts) == 0 {
		return []string{}, nil
	}
	var r pg.FactRows
	for _, f := range facts {
		r.Texts = append(r.Texts, llm.SanitizeText(f.FactText))
		r.Embeddings = append(r.Embeddings, embed.ToPgvector(f.Embedding))
		event := f.OccurredStart
		if event == nil {
			event = f.MentionedAt
		}
		r.EventDates = append(r.EventDates, zonedTime(event))
		r.OccurredStarts = append(r.OccurredStarts, zonedTime(f.OccurredStart))
		r.OccurredEnds = append(r.OccurredEnds, zonedTime(f.OccurredEnd))
		r.MentionedAts = append(r.MentionedAts, zonedTime(f.MentionedAt))
		r.Contexts = append(r.Contexts, llm.SanitizeText(f.Context))
		r.FactTypes = append(r.FactTypes, f.FactType)
		meta, err := dumps(f.Metadata)
		if err != nil {
			return nil, err
		}
		r.MetadataJSONs = append(r.MetadataJSONs, meta)
		r.ChunkIDs = append(r.ChunkIDs, f.ChunkID)
		doc := documentID
		if nonEmpty(f.DocumentID) {
			doc = f.DocumentID
		}
		r.DocumentIDs = append(r.DocumentIDs, doc)
		tags := make([]any, len(f.Tags))
		for i, t := range f.Tags {
			tags[i] = t
		}
		tj, err := dumps(tags)
		if err != nil {
			return nil, err
		}
		r.TagsJSONs = append(r.TagsJSONs, tj)
		var scopes *string
		if f.ObservationScopes != nil {
			j, err := dumps(f.ObservationScopes)
			if err != nil {
				return nil, err
			}
			scopes = &j
		}
		r.ScopesJSONs = append(r.ScopesJSONs, scopes)
		names := make([]string, len(f.Entities))
		for i, e := range f.Entities {
			names[i] = e.Name
		}
		r.TextSignals = append(r.TextSignals, embed.TextSignals(names, f.OccurredStart, f.OccurredEnd))
		var att []any
		seen := map[string]bool{}
		for _, a := range f.AttachmentIDs {
			if !seen[a] {
				seen[a] = true
				att = append(att, a)
			}
		}
		aj, err := dumps(att)
		if err != nil {
			return nil, err
		}
		r.AttachmentIDs = append(r.AttachmentIDs, aj)
	}
	return s.PG.InsertFactsBatch(ctx, c, bankID, r, s.searchVector)
}
