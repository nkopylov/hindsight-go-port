package drivertest

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/entities"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/rerank"
	"github.com/nkopylov/hindsight-go-port/internal/retain/runtime"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
	"github.com/nkopylov/hindsight-go-port/internal/temporal/dateparse"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

const (
	// OpConsolidationPrepareBatch runs one consolidation batch up to its write transaction.
	OpConsolidationPrepareBatch = "consolidation_prepare_batch"
	// OpConsolidationProcessBatch runs one consolidation batch with its write transaction.
	OpConsolidationProcessBatch = "consolidation_process_batch"
)

func init() {
	Register(OpConsolidationPrepareBatch, consolidationPrepareBatch)
	Register(OpConsolidationProcessBatch, consolidationProcessBatch)
}

type consolidationDeps struct {
	llm    *llm.Provider
	rec    *llmtrace.Recorder
	recall *pipeline.Service
}

var (
	consolidationMu  sync.Mutex
	consolidationFor = map[*Env]*consolidationDeps{}
)

func consolidationOf(e *Env) (*consolidationDeps, error) {
	consolidationMu.Lock()
	defer consolidationMu.Unlock()
	if d := consolidationFor[e]; d != nil {
		return d, nil
	}
	eng := e.Engine
	st := &eng.Config.Static
	rec := llmtrace.NewRecorder(st, func() *pool.Pool { return eng.Pool }, eng.Names, e.Clock)
	permits, err := llm.NewPermits(st)
	if err != nil {
		return nil, err
	}
	impl, name, model, err := runtime.LLMImpl(eng, e.Clock, rec)
	if err != nil {
		return nil, err
	}
	p := &llm.Provider{Name: name, Model: model, Impl: impl, Defaults: llm.ResolveOperationDefaults(st).Consolidation,
		StrictSchema: st.LLMStrictSchema, Permits: permits, Recorder: rec}
	emb := e.Embeddings
	if emb.Recorder == nil {
		emb.Recorder = llmtrace.Embeddings{R: rec}
		emb.Clock = e.Clock
		emb.BankID = func(ctx context.Context) string {
			if tc := llm.TraceContextFrom(ctx); tc != nil && tc.BankID != nil {
				return *tc.BankID
			}
			return ""
		}
	}
	ce, err := rerank.FromConfig(st, eng.Config.Bank.EnableReranking)
	if err != nil {
		return nil, err
	}
	langs := []string{"en", "ru", "de"}
	if st.QueryAnalyzerLanguages != nil {
		langs = *st.QueryAnalyzerLanguages
	}
	an, err := temporal.NewAnalyzer(langs, dateparse.Searcher{})
	if err != nil {
		return nil, err
	}
	enc, err := tokenizer.Get(st.TokenizerEncoding)
	if err != nil {
		return nil, err
	}
	store := pg.New(eng.Names)
	bs := banks.New(eng)
	svc := pipeline.New(pipeline.Deps{
		Static: st, Clock: eng.Clock, Authenticate: eng.Authenticate, Banks: bs,
		BankConfig: func(ctx context.Context, bankID string) (*pyjson.OrderedMap, error) {
			return eng.Resolver.BankConfig(ctx, bankID, true)
		},
		Pool: eng.Pool, Memories: store, Graph: pg.NewLinkExpansion(store, st),
		EmbedQuery: func(ctx context.Context, q string) ([]float64, error) {
			v, err := emb.Embed(ctx, []string{q}, embeddings.Query)
			if err != nil {
				return nil, err
			}
			return v[0], nil
		},
		Analyzer: an, Reranker: ce, Encoding: enc, Enrich: store,
		ResolveTagGroups: entities.New(eng, bs).ResolveFuzzyTagGroups,
	})
	d := &consolidationDeps{llm: p, rec: rec, recall: svc}
	consolidationFor[e] = d
	return d, nil
}

type batchCall struct {
	ctx      context.Context
	pass     *consolidation.Pass
	memories []consolidation.Memory
	override []string
	deps     *consolidationDeps
}

