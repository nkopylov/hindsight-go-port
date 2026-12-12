package drivertest

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

const (
	pgConsolidation = "memories.pg.consolidation."
	pgReads         = "memories.pg.reads."
	pgCuration      = "memories.pg.engine_curation."
	consolidator    = "consolidation.consolidator."
)

func init() {
	op := func(name string, f func(ctx context.Context, s *pg.Store, ts pg.TextSearch, c *tx.Conn, a args) (any, error)) {
		Register(name, func(ctx context.Context, e *Env, raw map[string]any) (any, error) {
			st := &e.Engine.Config.Static
			ts := pg.TextSearch{Extension: st.TextSearchExtension, NativeLanguage: st.TextSearchExtensionNativeLanguage}
			s := pg.New(e.Engine.Names)
			return withConn(ctx, e, func(c *tx.Conn) (any, error) {
				v, err := f(ctx, s, ts, c, args(raw))
				if err != nil {
					return nil, err
				}
				return pyOut(v)
			})
		})
	}

	op(pgReads+"get_memories", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		ms, err := s.GetMemories(ctx, c, a.str("bank_id"), a.strs("unit_ids"))
		return storedMemoriesJSON(ms), err
	})
	op(pgReads+"find_unconsolidated", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		ms, err := s.FindUnconsolidated(ctx, c, a.str("bank_id"), a.strs("fact_types"), a.integer("limit"), a.strs("scope_tags"))
		return storedMemoriesJSON(ms), err
	})
	op(pgReads+"count_unconsolidated", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		return s.CountUnconsolidated(ctx, c, a.str("bank_id"), a.strs("fact_types"), a.scopes("scopes"), a.integer("limit"))
	})
	op(pgReads+"mark_consolidated", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		var ids []uuid.UUID
		for _, raw := range a.strs("unit_ids") {
			if id, err := uuid.Parse(raw); err == nil {
				ids = append(ids, id)
			}
		}
		return nil, s.MarkConsolidated(ctx, c, a.str("bank_id"), ids, a.time("when"), a.boolean("failed"))
	})
	op(pgConsolidation+"lock_live_memory_ids", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		live, err := s.LockLiveMemoryIDs(ctx, c, a.str("bank_id"), a.strs("unit_ids"))
		out := make([]string, 0, len(live))
		for id := range live {
			out = append(out, id)
		}
		slices.Sort(out)
		return out, err
	})
	op(consolidator+"_filter_live_source_memories", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		return s.FilterLiveSourceMemories(ctx, c, a.str("bank_id"), a.strs("source_memory_ids"))
	})
	op(pgConsolidation+"lock_consolidation_write_set", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		return nil, s.LockConsolidationWriteSet(ctx, c, a.str("bank_id"), a.strs("fact_ids"), a.strs("observation_ids"))
	})
	op(pgConsolidation+"lock_observation_tags", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		tags, ok, err := s.LockObservationTags(ctx, c, a.str("bank_id"), a.str("observation_id"))
		if !ok {
			return nil, err
		}
		return tags, err
	})
	op(consolidator+"_sources_changed_since_read", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		var readAt []pg.ReadAt
		l, _ := a["memories"].([]any)
		for _, m := range l {
			mm, _ := m.(map[string]any)
			if t, ok := mm["updated_at"].(time.Time); ok {
				id, _ := mm["id"].(string)
				readAt = append(readAt, pg.ReadAt{ID: id, UpdatedAt: t})
			}
		}
		if len(readAt) == 0 {
			return []string{}, nil
		}
		return s.MemoriesChangedSince(ctx, c, a.str("bank_id"), readAt)
	})
	op(pgConsolidation+"count_observations_with_tags", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		return s.CountObservationsWithTags(ctx, c, a.str("bank_id"), a.strs("tags"))
	})
	op(pgConsolidation+"insert_observation", func(ctx context.Context, s *pg.Store, ts pg.TextSearch, c *tx.Conn, a args) (any, error) {
		id, err := uuid.Parse(a.str("observation_id"))
		if err != nil {
			return nil, err
		}
		return s.InsertObservation(ctx, c, ts, a.str("bank_id"), pg.NewObservation{ID: id, Text: a.str("text"),
			Embedding: a.optStr("embedding"), SourceMemoryIDs: a.strs("source_memory_ids"), Tags: a.strs("tags"),
			EventDate: a.time("event_date"), OccurredStart: a.time("occurred_start"), OccurredEnd: a.time("occurred_end"),
			MentionedAt: a.time("mentioned_at")})
	})
	op(pgConsolidation+"rewrite_observation", func(ctx context.Context, s *pg.Store, ts pg.TextSearch, c *tx.Conn, a args) (any, error) {
		return s.RewriteObservation(ctx, c, ts, a.str("observation_id"), a.str("text"), a.optStr("embedding"),
			a.strs("source_memory_ids"), a.strs("tags"), a.bounds("bounds"))
	})
	op(pgConsolidation+"fold_sources_into_observation", func(ctx context.Context, s *pg.Store, ts pg.TextSearch, c *tx.Conn, a args) (any, error) {
		return s.FoldSourcesIntoObservation(ctx, c, ts, a.str("observation_id"), a.str("expected_text"), a.str("merged_text"),
			a.strs("source_memory_ids"), a.bounds("bounds"))
	})
	op(pgConsolidation+"fold_observation_into_twin", func(ctx context.Context, s *pg.Store, ts pg.TextSearch, c *tx.Conn, a args) (any, error) {
		return s.FoldObservationIntoTwin(ctx, c, ts, a.str("bank_id"), a.str("observation_id"), a.str("observation_text"),
			a.str("twin_id"), a.str("twin_text"), a.str("merged_text"))
	})
	op(pgConsolidation+"delete_observation", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		return nil, s.DeleteObservation(ctx, c, a.str("bank_id"), a.str("observation_id"))
	})
	op(consolidator+"_execute_delete_action", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		if err := s.DeleteObservation(ctx, c, a.str("bank_id"), a.str("observation_id")); err != nil {
			return nil, err
		}
		return nil, s.DeleteObservationHistory(ctx, c, a.str("bank_id"), a.str("observation_id"))
	})
	op(consolidator+"_append_observation_history", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		t, _ := a["snapshot"].(Typed)
		f := args(t.Fields)
		snap := pg.ObservationHistorySnapshot{PreviousText: f.optStr("previous_text"), PreviousTags: f.strs("previous_tags"),
			PreviousOccurredStart: f.optStr("previous_occurred_start"), PreviousOccurredEnd: f.optStr("previous_occurred_end"),
			PreviousMentionedAt: f.optStr("previous_mentioned_at"), NewSourceMemoryIDs: f.strs("new_source_memory_ids")}
		return nil, s.AppendObservationHistory(ctx, c, a.str("bank_id"), a.str("observation_id"), snap, a.integer("max_entries"))
	})
	op(consolidator+"_persist_pending_refresh_tags", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		return nil, s.PersistPendingRefreshTags(ctx, c, a.str("operation_id"), a.strs("new_tags"))
	})
	op(consolidator+"_read_pending_refresh_tags", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		return s.ReadPendingRefreshTags(ctx, c, a.str("operation_id"))
	})
	op(pgCuration+"clear_observations_and_requeue", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		return s.ClearObservationsAndRequeue(ctx, c, a.str("bank_id"))
	})
	op(pgCuration+"requeue_failed_consolidation", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		return s.RequeueFailedConsolidation(ctx, c, a.str("bank_id"))
	})
	op(pgCuration+"requeue_source_memory", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		id, err := uuid.Parse(a.str("unit_id"))
		if err != nil {
			return nil, err
		}
		return nil, s.RequeueSourceMemory(ctx, c, a.str("bank_id"), id)
	})
	op("memories.pg.counts.observation_scope_counts", func(ctx context.Context, s *pg.Store, _ pg.TextSearch, c *tx.Conn, a args) (any, error) {
		limit, offset := 100, 0
		if _, ok := a["limit"]; ok {
			limit = a.integer("limit")
		}
		if _, ok := a["offset"]; ok {
			offset = a.integer("offset")
		}
		sc, err := s.ObservationScopeCounts(ctx, c, a.str("bank_id"), limit, offset, nil)
		if err != nil {
			return nil, err
		}
		scopes := make([]any, len(sc.Scopes))
		for i, x := range sc.Scopes {
			scopes[i] = orderedPairs("tags", anyList(x.Tags), "count", x.Count)
		}
		return orderedPairs("scopes", scopes, "total", sc.Total, "limit", sc.Limit, "offset", sc.Offset), nil
	})
}

