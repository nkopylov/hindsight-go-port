package drivertest

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
	"github.com/nkopylov/hindsight-go-port/internal/retain/store"
)

const (
	pgRetain     = "memories.pg.retain."
	factStorage  = "retain.fact_storage."
	chunkStorage = "retain.chunk_storage."
	orchestrator = "retain.orchestrator."
)

func init() {
	connOp := func(name string, f func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error)) {
		Register(name, func(ctx context.Context, e *Env, raw map[string]any) (any, error) {
			s := store.New(e.Engine)
			return withConn(ctx, e, func(c *tx.Conn) (any, error) { return f(ctx, s, c, args(raw)) })
		})
	}
	poolOp := func(name string, f func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error)) {
		Register(name, func(ctx context.Context, e *Env, raw map[string]any) (any, error) {
			s := store.New(e.Engine)
			return fresh(ctx, e, func(c *tx.Conn) (any, error) { return f(ctx, s, c, args(raw)) })
		})
	}

	connOp(pgRetain+"read_document_base", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		return s.PG.ReadDocumentBase(ctx, c, a.str("bank_id"), a.str("document_id"))
	})
	poolOp(pgRetain+"document_updated_at", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		t, err := s.PG.DocumentUpdatedAt(ctx, c, a.str("bank_id"), a.str("document_id"))
		return isoPtr(t), err
	})
	connOp(pgRetain+"load_existing_chunks", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		return s.PG.LoadExistingChunks(ctx, c, a.str("bank_id"), a.str("document_id"), a.ints("chunk_indices"))
	})
	poolOp(pgRetain+"recovery_chunk_hashes", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		h, err := s.PG.RecoveryChunkHashes(ctx, c, a.str("bank_id"), a.str("document_id"), a.str("content_hash"), a.ints("chunk_indices"))
		out := append([]string{}, h...)
		slices.Sort(out)
		return out, err
	})
	connOp(pgRetain+"lock_document_for_write", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		return s.PG.LockDocumentForWrite(ctx, c, a.str("bank_id"), a.str("document_id"))
	})
	connOp(pgRetain+"lock_pending_document", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		return nil, s.PG.LockPendingDocument(ctx, c, a.str("bank_id"), a.str("document_id"))
	})
	connOp(pgRetain+"lock_document_hash", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		return s.PG.LockDocumentHash(ctx, c, a.str("bank_id"), a.str("document_id"))
	})
	poolOp(pgRetain+"load_document_chunks", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		return s.PG.LoadDocumentChunks(ctx, c, a.str("bank_id"), a.str("document_id"), a.boolean("include_text"))
	})
	poolOp(pgRetain+"current_document_hash", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		return s.PG.CurrentDocumentHash(ctx, c, a.str("bank_id"), a.str("document_id"))
	})
	documentText := func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		return s.PG.DocumentOriginalText(ctx, c, a.str("bank_id"), a.str("document_id"))
	}
	connOp(pgRetain+"document_original_text", documentText)
	connOp(factStorage+"get_document_content", documentText)
	countMemories := func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		return s.PG.CountDocumentMemories(ctx, c, a.str("bank_id"), a.str("document_id"))
	}
	connOp(pgRetain+"count_document_memories", countMemories)
	connOp(factStorage+"count_document_memory_units", countMemories)
	connOp(pgRetain+"document_unit_ids", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		return s.PG.DocumentUnitIDs(ctx, c, a.str("bank_id"), a.str("document_id"))
	})
	connOp(pgRetain+"delete_document_for_replace", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		ids, err := a.uuids("outgoing_unit_ids")
		if err != nil {
			return nil, err
		}
		t, err := s.PG.DeleteDocumentForReplace(ctx, c, a.str("bank_id"), a.str("document_id"), ids)
		return isoPtr(t), err
	})
	connOp(pgRetain+"upsert_document_row", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		var params *string
		if m := a.dict("retain_params"); m != nil && m.Len() > 0 {
			j, err := pyjson.Dumps(m, pyjson.Options{EnsureASCII: true})
			if err != nil {
				return nil, err
			}
			params = &j
		}
		return nil, s.PG.UpsertDocumentRow(ctx, c, a.str("bank_id"), a.str("document_id"), a.optStr("original_text"),
			a.str("content_hash"), params, a.strs("document_tags"), a.time("preserved_created_at"))
	})
	memoryIDs := func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		return s.PG.MemoryIDsForChunks(ctx, c, a.str("bank_id"), a.strs("chunk_ids"))
	}
	connOp(pgRetain+"memory_ids_for_chunks", memoryIDs)
	connOp(chunkStorage+"memory_ids_for_chunks", memoryIDs)
	connOp(pgRetain+"delete_chunks", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		return nil, s.PG.DeleteChunks(ctx, c, a.str("bank_id"), a.strs("chunk_ids"))
	})
	connOp(pgRetain+"unit_embeddings", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		recs, err := s.PG.UnitEmbeddings(ctx, c, a.str("bank_id"), a.strs("unit_ids"))
		if err != nil {
			return nil, err
		}
		out := make([]map[string]any, len(recs))
		for i, r := range recs {
			out[i] = map[string]any{"id": r.Get("id"), "embedding": r.Get("embedding"), "fact_type": r.Get("fact_type")}
		}
		return out, nil
	})

	connOp(factStorage+"handle_document_tracking", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		return nil, s.HandleDocumentTracking(ctx, c, a.tracking())
	})
	connOp(factStorage+"upsert_document_metadata", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		return nil, s.UpsertDocumentMetadata(ctx, c, a.tracking())
	})
	connOp(factStorage+"insert_facts_batch", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		facts, err := a.facts("facts")
		if err != nil {
			return nil, err
		}
		return s.InsertFactsBatch(ctx, c, a.str("bank_id"), facts, a.optStr("document_id"))
	})
	connOp(chunkStorage+"store_chunks_batch", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		chunks, err := a.chunks("chunks")
		if err != nil {
			return nil, err
		}
		m, err := s.StoreChunksBatch(ctx, c, a.str("bank_id"), a.str("document_id"), chunks, a.boolean("store_document_text"))
		out := make(map[string]string, len(m))
		for k, v := range m {
			out[strconv.Itoa(k)] = v
		}
		return out, err
	})
	connOp(chunkStorage+"delete_chunks_by_ids", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		return s.DeleteChunksByIDs(ctx, c, a.strs("chunk_ids"), a.str("bank_id"), nil)
	})

	connOp(orchestrator+"_persist_operation_document_id", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		return nil, store.PersistOperationDocumentID(ctx, c, s.OperationsTable(ctx), a.str("operation_id"), a.str("document_id"))
	})
	connOp(orchestrator+"_persist_facts_committed_checkpoint", func(ctx context.Context, s *store.Store, c *tx.Conn, a args) (any, error) {
		return nil, store.PersistFactsCommittedCheckpoint(ctx, c, s.OperationsTable(ctx), a.str("operation_id"), a.str("document_id"), a.integer("unit_ids_count"))
	})
	Register(orchestrator+"_load_prior_chunk_dates", func(ctx context.Context, e *Env, raw map[string]any) (any, error) {
		a := args(raw)
		p, err := store.New(e.Engine).LoadPriorChunkDates(ctx, a.str("bank_id"), a.str("document_id"), a.str("new_content_hash"))
		if err != nil {
			return nil, err
		}
		by := make(map[string]string, len(p.ByHash))
		for h, t := range p.ByHash {
			by[h] = IsoFormat(t.UTC())
		}
		return map[string]any{"by_hash": by, "fallback": isoPtr(p.Fallback)}, nil
	})
}

