// Package documents is the document API: listing, a document with its memory counts, its chunks,
// one chunk by id, and its change history read from the operations log.
package documents

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// Service runs the document reads over the engine's pool.
type Service struct {
	e     *engine.Engine
	banks *banks.Service
	store *pg.Store
	// FlushTraces, when set, writes the process's buffered llm_requests rows.
	FlushTraces func()
	// ResolveTagGroups, when set, resolves the fuzzy leaves of a list's tag_groups.
	ResolveTagGroups func(ctx context.Context, bankID string, groups []tags.Group) ([]tags.Group, error)
}

func New(e *engine.Engine, b *banks.Service) *Service {
	return &Service{e: e, banks: b, store: pg.New(e.Names)}
}

func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	return s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

// ValidationError is a value the response model refuses (the route answers 500).
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

// Document is one document with its memory counts.
type Document struct {
	ID, BankID                     string
	OriginalText, ContentHash      *string
	MemoryUnitCount                int64
	World, Experience, Observation int64
	CreatedAt, UpdatedAt           string
	Tags                           []string
	DocumentMetadata, RetainParams *pyjson.OrderedMap
	ObservationScopes              any
}

// Get is the bank's document, or nil when there is none.
func (s *Service) Get(ctx context.Context, rc *engine.RequestContext, bankID, documentID string) (*Document, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.GetDocument)
	if err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	r, err := s.store.GetDocumentWithCounts(ctx, c.Conn, bankID, documentID)
	if err != nil || r == nil || !scope.Reads(stringList(r.Get("tags"))) {
		return nil, err
	}
	rp, err := retainParams(r.Get("retain_params"))
	if err != nil {
		return nil, err
	}
	d := &Document{
		ID:              r.Get("id").(string),
		BankID:          r.Get("bank_id").(string),
		OriginalText:    strPtr(r.Get("original_text")),
		ContentHash:     strPtr(r.Get("content_hash")),
		MemoryUnitCount: r.Get("unit_count").(int64),
		World:           r.Get("world_count").(int64),
		Experience:      r.Get("experience_count").(int64),
		Observation:     r.Get("observation_count").(int64),
		CreatedAt:       pg.IsoOrEmpty(r.Get("created_at")),
		UpdatedAt:       pg.IsoOrEmpty(r.Get("updated_at")),
		Tags:            stringList(r.Get("tags")),
		RetainParams:    rp,
	}
	if rp != nil {
		if d.DocumentMetadata, err = metadataOf(rp); err != nil {
			return nil, err
		}
		if v, _ := rp.Get("observation_scopes"); truthy(v) {
			d.ObservationScopes = v
		}
	}
	return d, nil
}

// ListQuery filters and pages a bank's documents.
type ListQuery struct {
	BankID      string
	SearchQuery *string
	Tags        []string
	TagsMatch   tags.Match
	Groups      []tags.Group
	TimeField   *string
	Start, End  *time.Time
	Limit       int64
	Offset      *big.Int
	Cursor      *string
}

// ListItem is one row of the documents list.
type ListItem struct {
	ID, BankID                     string
	ContentHash                    *string
	CreatedAt, UpdatedAt           string
	TextLength, MemoryUnitCount    int64
	RetainParams, DocumentMetadata *pyjson.OrderedMap
	Tags, MatchedFields            []string
}

// List is a page of documents, the total and whether the total stopped at the search cap.
type List struct {
	Items           []ListItem
	Total           int64
	TotalIsEstimate bool
	NextCursor      *string
}

// List is a page of the bank's documents, most recently written first.
func (s *Service) List(ctx context.Context, rc *engine.RequestContext, q ListQuery) (*List, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, q.BankID, plugin.ListDocuments)
	if err != nil {
		return nil, err
	}
	if err := s.banks.RequireBankExists(ctx, q.BankID); err != nil {
		return nil, err
	}
	groups := q.Groups
	if s.ResolveTagGroups != nil {
		if groups, err = s.ResolveTagGroups(ctx, q.BankID, groups); err != nil {
			return nil, asEngineError(err)
		}
	}
	groups = scope.Narrow(groups)
	if err := pg.ValidateTimeWindow(q.TimeField, q.Start, q.End, pg.DocumentTimeFields); err != nil {
		return nil, asEngineError(err)
	}
	var cursor *pg.DocumentCursor
	if q.Cursor != nil && *q.Cursor != "" {
		if q.Offset != nil && q.Offset.Sign() != 0 {
			return nil, &engine.ErrValue{Msg: "Pass either cursor or offset, not both"}
		}
		if cursor, err = pg.DecodeDocumentCursor(*q.Cursor); err != nil {
			return nil, asEngineError(err)
		}
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	pq := pg.DocumentsPageQuery{BankID: q.BankID, SearchQuery: q.SearchQuery, Tags: q.Tags, TagsMatch: q.TagsMatch,
		Groups: groups, TimeField: q.TimeField, Start: q.Start, End: q.End, Limit: q.Limit, Cursor: cursor}
	if q.Offset != nil && q.Offset.IsInt64() {
		pq.Offset = q.Offset.Int64()
	} else if q.Offset != nil {
		pq.Huge = true
	}
	page, err := s.store.ListDocumentsPage(ctx, c.Conn, pq)
	if err != nil {
		return nil, asEngineError(err)
	}
	out := &List{Total: page.Total, TotalIsEstimate: page.TotalIsEstimate, NextCursor: page.NextCursor, Items: make([]ListItem, 0, len(page.Rows))}
	for _, r := range page.Rows {
		rp, err := retainParams(r.Get("retain_params"))
		if err != nil {
			return nil, err
		}
		it := ListItem{
			ID:              r.Get("id").(string),
			BankID:          r.Get("bank_id").(string),
			ContentHash:     strPtr(r.Get("content_hash")),
			CreatedAt:       pg.IsoOrEmpty(r.Get("created_at")),
			UpdatedAt:       pg.IsoOrEmpty(r.Get("updated_at")),
			MemoryUnitCount: page.Counts[r.Get("id").(string)],
			RetainParams:    rp,
			Tags:            stringList(r.Get("tags")),
			MatchedFields:   []string{},
		}
		if n, ok := r.Get("text_length").(int64); ok {
			it.TextLength = n
		}
		if rp != nil {
			if it.DocumentMetadata, err = metadataOf(rp); err != nil {
				return nil, err
			}
		}
		if r.Get("id_matched").(int64) != 0 {
			it.MatchedFields = append(it.MatchedFields, "id")
		}
		if r.Get("text_matched").(int64) != 0 {
			it.MatchedFields = append(it.MatchedFields, "original_text")
		}
		out.Items = append(out.Items, it)
	}
	return out, nil
}

