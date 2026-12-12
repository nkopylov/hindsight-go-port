package trace

import (
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
)

// Query is the request as the trace reports it.
type Query struct {
	Text string
	// Timestamp is the time the ranking was computed against.
	Timestamp         time.Time
	Budget, MaxTokens int
	Tags              []string
	TagsMatch         string
}

// payload holds what only a trace=true answer shows.
type payload struct {
	query     Query
	embedding []float64
	window    *temporal.Window
	arms      []any
	merged    []any
	rrfRanks  map[string]int
	reranked  []any
	provider  any
	entries   []any
	entryIDs  map[string]bool
	visits    []any
}

func object(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func datetime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return apiresp.PydanticTime{Time: *t, Naive: t.Location() == pyfmt.Naive}
}

func isoformat(t *time.Time) any {
	if t == nil {
		return nil
	}
	return pyfmt.Isoformat(*t)
}

func opt[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func orZero[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

func texts(l []string) any {
	if l == nil {
		return nil
	}
	return l
}

func unit(x float64) float64 { return min(1.0, max(0.0, x)) }

// Embedding records the query's vector.
func (t *Tracer) Embedding(v []float64) { t.p.embedding = v }

// Arms records each arm's rows per fact type, in request order, before the per-source cap. An arm
// the bank switched off is absent, as is the temporal arm without a window.
func (t *Tracer) Arms(factTypes []string, byType map[string]*recall.Arms, textSearch, graph bool, window *temporal.Window) {
	if !t.enabled {
		return
	}
	t.p.window = window
	limit := t.p.query.Budget
	for _, ft := range factTypes {
		a := byType[ft]
		if a == nil {
			a = &recall.Arms{}
		}
		t.arm("semantic", ft, a.Semantic, "similarity", func(r *recall.RetrievalResult) *float64 { return r.Similarity }, object("limit", limit))
		if textSearch {
			t.arm("bm25", ft, a.BM25, "bm25_score", func(r *recall.RetrievalResult) *float64 { return r.BM25Score }, object("limit", limit))
		}
		if graph {
			t.arm("graph", ft, a.Graph, "activation", func(r *recall.RetrievalResult) *float64 { return r.Activation }, object("budget", limit))
		}
		if len(a.Temporal) == 0 && window == nil {
			continue
		}
		meta := object("budget", limit)
		if window != nil {
			meta.Set("constraint", object("start", isoformat(&window.Start), "end", isoformat(&window.End)))
		}
		t.arm("temporal", ft, a.Temporal, "temporal_score", func(r *recall.RetrievalResult) *float64 { return r.TemporalScore }, meta)
	}
}

func (t *Tracer) arm(method, factType string, rows []*recall.RetrievalResult, scoreName string,
	score func(*recall.RetrievalResult) *float64, metadata *pyjson.OrderedMap) {
	hits := make([]any, len(rows))
	for i, r := range rows {
		hits[i] = object("rank", i+1, "node_id", r.ID, "text", r.Text, "context", orZero(r.Context),
			"event_date", datetime(r.EventDate), "fact_type", r.FactType, "score", orZero(score(r)), "score_name", scoreName)
	}
	t.p.arms = append(t.p.arms, object("method_name", method, "fact_type", factType, "results", hits,
		"duration_seconds", 0.0, "metadata", metadata))
}

// EntryPoints records the first ten semantic rows of the whole recall.
func (t *Tracer) EntryPoints(semantic []*recall.RetrievalResult) {
	if !t.enabled {
		return
	}
	t.p.entryIDs = map[string]bool{}
	for i, r := range semantic[:min(len(semantic), 10)] {
		t.p.entryIDs[r.ID] = true
		t.p.entries = append(t.p.entries, object("node_id", r.ID, "text", r.Text, "similarity_score", unit(orZero(r.Similarity)), "rank", i+1))
	}
}

// Merged records the fused candidates before the reranker's cap.
func (t *Tracer) Merged(candidates []*recall.MergedCandidate) {
	if !t.enabled {
		return
	}
	t.p.rrfRanks = make(map[string]int, len(candidates))
	for i, c := range candidates {
		ranks := object()
		for _, r := range c.SourceRanks {
			ranks.Set(r.Key, r.Rank)
		}
		t.p.rrfRanks[c.ID()] = i + 1
		t.p.merged = append(t.p.merged, object("node_id", c.ID(), "text", c.Retrieval.Text, "rrf_score", c.RRFScore,
			"source_ranks", ranks, "final_rrf_rank", i+1))
	}
}

// Reranked records the results after combined scoring and the score floors.
func (t *Tracer) Reranked(scored []*recall.ScoredResult) {
	if !t.enabled {
		return
	}
	for i, sr := range scored {
		rank := t.p.rrfRanks[sr.ID()]
		t.p.reranked = append(t.p.reranked, object("node_id", sr.ID(), "text", sr.Retrieval().Text, "rerank_score", sr.Weight,
			"rerank_rank", i+1, "rrf_rank", rank, "rank_change", rank-i-1, "score_components", object(
				"cross_encoder_score", sr.CrossEncoderScore, "cross_encoder_score_normalized", sr.CrossEncoderScoreNormalized,
				"rrf_score", sr.Candidate.RRFScore, "rrf_normalized", sr.RRFNormalized, "temporal", sr.Temporal,
				"recency", sr.Recency, "proof_norm", sr.ProofNorm, "recency_boost", sr.RecencyBoost,
				"combined_score", sr.CombinedScore)))
	}
}

// RerankerProvider names the reranker that scored the recall; "" is none.
func (t *Tracer) RerankerProvider(name string) {
	if name != "" {
		t.p.provider = name
	}
}

// Visits records every result that was scored and not superseded.
func (t *Tracer) Visits(scored []*recall.ScoredResult) {
	if !t.enabled {
		return
	}
	for i, sr := range scored {
		r := sr.Retrieval()
		activation, similarity, recency := sr.Candidate.RRFScore, unit(orZero(r.Similarity)), unit(sr.Recency)
		t.p.visits = append(t.p.visits, object("step", i+1, "node_id", r.ID, "text", r.Text, "context", orZero(r.Context),
			"event_date", datetime(r.OccurredStart), "is_entry_point", t.p.entryIDs[r.ID], "weights", object(
				"activation", activation, "semantic_similarity", similarity, "recency", recency, "frequency", 0.0,
				"final_weight", sr.Weight, "activation_contribution", 0.3*activation, "semantic_contribution", 0.3*similarity,
				"recency_contribution", 0.25*recency, "frequency_contribution", 0.0),
			"final_rank", nil))
	}
}

func finalResult(sr *recall.ScoredResult) *pyjson.OrderedMap {
	r := sr.Retrieval()
	var metadata any // the stored jsonb as text
	if r.Metadata != nil {
		if s, err := pyjson.Dumps(r.Metadata, pyjson.Options{}); err == nil {
			metadata = s
		}
	}
	m := object("id", r.ID, "text", r.Text, "fact_type", r.FactType, "context", opt(r.Context), "event_date", datetime(r.EventDate),
		"occurred_start", isoformat(r.OccurredStart), "occurred_end", isoformat(r.OccurredEnd), "mentioned_at", isoformat(r.MentionedAt),
		"document_id", opt(r.DocumentID), "chunk_id", opt(r.ChunkID), "tags", texts(r.Tags), "metadata", metadata,
		"attachment_ids", texts(r.AttachmentIDs), "semantic_similarity", opt(r.Similarity), "bm25_score", opt(r.BM25Score))
	if r.TemporalScore != nil {
		m.Set("temporal_score", *r.TemporalScore)
	}
	if r.TemporalProximity != nil {
		m.Set("temporal_proximity", *r.TemporalProximity)
	}
	m.Set("rrf_score", sr.Candidate.RRFScore)
	m.Set("rrf_rank", sr.Candidate.RRFRank)
	for _, e := range sr.Candidate.SourceRanks {
		m.Set(e.Key, e.Rank)
	}
	for _, e := range []struct {
		key string
		v   float64
	}{{"cross_encoder_score", sr.CrossEncoderScore}, {"cross_encoder_score_normalized", sr.CrossEncoderScoreNormalized},
		{"rrf_normalized", sr.RRFNormalized}, {"temporal", sr.Temporal}, {"recency", sr.Recency}, {"proof_norm", sr.ProofNorm},
		{"recency_boost", sr.RecencyBoost}, {"combined_score", sr.CombinedScore}, {"weight", sr.Weight}, {"activation", sr.Weight}} {
		m.Set(e.key, e.v)
	}
	return m
}

func items(l []any) []any {
	if l == nil {
		return []any{}
	}
	return l
}

func (p Phase) object() *pyjson.OrderedMap {
	details := p.Details
	if details == nil {
		details = object()
	}
	return object("phase_name", p.Name, "duration_seconds", p.Duration.Seconds(), "details", details)
}

// Finalize is the trace of a recall that returned top after total; nil unless it was asked for.
func (t *Tracer) Finalize(top []*recall.ScoredResult, total time.Duration) *pyjson.OrderedMap {
	if !t.enabled {
		return nil
	}
	p := &t.p
	results := make([]any, len(top))
	for i, sr := range top {
		results[i] = finalResult(sr)
		for _, v := range p.visits {
			visit := v.(*pyjson.OrderedMap)
			if id, _ := visit.Get("node_id"); id == sr.ID() {
				visit.Set("final_rank", i+1)
				break
			}
		}
	}
	var constraint any
	if p.window != nil {
		constraint = object("start", datetime(&p.window.Start), "end", datetime(&p.window.End))
	}
	phases := []any{}
	for _, ph := range t.Phases() {
		phases = append(phases, ph.object())
	}
	phases = append(phases, Phase{Name: "trace_finalize", Details: object("diagnostic", true)}.object())
	return object(
		"query", object("query_text", p.query.Text, "query_embedding", p.embedding, "timestamp", datetime(&p.query.Timestamp),
			"budget", p.query.Budget, "max_tokens", p.query.MaxTokens, "tags", texts(p.query.Tags), "tags_match", p.query.TagsMatch,
			"temporal_constraint", constraint),
		"retrieval_results", items(p.arms), "rrf_merged", items(p.merged), "reranked", items(p.reranked),
		"reranker_provider", p.provider, "entry_points", items(p.entries), "visits", items(p.visits),
		"summary", object("total_nodes_visited", len(p.visits), "entry_points_found", len(p.entries), "budget_used", len(p.visits),
			"budget_remaining", p.query.Budget-len(p.visits), "total_duration_seconds", total.Seconds(),
			"results_returned", len(top), "phase_metrics", phases),
		"final_results", results)
}