// withConn runs f on the step's transaction, or on a connection of its own outside one.
func withConn(ctx context.Context, e *Env, f func(c *tx.Conn) (any, error)) (any, error) {
	if e.Conn != nil {
		return f(e.Conn)
	}
	return fresh(ctx, e, f)
}

// fresh runs f on a newly acquired connection, outside any transaction.
func fresh(ctx context.Context, e *Env, f func(c *tx.Conn) (any, error)) (any, error) {
	c, err := e.Engine.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return f(c.Conn)
}

func isoPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := IsoFormat(t.UTC())
	return &s
}

// args reads decoded step arguments; a missing or null value reads as the zero value.
type args map[string]any

func (a args) str(k string) string {
	s, _ := a[k].(string)
	return s
}

func (a args) optStr(k string) *string {
	s, ok := a[k].(string)
	if !ok {
		return nil
	}
	return &s
}

func (a args) boolean(k string) bool {
	b, _ := a[k].(bool)
	return b
}

func (a args) integer(k string) int {
	n, _ := toInt(a[k])
	return n
}

func toInt(v any) (int, error) {
	switch x := v.(type) {
	case json.Number:
		n, err := strconv.Atoi(x.String())
		return n, err
	case float64:
		return int(x), nil
	case int:
		return x, nil
	}
	return 0, fmt.Errorf("not an integer: %T", v)
}

func (a args) strs(k string) []string {
	l, ok := a[k].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(l))
	for _, v := range l {
		s, _ := v.(string)
		out = append(out, s)
	}
	return out
}

func (a args) ints(k string) []int {
	l, ok := a[k].([]any)
	if !ok {
		return nil
	}
	out := make([]int, 0, len(l))
	for _, v := range l {
		n, _ := toInt(v)
		out = append(out, n)
	}
	return out
}