// Chunk is one chunks row.
type Chunk struct {
	ChunkID, DocumentID, BankID string
	ChunkIndex                  int64
	ChunkText, CreatedAt        string
}

func chunkOf(r pg.Record) Chunk {
	return Chunk{
		ChunkID:    r.Get("chunk_id").(string),
		DocumentID: r.Get("document_id").(string),
		BankID:     r.Get("bank_id").(string),
		ChunkIndex: r.Get("chunk_index").(int64),
		ChunkText:  r.Get("chunk_text").(string),
		CreatedAt:  pg.IsoOrEmpty(r.Get("created_at")),
	}
}

// Chunks is a page of the document's chunks by index and their total.
type Chunks struct {
	Items []Chunk
	Total int64
}

// ListChunks is a page of the document's chunks, or nil when the bank has no such document.
func (s *Service) ListChunks(ctx context.Context, rc *engine.RequestContext, bankID, documentID string, limit int64, offset *big.Int) (*Chunks, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.ListDocumentChunks)
	if err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	if ok, err := s.store.DocumentInScope(ctx, c.Conn, bankID, documentID, scope.Read); err != nil || !ok {
		return nil, err
	}
	off, huge := int64(0), false
	if offset != nil && offset.IsInt64() {
		off = offset.Int64()
	} else if offset != nil {
		huge = true
	}
	page, err := s.store.ListDocumentChunks(ctx, c.Conn, bankID, documentID, limit, off, huge)
	if err != nil || page == nil {
		return nil, err
	}
	out := &Chunks{Total: page.Total, Items: make([]Chunk, len(page.Rows))}
	for i, r := range page.Rows {
		out.Items[i] = chunkOf(r)
	}
	return out, nil
}

// GetChunk is the chunk with this id in any bank, or nil. On Postgres the id is looked up as
// given: the row names its bank.
func (s *Service) GetChunk(ctx context.Context, rc *engine.RequestContext, chunkID string) (*Chunk, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, "", engine.NoBank)
	if err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	r, err := s.store.GetChunkRow(ctx, c.Conn, chunkID)
	if err != nil || r == nil {
		return nil, err
	}
	ch := chunkOf(*r)
	if _, scope, err = s.e.Scoped(ctx, rc, ch.BankID, plugin.GetChunk); err != nil {
		return nil, err
	}
	if ok, err := s.store.DocumentInScope(ctx, c.Conn, ch.BankID, ch.DocumentID, scope.Read); err != nil || !ok {
		return nil, err
	}
	return &ch, nil
}

func asEngineError(err error) error {
	switch e := err.(type) {
	case *pg.ValueError:
		return &engine.ErrValue{Msg: e.Msg}
	case *tags.ValueError:
		return &engine.ErrValue{Msg: e.Msg}
	}
	return err
}

func strPtr(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func stringList(v any) []string {
	xs, _ := v.([]any)
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// retainParams is the parsed retain_params column; an empty or missing value is nil.
func retainParams(v any) (*pyjson.OrderedMap, error) {
	if v == nil {
		return nil, nil
	}
	p := pg.ParseJSON(v)
	if !truthy(p) {
		return nil, nil
	}
	m, ok := p.(*pyjson.OrderedMap)
	if !ok {
		return nil, &ValidationError{Msg: fmt.Sprintf("retain_params: not a dict: %T", p)}
	}
	return m, nil
}

// metadataOf is retain_params.metadata, nil when falsy.
func metadataOf(rp *pyjson.OrderedMap) (*pyjson.OrderedMap, error) {
	v, _ := rp.Get("metadata")
	if !truthy(v) {
		return nil, nil
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, &ValidationError{Msg: fmt.Sprintf("document_metadata: not a dict: %T", v)}
	}
	return m, nil
}

// truthy reports whether a decoded JSON value is non-empty: null, false, 0, "", [] and {} are false.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case int64:
		return x != 0
	case float64:
		return x != 0
	case *big.Int:
		return x.Sign() != 0
	case []any:
		return len(x) > 0
	case *pyjson.OrderedMap:
		return x.Len() > 0
	}
	return true
}