// newBatchCall wires a consolidation pass for one batch the way the server does.
func newBatchCall(ctx context.Context, e *Env, a map[string]any) (*batchCall, error) {
	bankID, err := String(a, "bank_id")
	if err != nil {
		return nil, err
	}
	raw, _ := a["memories"].([]any)
	memories := make([]consolidation.Memory, len(raw))
	for i, r := range raw {
		m, ok := r.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("memories[%d]: want an object", i)
		}
		mem := consolidation.Memory{ID: fmt.Sprint(m["id"]), Text: fmt.Sprint(m["text"]), Tags: strs(m["tags"]),
			EventDate: timeArg(m["event_date"]), OccurredStart: timeArg(m["occurred_start"]),
			OccurredEnd: timeArg(m["occurred_end"]), MentionedAt: timeArg(m["mentioned_at"]), UpdatedAt: timeArg(m["updated_at"])}
		if m["tags"] == nil {
			mem.Tags = nil
		}
		memories[i] = mem
	}
	var override []string
	if v, ok := a["obs_tags_override"]; ok && v != nil {
		override = strs(v)
	}
	d, err := consolidationOf(e)
	if err != nil {
		return nil, err
	}
	eng := e.Engine
	if ctx, err = eng.Authenticate(ctx, e.RC); err != nil {
		return nil, err
	}
	resolved, err := eng.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return nil, err
	}
	cfg, err := consolidation.ConfigFromResolved(resolved)
	if err != nil {
		return nil, err
	}
	st := &eng.Config.Static
	store := pg.New(eng.Names)
	probePool := recall.NewBudgetedPool(eng.Pool, 2)
	pass := &consolidation.Pass{
		BankID: bankID, RC: e.RC, Config: cfg,
		LLM:      consolidation.WithConfig(ctx, d.llm, bankID, "consolidation"),
		DedupLLM: consolidation.WithConfig(ctx, d.llm, bankID, "consolidation_dedup"),
		Embed:    e.Embeddings,
		Recall:   d.recall.Recall,
		Probe: func(ctx context.Context, q recall.UnifiedQuery) ([]*recall.RetrievalResult, error) {
			arms, err := store.RecallUnified(ctx, probePool, st, q, nil)
			if err != nil {
				return nil, err
			}
			if o := arms["observation"]; o != nil {
				return o.Semantic, nil
			}
			return nil, nil
		},
		Store: store,
		Acquire: func(ctx context.Context) (*tx.Conn, func(), error) {
			c, err := eng.Pool.AcquireWithRetry(ctx, time.Duration(st.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
			if err != nil {
				return nil, nil, err
			}
			return c.Conn, c.Release, nil
		},
		Writes:          store,
		Clock:           e.Clock,
		AssertBankAlive: banks.New(eng).AssertJobBankAlive,
	}
	return &batchCall{ctx: ctx, pass: pass, memories: memories, override: override, deps: d}, nil
}

func consolidationPrepareBatch(ctx context.Context, e *Env, a map[string]any) (any, error) {
	b, err := newBatchCall(ctx, e, a)
	if err != nil {
		return nil, err
	}
	p, err := b.pass.Prepare(b.ctx, b.memories, b.override)
	b.deps.rec.Flush()
	if err != nil {
		return nil, err
	}
	return preparedOut(p), nil
}

func consolidationProcessBatch(ctx context.Context, e *Env, a map[string]any) (any, error) {
	b, err := newBatchCall(ctx, e, a)
	if err != nil {
		return nil, err
	}
	var stamp []string
	if v, ok := a["mark_consolidated_ids"]; ok && v != nil {
		stamp = strs(v)
	}
	out, err := b.pass.Process(b.ctx, b.memories, b.override, stamp)
	b.deps.rec.Flush()
	if err != nil {
		return nil, err
	}
	results := make([]any, len(out.Results))
	for i, r := range out.Results {
		results[i] = r.Map()
	}
	m := pyjson.NewOrderedMap()
	m.Set("results", results)
	m.Set("deleted", int64(out.Deleted))
	m.Set("failed", out.Failed)
	return pyOut(m)
}

func strs(v any) []string {
	l, _ := v.([]any)
	out := make([]string, len(l))
	for i, x := range l {
		out[i] = fmt.Sprint(x)
	}
	return out
}

func timeArg(v any) *time.Time {
	if t, ok := v.(time.Time); ok {
		return &t
	}
	return nil
}

func isoDT(d *pyiso.DateTime) *string {
	if d == nil {
		return nil
	}
	s := d.Isoformat()
	return &s
}

type boundsOut struct {
	EventDate     *string `json:"event_date"`
	OccurredStart *string `json:"occurred_start"`
	OccurredEnd   *string `json:"occurred_end"`
	MentionedAt   *string `json:"mentioned_at"`
}

func bounds(b core.TemporalBounds) boundsOut {
	return boundsOut{isoDT(b.EventDate), isoDT(b.OccurredStart), isoDT(b.OccurredEnd), isoDT(b.MentionedAt)}
}

type dedupOut struct {
	BestID      string `json:"best_id"`
	BestText    string `json:"best_text"`
	MergedText  string `json:"merged_text"`
	ShouldMerge bool   `json:"should_merge"`
}

func dedup(o *consolidation.DedupOutcome) *dedupOut {
	if o == nil {
		return nil
	}
	return &dedupOut{o.BestID, o.BestText, o.MergedText, o.ShouldMerge}
}

func embeddingOut(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func preparedOut(p *consolidation.Prepared) any {
	type change struct {
		ObservationID string   `json:"observation_id"`
		Text          string   `json:"text"`
		SourceFactIDs []string `json:"source_fact_ids"`
		Reason        string   `json:"reason"`
	}
	type create struct {
		Text          string   `json:"text"`
		SourceFactIDs []string `json:"source_fact_ids"`
		Reason        string   `json:"reason"`
	}
	type del struct {
		ObservationID string  `json:"observation_id"`
		MergedInto    *string `json:"merged_into"`
		Reason        string  `json:"reason"`
	}
	type llmOut struct {
		Failed         bool     `json:"failed"`
		FailedAttempts int      `json:"failed_attempts"`
		ObsCount       int      `json:"obs_count"`
		PromptChars    int      `json:"prompt_chars"`
		Creates        []create `json:"creates"`
		Updates        []change `json:"updates"`
		Deletes        []del    `json:"deletes"`
		Skips          []string `json:"skips"`
	}
	type prepDelete struct {
		ObservationID string  `json:"observation_id"`
		IsMerge       bool    `json:"is_merge"`
		MergedInto    *string `json:"merged_into"`
	}
	type prepUpdate struct {
		ObservationID   string    `json:"observation_id"`
		Text            string    `json:"text"`
		SourceMemoryIDs []string  `json:"source_memory_ids"`
		SourceFactTags  []string  `json:"source_fact_tags"`
		Bounds          boundsOut `json:"bounds"`
		Embedding       *string   `json:"embedding"`
		Dedup           *dedupOut `json:"dedup"`
	}
	type prepCreate struct {
		Text            string    `json:"text"`
		SourceMemoryIDs []string  `json:"source_memory_ids"`
		SourceFactTags  []string  `json:"source_fact_tags"`
		Bounds          boundsOut `json:"bounds"`
		Embedding       *string   `json:"embedding"`
		Dedup           *dedupOut `json:"dedup"`
	}
	l := llmOut{Failed: p.LLM.Failed, FailedAttempts: p.LLM.FailedAttempts, ObsCount: p.LLM.ObsCount, PromptChars: p.LLM.PromptChars,
		Creates: []create{}, Updates: []change{}, Deletes: []del{}, Skips: []string{}}
	for _, c := range p.LLM.Creates {
		l.Creates = append(l.Creates, create{c.Text, c.SourceFactIDs, c.Reason})
	}
	for _, u := range p.LLM.Updates {
		l.Updates = append(l.Updates, change{u.ObservationID, u.Text, u.SourceFactIDs, u.Reason})
	}
	for _, d := range p.LLM.Deletes {
		l.Deletes = append(l.Deletes, del{d.ObservationID, d.MergedInto, d.Reason})
	}
	for _, s := range p.LLM.Skips {
		l.Skips = append(l.Skips, s.FactID)
	}
	pool := make([]string, len(p.Pool))
	for i, o := range p.Pool {
		pool[i] = o.ID
	}
	deletes := []prepDelete{}
	for _, d := range p.Deletes {
		deletes = append(deletes, prepDelete{d.ObservationID, d.IsMerge, d.MergedInto})
	}
	updates := []prepUpdate{}
	for _, u := range p.Updates {
		updates = append(updates, prepUpdate{u.Update.ObservationID, u.Update.Text, u.SourceMemoryIDs, u.SourceFactTags,
			bounds(u.SourceBounds), embeddingOut(u.Embedding), dedup(u.Dedup)})
	}
	creates := []prepCreate{}
	for _, c := range p.Creates {
		creates = append(creates, prepCreate{c.Text, c.SourceMemoryIDs, c.SourceFactTags, bounds(c.Agg.TemporalBounds),
			embeddingOut(c.Embedding), dedup(c.Dedup)})
	}
	return struct {
		FactTags       []string     `json:"fact_tags"`
		MaxObs         int64        `json:"max_obs"`
		RemainingSlots *int         `json:"remaining_observation_slots"`
		Pool           []string     `json:"pool"`
		LLM            llmOut       `json:"llm"`
		HonoredSkips   []string     `json:"honored_skips"`
		DedupEnabled   bool         `json:"dedup_enabled"`
		Deletes        []prepDelete `json:"deletes"`
		Updates        []prepUpdate `json:"updates"`
		Creates        []prepCreate `json:"creates"`
	}{p.FactTags, p.MaxObs, p.RemainingSlots, pool, l, p.HonoredSkips, p.DedupEnabled, deletes, updates, creates}
}