func (a args) uuids(k string) ([]uuid.UUID, error) {
	out := []uuid.UUID{}
	for _, s := range a.strs(k) {
		id, err := uuid.Parse(s)
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

func (a args) time(k string) *time.Time {
	t, ok := a[k].(time.Time)
	if !ok {
		return nil
	}
	return &t
}

func (a args) dict(k string) *pyjson.OrderedMap {
	m, ok := pyValue(a[k]).(*pyjson.OrderedMap)
	if !ok {
		return nil
	}
	return m
}

func (a args) tracking() store.DocumentTracking {
	d := store.DocumentTracking{
		BankID:            a.str("bank_id"),
		DocumentID:        a.str("document_id"),
		Content:           a.str("combined_content"),
		IsFirstBatch:      a.boolean("is_first_batch"),
		RetainParams:      a.dict("retain_params"),
		DocumentTags:      a.strs("document_tags"),
		StoreDocumentText: a.boolean("store_document_text"),
	}
	if m, ok := a["attachment_filenames"].(map[string]any); ok {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			name, _ := m[k].(string)
			d.Filenames = append(d.Filenames, [2]string{k, name})
		}
	}
	return d
}

// pyValue turns a decoded JSON value into the form pyjson encodes: objects as OrderedMap with
// sorted keys, numbers as int64 or float64.
func pyValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		m := pyjson.NewOrderedMap()
		for _, k := range keys {
			m.Set(k, pyValue(x[k]))
		}
		return m
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = pyValue(e)
		}
		return out
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		f, _ := x.Float64()
		return f
	}
	return v
}

func zoned(v any) *pyiso.Zoned {
	t, ok := v.(time.Time)
	if !ok {
		return nil
	}
	_, off := t.Zone()
	return &pyiso.Zoned{DateTime: pyiso.DateTime{
		Year: t.Year(), Month: int(t.Month()), Day: t.Day(),
		Hour: t.Hour(), Minute: t.Minute(), Second: t.Second(), Microsecond: t.Nanosecond() / 1000,
		Aware: true, OffsetUS: int64(off) * 1_000_000,
	}}
}

func typedList(v any, want string) ([]Typed, error) {
	l, _ := v.([]any)
	out := make([]Typed, len(l))
	for i, e := range l {
		t, ok := e.(Typed)
		if !ok || t.Type != want {
			return nil, fmt.Errorf("item %d: want a %s", i, want)
		}
		out[i] = t
	}
	return out, nil
}

func (a args) chunks(k string) ([]extract.ChunkMetadata, error) {
	items, err := typedList(a[k], "retain.types.ChunkMetadata")
	if err != nil {
		return nil, err
	}
	out := make([]extract.ChunkMetadata, len(items))
	for i, t := range items {
		f := args(t.Fields)
		out[i] = extract.ChunkMetadata{ChunkText: f.str("chunk_text"), FactCount: f.integer("fact_count"),
			ContentIndex: f.integer("content_index"), ChunkIndex: f.integer("chunk_index")}
	}
	return out, nil
}

func (a args) facts(k string) ([]store.ProcessedFact, error) {
	items, err := typedList(a[k], "retain.types.ProcessedFact")
	if err != nil {
		return nil, err
	}
	out := make([]store.ProcessedFact, len(items))
	for i, t := range items {
		f := args(t.Fields)
		pf := store.ProcessedFact{
			FactText:          f.str("fact_text"),
			FactType:          f.str("fact_type"),
			OccurredStart:     zoned(f["occurred_start"]),
			OccurredEnd:       zoned(f["occurred_end"]),
			MentionedAt:       zoned(f["mentioned_at"]),
			Context:           f.str("context"),
			Metadata:          f.dict("metadata"),
			AttachmentIDs:     f.strs("attachment_ids"),
			ChunkID:           f.optStr("chunk_id"),
			DocumentID:        f.optStr("document_id"),
			ContentIndex:      f.integer("content_index"),
			Tags:              f.strs("tags"),
			ObservationScopes: pyValue(f["observation_scopes"]),
		}
		emb, _ := f["embedding"].([]any)
		for _, x := range emb {
			n, _ := x.(json.Number)
			v, err := strconv.ParseFloat(n.String(), 64)
			if err != nil {
				return nil, fmt.Errorf("fact %d: embedding: %w", i, err)
			}
			pf.Embedding = append(pf.Embedding, float32(v))
		}
		refs, err := typedList(f["entities"], "retain.types.EntityRef")
		if err != nil {
			return nil, err
		}
		for _, r := range refs {
			pf.Entities = append(pf.Entities, store.EntityRef{Name: args(r.Fields).str("name")})
		}
		out[i] = pf
	}
	return out, nil
}