// pyOut is v as the Python driver's JSON for it.
func pyOut(v any) (any, error) {
	if x, ok := v.([]string); ok {
		v = anyList(x)
	}
	text, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(text), nil
}

func anyList(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

func isoAny(t *time.Time) any {
	if p := isoPtr(t); p != nil {
		return *p
	}
	return nil
}

func optStrAny(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// storedMemoriesJSON is the Python driver's encoding of a list of StoredMemory dataclasses.
func storedMemoriesJSON(ms []pg.StoredMemory) []any {
	out := make([]any, len(ms))
	for i, m := range ms {
		out[i] = orderedPairs(
			"unit_id", m.UnitID, "text", m.Text, "fact_type", m.FactType, "context", optStrAny(m.Context),
			"document_id", optStrAny(m.DocumentID), "chunk_id", optStrAny(m.ChunkID), "tags", anyList(m.Tags),
			"metadata", m.Metadata, "proof_count", m.ProofCount, "event_date", isoAny(m.EventDate),
			"occurred_start", isoAny(m.OccurredStart), "occurred_end", isoAny(m.OccurredEnd),
			"mentioned_at", isoAny(m.MentionedAt), "created_at", isoAny(m.CreatedAt), "updated_at", isoAny(m.UpdatedAt),
			"edited_at", nil, "observation_scopes", m.ObservationScopes, "entity_ids", []any{},
			"source_memory_ids", anyList(m.SourceMemoryIDs), "consolidated_at", isoAny(m.ConsolidatedAt),
			"semantic_edges", []any{}, "causal_edges", []any{}, "attachment_ids", []any{})
	}
	return out
}

func (a args) bounds(k string) pg.TemporalBounds {
	t, _ := a[k].(Typed)
	f := args(t.Fields)
	return pg.TemporalBounds{EventDate: f.time("event_date"), OccurredStart: f.time("occurred_start"),
		OccurredEnd: f.time("occurred_end"), MentionedAt: f.time("mentioned_at")}
}

// scopes reads a list of tag lists where a null entry is the unscoped scope.
func (a args) scopes(k string) [][]string {
	l, _ := a[k].([]any)
	out := make([][]string, len(l))
	for i, e := range l {
		if e != nil {
			out[i] = orEmpty(args{"x": e}.strs("x"))
		}
	}
	return out
}

func orEmpty(xs []string) []string {
	if xs == nil {
		return []string{}
	}
	return xs
}
