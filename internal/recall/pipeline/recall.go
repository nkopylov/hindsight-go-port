// Package pipeline is one recall end to end: input checks, the bank's settings, the query
// embedding and temporal window, the arms, fusion, reranking, scoring and the token budget.
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/sync/errgroup"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/budget"
	"github.com/nkopylov/hindsight-go-port/internal/recall/fusion"
	"github.com/nkopylov/hindsight-go-port/internal/recall/scoring"
	"github.com/nkopylov/hindsight-go-port/internal/recall/trace"
	"github.com/nkopylov/hindsight-go-port/internal/rerank"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// ValidFactTypes are the fact types a recall may ask for, sorted.
var ValidFactTypes = []string{"experience", "observation", "world"}

const (
	maxSearchRetries = 3
	// RetriesExceeded is the error after every attempt failed on a connection error.
	RetriesExceeded = "Exceeded maximum retries for search due to connection errors."
)

// ErrNotImplemented is a recall option this build does not serve yet.
var ErrNotImplemented = errors.New("not implemented yet")

// Rerankings are the ranking strategies of a recall.
const (
	CrossEncoder = "cross_encoder"
	RRF          = "rrf"
	Interleave   = "interleave"
)

// MinScores are the optional per-stage floors of a recall.
type MinScores struct {
	Semantic, Keyword, Reranker, Final *float64
}

// Request is one recall's parameters.
type Request struct {
	RC        *engine.RequestContext
	BankID    string
	Query     string
	Budget    string
	MaxTokens int
	// FactTypes nil asks for every valid type.
	FactTypes          []string
	PreferObservations *bool
	QuestionDate       *time.Time
	Tags               []string
	TagsMatch          tags.Match
	TagGroups          []tags.Group
	MinScores          *MinScores
	TemporalWindow     *temporal.Window
	// CreatedAfter and CreatedBefore bound updated_at, exclusive.
	CreatedAfter, CreatedBefore *time.Time
	// Reranking "" is cross_encoder.
	Reranking string
	// Prune and Dedup make a decision model drop the candidates that would not help, or that repeat a better one;
	// nil takes the bank's setting.
	Prune, Dedup *bool

	IncludeEntities    bool
	MaxEntityTokens    int
	IncludeChunks      bool
	MaxChunkTokens     int
	IncludeSourceFacts bool
	// MaxSourceFactsTokens below 0 is unlimited; MaxSourceFactsTokensPerObservation at 0 or above
	// gives each observation its own budget instead.
	MaxSourceFactsTokens               int
	MaxSourceFactsTokensPerObservation int

	// ConnectionBudget nil takes the configured recall connection budget.
	ConnectionBudget *int
	Quiet            bool
	// QueryEmbedding is the query already embedded for retrieval; nil embeds Query.
	QueryEmbedding []float64
	Trace          bool
	// Alongside runs beside the search, with the query as searched and the bank's configuration. Recall waits for it;
	// one that fails, or that searches nothing, cancels it or never starts it.
	Alongside func(ctx context.Context, query string, cfg *pyjson.OrderedMap)
}

// Scores are a fact's per-stage scores; Reranker is nil when no cross-encoder scored it.
type Scores struct {
	Final    float64
	Reranker *float64
	Semantic *float64
	Keyword  *float64
}

// Fact is one returned memory with its scores. Entities (when entities were asked for) and
// SourceFactIDs (when source facts were asked for) are nil for None.
type Fact struct {
	*recall.RetrievalResult
	Scores        Scores
	Entities      []string
	SourceFactIDs []string
}

// SourceFact is one entry of the source facts map.
type SourceFact struct {
	*recall.RetrievalResult
}

// Result is a recall's facts, best first, and what the request asked to include. Entities,
// Chunks and SourceFacts are nil when there are none to return.
type Result struct {
	Facts                []Fact
	Entities             []EntityState
	Chunks               []budget.Chunk
	SourceFacts          []SourceFact
	SourceFactIDs        map[string][]string
	SourceFactsTruncated bool
	// Trace is the search trace, nil unless it was asked for.
	Trace *pyjson.OrderedMap
	// NoTypes is a recall that ran nothing: no fact type was left to search, or the query has no words.
	NoTypes bool
}

// Banks is the bank existence checks a recall makes.
type Banks interface {
	RequireBankExists(ctx context.Context, bankID string) error
	RaiseIfBankDeleted(ctx context.Context, bankID string) error
}

// Deps are what a recall runs on.
type Deps struct {
	Static *config.StaticConfig
	Clock  clock.Clock
	Scoped func(ctx context.Context, rc *engine.RequestContext, bank string, op engine.Op) (context.Context, engine.Scope, error)
	// Engine runs the hooks of the operation validator; nil runs none.
	Engine *engine.Engine
	Banks  Banks
	// BankConfig is the bank's resolved public configuration.
	BankConfig func(ctx context.Context, bankID string) (*pyjson.OrderedMap, error)
	Pool       *pool.Pool
	ReadPool   *pool.Pool // a replica may lag behind Pool; nil: Pool
	Memories   recall.Memories
	Graph      recall.GraphRetriever
	EmbedQuery func(ctx context.Context, query string) ([]float64, error)
	Analyzer   temporal.QueryAnalyzer
	Reranker   *rerank.CrossEncoder
	Encoding   *tokenizer.Encoding
	Enrich     Enrichment
	// ResolveTagGroups rewrites fuzzy tag-group leaves against the bank's tags; nil leaves
	// groups as given.
	ResolveTagGroups func(ctx context.Context, bankID string, groups []tags.Group) ([]tags.Group, error)
}

// Service runs recalls, at most RecallMaxConcurrent at once.
type Service struct {
	d   Deps
	sem chan struct{}
	// sleep waits between connection-error retries.
	sleep func(ctx context.Context, d time.Duration) error
}

func New(d Deps) *Service {
	if d.ReadPool == nil {
		d.ReadPool = d.Pool
	}
	return &Service{d: d, sem: make(chan struct{}, max(d.Static.RecallMaxConcurrent, 1)), sleep: sleepCtx}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TruncateQuery bounds query to maxTokens tokens of enc; 0 or less disables the cap, and a
// query of at most maxTokens characters is never tokenized.
func TruncateQuery(query string, maxTokens int, enc *tokenizer.Encoding) string {
	if maxTokens <= 0 || utf8.RuneCountInString(query) <= maxTokens {
		return query
	}
	t := enc.Truncate(query, maxTokens)
	if t.OriginalTokens <= maxTokens {
		return query
	}
	return t.Text
}

// FactTypes drops "opinion" from the requested types (nil: every valid type) and refuses
// unknown ones with a 422 naming them sorted.
func FactTypes(requested []string) ([]string, error) {
	if requested == nil {
		requested = recall.DefaultFactTypes
	}
	out := []string{}
	for _, ft := range requested {
		if ft != "opinion" {
			out = append(out, ft)
		}
	}
	var invalid []string
	for _, ft := range out {
		if !slices.Contains(ValidFactTypes, ft) && !slices.Contains(invalid, ft) {
			invalid = append(invalid, ft)
		}
	}
	if len(invalid) > 0 {
		slices.Sort(invalid)
		return nil, &engine.ErrValidation{Status: 422, Reason: fmt.Sprintf("Invalid fact type(s): %s. Must be one of: %s",
			strings.Join(invalid, ", "), strings.Join(ValidFactTypes, ", "))}
	}
	return out, nil
}

func configBool(cfg *pyjson.OrderedMap, key string, def bool) bool {
	if cfg == nil {
		return def
	}
	v, ok := cfg.Get(key)
	if !ok {
		return def
	}
	return pyval.Truthy(v)
}

// ResolveReranking turns cross_encoder into rrf when the bank disables reranking (missing:
// enabled); every other strategy stands.
func ResolveReranking(cfg *pyjson.OrderedMap, reranking string) string {
	if reranking == CrossEncoder && !configBool(cfg, "enable_reranking", true) {
		return RRF
	}
	return reranking
}

// SearchError is the 500 of a failed search: the failure class name and its text.
type SearchError struct {
	Class string
	Err   error
}

func (e *SearchError) Error() string {
	if e.Class == "TimeoutError" {
		return "Failed to search memories (TimeoutError): TimeoutError()"
	}
	if slices.Contains([]string{"Exception", "UpstreamHTTPError", "ServerDisconnectedError", "SocketTimeoutError"}, e.Class) {
		return fmt.Sprintf("Failed to search memories (%s): %s(%s)", e.Class, e.Class, pyval.Repr(e.Err.Error()))
	}
	return fmt.Sprintf("Failed to search memories (%s): %s", e.Class, e.Err.Error())
}

func (e *SearchError) PyClass() string { return "RuntimeError" }

// Cause is the failure of the search stage. It is not Unwrap: a deadline inside the search must
// not read as the caller's own.
func (e *SearchError) Cause() error { return e.Err }

func pyClass(err error) string {
	var c interface{ PyClass() string }
	if errors.As(err, &c) {
		return c.PyClass()
	}
	var pe *pyval.Exception
	if errors.As(err, &pe) {
		return pe.Class
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "TimeoutError"
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return "PostgresError"
	}
	return "Exception"
}

// isConnectionError is the retryable failure of a search attempt: too many connections, cannot
// connect now, or a server error mentioning a connection. A SearchError never is one.
func isConnectionError(err error) bool {
	var se *SearchError
	if errors.As(err, &se) {
		return false
	}
	var pg *pgconn.PgError
	if !errors.As(err, &pg) {
		return false
	}
	return pg.Code == "53300" || pg.Code == "57P03" || strings.Contains(strings.ToLower(pg.Message), "connection")
}

// settings are a recall's inputs once the bank's configuration is applied.
type settings struct {
	req                   Request
	factTypes             []string
	thinkingBudget        int
	rerankerMaxCandidates int
	enableTextSearch      bool
	enableTemporal        bool
	enableGraph           bool
	reranking             string
	recallID              string
	semaphoreWait         time.Duration
	tracer                *trace.Tracer
}

// Recall runs one recall.
func (s *Service) Recall(ctx context.Context, req Request) (result *Result, err error) {
	m := metrics.Default()
	started := clock.MonoNow()
	defer func() { m.RecordRecallPhase(ctx, "recall_async_body", clock.Since(started), true) }()
	ctx, scope, err := s.d.Scoped(ctx, req.RC, req.BankID, engine.OwnHook)
	if err != nil {
		return nil, err
	}
	m.RecordRecallPhase(ctx, "engine_auth", clock.Since(started), false)
	req.Query = TruncateQuery(llm.SanitizeText(req.Query), s.d.Static.RecallMaxQueryTokens, s.d.Encoding)
	factTypes, err := FactTypes(req.FactTypes)
	if err != nil {
		return nil, err
	}
	if len(factTypes) == 0 {
		return &Result{NoTypes: true}, nil
	}
	if req.Reranking == "" {
		req.Reranking = CrossEncoder
	}
	if p := s.d.Reranker.ProviderName(); req.MinScores != nil && req.MinScores.Reranker != nil && req.Reranking == CrossEncoder &&
		slices.Contains(scoring.RankScoreProviders, p) {
		return nil, &engine.ErrValidation{Status: 400, Reason: fmt.Sprintf("min_scores.reranker is not supported with the '%s' reranker: "+
			"its scores are rank positions within each result set, so a floor would keep a fixed share of results regardless "+
			"of relevance. Use min_scores.final, or a pointwise reranker.", p)}
	}
	ask := &plugin.RecallRequest{By: engine.Actor(ctx, req.RC), Bank: req.BankID, Query: req.Query, Budget: req.Budget, MaxTokens: req.MaxTokens,
		MaxEntityTokens: req.MaxEntityTokens, MaxChunkTokens: req.MaxChunkTokens, Trace: req.Trace, Entities: req.IncludeEntities,
		Chunks: req.IncludeChunks, FactTypes: slices.Clone(factTypes), QueryTime: req.QuestionDate, Tags: req.Tags,
		TagsMatch: string(req.TagsMatch), TagGroups: req.TagGroups}
	validateStart := clock.MonoNow()
	if err := s.d.Engine.Ask(ctx, "recall", func(v plugin.OperationValidator) error { return v.ValidateRecall(ctx, ask) }); err != nil {
		return nil, err
	}
	m.RecordRecallPhase(ctx, "validate_pre", clock.Since(validateStart), false)
	req.Tags, req.TagsMatch, req.TagGroups = ask.Tags, tags.Match(ask.TagsMatch), scope.Narrow(ask.TagGroups)
	if err := s.d.Banks.RequireBankExists(ctx, req.BankID); err != nil {
		return nil, err
	}
	defer func() { s.tell(ctx, ask, result, err) }()
	if len(pyre.TokenizeQuery(req.Query)) == 0 {
		return &Result{NoTypes: true}, nil
	}
	tagsStart := clock.MonoNow()
	if s.d.ResolveTagGroups != nil {
		if req.TagGroups, err = s.d.ResolveTagGroups(ctx, req.BankID, req.TagGroups); err != nil {
			return nil, err
		}
	}
	m.RecordRecallPhase(ctx, "fuzzy_tags", clock.Since(tagsStart), false)
	configStart := clock.MonoNow()
	cfg, err := s.d.BankConfig(ctx, req.BankID)
	if err != nil {
		return nil, err
	}
	m.RecordRecallPhase(ctx, "bank_config", clock.Since(configStart), false)
	thinking, err := budget.ResolveThinkingBudget(cfg, req.Budget, req.MaxTokens)
	if err != nil {
		return nil, err
	}
	st := settings{
		req: req, factTypes: factTypes, thinkingBudget: thinking,
		rerankerMaxCandidates: budget.ResolveRerankerMaxCandidates(s.d.Static, req.Budget),
		enableTextSearch:      configBool(cfg, "enable_text_search", true),
		enableTemporal:        configBool(cfg, "enable_temporal_retrieval", true),
		enableGraph:           configBool(cfg, "enable_graph_retrieval", true),
		reranking:             ResolveReranking(cfg, req.Reranking),
	}
	if req.PreferObservations == nil {
		v := configBool(cfg, "recall_prefer_observations", false)
		st.req.PreferObservations = &v
	}
	if req.Prune == nil {
		st.req.Prune = new(configBool(cfg, "recall_decision_model_prune", false))
	}
	if req.Dedup == nil {
		st.req.Dedup = new(configBool(cfg, "recall_decision_model_dedup", false))
	}
	ctx = llm.OperationRun(ctx, &req.BankID, "recall")
	st.recallID = trace.RecallID(req.BankID, s.d.Clock.Now(), ids.NewHex())
	ctx = rerank.WithRecallID(ctx, st.recallID)
	if !req.Quiet {
		slog.InfoContext(ctx, trace.StartLine(st.recallID, req.Query, req.Tags, string(req.TagsMatch)))
		slog.DebugContext(ctx, trace.QueryPreviewLine(st.recallID, req.Query))
	}

	ctx, span := tracing.Start(ctx, "hindsight.recall")
	defer span.End()
	if span.Recording() {
		span.SetStr("hindsight.bank_id", req.BankID)
		span.SetStr("hindsight.query", pyfmt.Slice(req.Query, 0, spanQueryChars))
		span.SetStr("hindsight.fact_types", strings.Join(factTypes, ","))
		span.SetInt("hindsight.thinking_budget", int64(thinking))
		span.SetInt("hindsight.max_tokens", int64(req.MaxTokens))
	}

	if req.Alongside != nil {
		beside, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			req.Alongside(beside, req.Query, cfg)
		}()
		defer func() {
			if err != nil {
				cancel()
			}
			<-done
			cancel()
		}()
	}
	semStart := clock.MonoNow()
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-s.sem }()
	st.semaphoreWait = clock.Since(semStart)
	m.RecordRecallPhase(ctx, "semaphore_acquire", st.semaphoreWait, false)
	var res *Result
	for attempt := 0; ; attempt++ {
		if attempt > maxSearchRetries {
			return nil, &pyval.Exception{Class: "Exception", Msg: RetriesExceeded}
		}
		searchStart := clock.MonoNow()
		res, err = s.search(ctx, st)
		if err == nil {
			m.RecordRecallPhase(ctx, "search_with_retries", clock.Since(searchStart), true)
			break
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if isConnectionError(err) && attempt < maxSearchRetries {
			if err := s.sleep(ctx, time.Duration(0.5*math.Pow(2, float64(attempt))*float64(time.Second))); err != nil {
				return nil, err
			}
			continue
		}
		if gone := s.d.Banks.RaiseIfBankDeleted(ctx, req.BankID); gone != nil {
			return nil, gone
		}
		return nil, err
	}
	if len(res.Facts) == 0 {
		if gone := s.d.Banks.RaiseIfBankDeleted(ctx, req.BankID); gone != nil {
			return nil, gone
		}
	}
	return res, nil
}

func (s *Service) tell(ctx context.Context, ask *plugin.RecallRequest, res *Result, err error) {
	if ctx.Err() != nil {
		return
	}
	s.d.Engine.Tell(ctx, "recall", func(v plugin.OperationValidator) error {
		r := &plugin.RecallResult{Request: ask, Err: err}
		if res != nil {
			for _, f := range res.Facts {
				r.Memories = append(r.Memories, plugin.RecalledMemory{ID: f.ID, Text: f.Text, FactType: f.FactType})
			}
		}
		return v.OnRecallComplete(ctx, r)
	})
}

// temporalWindow is the temporal arm's window: none when the bank disables the arm, the given
// window, else the analyzer's reading of the query (relative to the question date, or the
// naive UTC now).
func (s *Service) temporalWindow(st settings) *temporal.Window {
	if !st.enableTemporal {
		return nil
	}
	if st.req.TemporalWindow != nil {
		return st.req.TemporalWindow
	}
	if s.d.Analyzer == nil {
		return nil
	}
	ref := s.d.Clock.Now().UTC()
	if st.req.QuestionDate != nil {
		ref = *st.req.QuestionDate
	}
	return s.d.Analyzer.Analyze(st.req.Query, ref).Window
}

func strategyBoosts(raw config.JSON) fusion.Boosts {
	out := fusion.Boosts{}
	if len(raw) == 0 {
		return out
	}
	v, err := pyjson.Loads(raw)
	if err != nil {
		return out
	}
	m, _ := v.(*pyjson.OrderedMap)
	if m == nil {
		return out
	}
	for k, lv := range m.All() {
		level, _ := lv.(string)
		out = append(out, fusion.Boost{Strategy: k, Level: level})
	}
	return out
}

func (s *Service) search(ctx context.Context, st settings) (*Result, error) {
	started := clock.MonoNow()
	now, err := scoring.ScoringNow(st.req.QuestionDate, s.d.Clock)
	if err != nil {
		return nil, err
	}
	st.tracer = trace.New(st.req.Trace, trace.Query{Text: st.req.Query, Timestamp: now, Budget: st.thinkingBudget,
		MaxTokens: st.req.MaxTokens, Tags: st.req.Tags, TagsMatch: string(st.req.TagsMatch)})
	metrics.Default().RecordRecallPhase(ctx, "swr_prelude", clock.Since(started), false)
	res, err := s.searchStages(ctx, st, now)
	if err != nil && ctx.Err() == nil {
		return nil, &SearchError{Class: pyClass(err), Err: err}
	}
	return res, err
}

// recordPhases puts the tracer's phases into the metrics, without the two that have no step here and are always 0.
func recordPhases(ctx context.Context, tr *trace.Tracer) {
	for _, p := range tr.Phases() {
		if p.Name != "backend_acquisition" && p.Name != "hydrate_results" {
			metrics.Default().RecordRecallPhase(ctx, p.Name, p.Duration, p.Diagnostic())
		}
	}
}

// spanQueryChars is how much of the query the spans of a recall show.
const spanQueryChars = 100

func endRerankSpan(span *tracing.Span, scored, dropped int) {
	span.SetInt("hindsight.scored_count", int64(scored))
	if dropped > 0 {
		span.SetInt("hindsight.pre_filtered_count", int64(dropped))
	}
	span.End()
}

// radLateWindow (prototype, perf/radical): the date model runs beside the dense and keyword arms.
var radLateWindow = true

func (s *Service) searchStages(ctx context.Context, st settings, now time.Time) (*Result, error) {
	req, cfg, tr := st.req, s.d.Static, st.tracer
	defer recordPhases(ctx, tr)
	tr.AddPhase("backend_acquisition", 0)
	started := clock.MonoNow()
	mark := started
	phase := func(name string, details ...any) {
		tr.AddPhase(name, clock.Since(mark), details...)
		mark = clock.MonoNow()
	}

	span := tracing.StartLeaf(ctx, "hindsight.recall_embedding")
	if span.Recording() {
		span.SetStr("hindsight.bank_id", req.BankID)
		span.SetStr("hindsight.query", pyfmt.Slice(req.Query, 0, spanQueryChars))
	}
	var embedding []float64
	var window *temporal.Window
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		if req.QueryEmbedding != nil {
			embedding = req.QueryEmbedding
			return nil
		}
		var err error
		embedding, err = s.d.EmbedQuery(gctx, req.Query)
		return err
	})
	windowDone := make(chan struct{})
	if radLateWindow {
		go func() {
			defer close(windowDone)
			window = s.temporalWindow(st)
		}()
	} else {
		g.Go(func() error {
			window = s.temporalWindow(st)
			return nil
		})
	}
	err := g.Wait()
	span.End()
	if err != nil {
		return nil, err
	}
	tr.Embedding(embedding)
	phase("generate_query_embedding")

	extractStart := clock.MonoNow()
	q := recall.UnifiedQuery{
		BankID: req.BankID, FactTypes: st.factTypes, QueryEmbedding: pyfmt.ReprFloatList(embedding),
		QueryText: req.Query, Limit: st.thinkingBudget, TemporalWindow: window,
		Filter: recall.Filter{Tags: req.Tags, TagsMatch: req.TagsMatch, TagGroups: req.TagGroups,
			CreatedAfter: req.CreatedAfter, CreatedBefore: req.CreatedBefore},
		EnableTextSearch: st.enableTextSearch, EnableGraph: st.enableGraph,
	}
	if req.MinScores != nil {
		q.MinSemantic, q.MinKeyword = req.MinScores.Semantic, req.MinScores.Keyword
	}
	if radLateWindow {
		q.TemporalWindow = nil
		q.WindowFuture = func() *temporal.Window {
			<-windowDone
			return window
		}
	}
	var graph recall.GraphRetriever
	if st.enableGraph {
		graph = s.d.Graph
	}
	extraction := clock.Since(extractStart)
	storeStart := clock.MonoNow()
	if span = tracing.StartLeaf(ctx, "hindsight.recall_retrieval"); span.Recording() {
		span.SetStr("hindsight.bank_id", req.BankID)
		span.SetStr("hindsight.fact_types", strings.Join(st.factTypes, ","))
		span.SetInt("hindsight.thinking_budget", int64(st.thinkingBudget))
	}
	arms, err := recall.RetrieveAll(ctx, s.d.Memories, s.d.ReadPool, recall.ConnectionBudget(req.ConnectionBudget, cfg.RecallConnectionBudget), cfg, q, graph)
	span.End()
	if radLateWindow {
		<-windowDone
	}
	if err != nil {
		return nil, err
	}
	storeRecall := clock.Since(storeStart)
	if c := cfg.RecallMaxCandidatesPerSource; c > 0 {
		arms.Semantic = fusion.CapPerSource(arms.Semantic, c)
		arms.BM25 = fusion.CapPerSource(arms.BM25, c)
		arms.Graph = fusion.CapPerSource(arms.Graph, c)
		if len(arms.Temporal) > 0 {
			arms.Temporal = fusion.CapPerSource(arms.Temporal, c)
		}
	}
	if storeRecall > 0 {
		tr.AddPhase("store_recall", storeRecall, "diagnostic", true, "note", "subset of parallel_retrieval")
	}
	tr.Arms(st.factTypes, arms.ByType, st.enableTextSearch, st.enableGraph, window)
	tr.EntryPoints(arms.Semantic)
	phase("parallel_retrieval", "semantic_count", len(arms.Semantic), "bm25_count", len(arms.BM25),
		"graph_count", len(arms.Graph), "temporal_count", len(arms.Temporal))
	if extraction > 0 {
		tr.AddPhase("retrieval_temporal_extraction", extraction, "diagnostic", true)
	}
	if storeRecall > 0 {
		tr.AddPhase("retrieval_store_recall", storeRecall, "diagnostic", true)
	}
	lists := [][]*recall.RetrievalResult{arms.Semantic, arms.BM25, arms.Graph}
	if len(arms.Temporal) > 0 {
		lists = append(lists, arms.Temporal)
	}
	span = tracing.StartLeaf(ctx, "hindsight.recall_fusion")
	span.SetStr("hindsight.bank_id", req.BankID)
	span.SetInt("hindsight.semantic_count", int64(len(arms.Semantic)))
	span.SetInt("hindsight.bm25_count", int64(len(arms.BM25)))
	span.SetInt("hindsight.graph_count", int64(len(arms.Graph)))
	span.SetInt("hindsight.temporal_count", int64(len(arms.Temporal)))
	var merged []*recall.MergedCandidate
	if st.reranking == Interleave {
		merged = fusion.InterleaveFusion(lists)
	} else {
		merged = fusion.ReciprocalRankFusion(lists, fusion.DefaultK)
	}
	span.SetInt("hindsight.merged_count", int64(len(merged)))
	span.End()
	tr.Merged(merged)
	boosts := strategyBoosts(cfg.RecallStrategyBoosts)
	phase("rrf_merge", "candidates_merged", len(merged))
	span = tracing.StartLeaf(ctx, "hindsight.recall_rerank")
	span.SetStr("hindsight.bank_id", req.BankID)
	span.SetInt("hindsight.candidates_count", int64(len(merged)))
	trimmed := fusion.TrimMergedCandidates(merged, st.rerankerMaxCandidates, boosts)
	merged = trimmed.Kept
	if trimmed.Dropped > 0 {
		tr.AddPhase("rerank_prefilter", 0, "kept", len(merged), "dropped", trimmed.Dropped,
			"max_candidates", st.rerankerMaxCandidates, "strategy_boosts", boostDetails(boosts), "arm_composition", armComposition(merged))
	}
	tr.AddPhase("hydrate_results", 0, "candidates", len(merged))

	var scored []*recall.ScoredResult
	served := ""
	if st.reranking == CrossEncoder {
		r, err := s.d.Reranker.Rerank(ctx, req.Query, merged, rerank.Options{Now: now, Prune: *req.Prune, Dedup: *req.Dedup,
			Embeddings: func(ctx context.Context, ids []string) map[string][]float32 {
				return s.embeddings(ctx, req.BankID, ids)
			}})
		if err != nil {
			endRerankSpan(span, 0, trimmed.Dropped)
			return nil, err
		}
		scored, served = r.Results, r.Provider
	} else {
		byRRF := slices.Clone(merged)
		slices.SortStableFunc(byRRF, func(a, b *recall.MergedCandidate) int {
			switch {
			case a.RRFScore > b.RRFScore:
				return -1
			case a.RRFScore < b.RRFScore:
				return 1
			}
			return 0
		})
		scored = make([]*recall.ScoredResult, len(byRRF))
		for i, mc := range byRRF {
			scored[i] = recall.NewScoredResult(mc)
		}
	}

	endRerankSpan(span, len(scored), trimmed.Dropped)

	rerankKind := "cross-encoder"
	if st.reranking != CrossEncoder {
		rerankKind = st.reranking + "-passthrough"
	}
	rerankTime := clock.Since(mark)
	mark = clock.MonoNow()
	switch {
	case len(scored) == 0:
	case st.reranking == CrossEncoder && served == rerank.DecisionProvider: // its order is final
	case st.reranking == Interleave:
		for _, sr := range scored {
			sr.Weight = sr.Candidate.RRFScore
		}
	default:
		passthrough := scoring.Stage2Passthrough(st.reranking, served)
		scoring.ApplyCombinedScoring(scored, now, passthrough, scoring.Config{
			RecencyAlpha: cfg.RecencyAlpha, TemporalAlpha: scoring.DefaultTemporalAlpha, ProofCountAlpha: scoring.DefaultProofCountAlpha,
			DecayFunction: cfg.RecencyDecayFunction, LinearWindowDays: cfg.RecencyDecayLinearWindowDays, HalflifeDays: cfg.RecencyDecayHalflifeDays,
		})
		scoring.ApplyPostRerankBoost(scored, boosts, passthrough)
		scoring.SortByWeight(scored)
	}
	if req.MinScores != nil {
		scored, _ = scoring.FilterMinScores(scored, req.MinScores.Reranker, req.MinScores.Final, served)
	}
	tr.Reranked(scored)
	if cfg.RecallTraceRerankerProvider {
		tr.RerankerProvider(served)
	}
	tr.AddPhase("reranking", rerankTime, "reranker_type", rerankKind, "candidates_reranked", len(scored))
	phase("combined_scoring", "candidates_scored", len(scored))
	if *req.PreferObservations && slices.Contains(st.factTypes, "observation") &&
		(slices.Contains(st.factTypes, "world") || slices.Contains(st.factTypes, "experience")) {
		if scored, err = s.preferObservations(ctx, st, scored); err != nil {
			return nil, err
		}
	}

	top := scored[:min(len(scored), st.thinkingBudget*2)]
	out := &Result{}
	chunkTokens := 0
	chunkStart := clock.MonoNow()
	if req.IncludeChunks && len(top) > 0 {
		if out.Chunks, chunkTokens, err = s.chunks(ctx, st, top); err != nil {
			return nil, err
		}
	}
	if req.IncludeChunks {
		tr.AddPhase("chunk_fetch", clock.Since(chunkStart), "chunks_returned", len(out.Chunks), "chunk_tokens", chunkTokens)
	}
	mark = clock.MonoNow()
	ids := make([]string, len(top))
	textByID := make(map[string]string, len(top))
	for i, sr := range top {
		ids[i] = sr.ID()
		textByID[sr.ID()] = sr.Retrieval().Text
	}
	sel := budget.SelectFactsWithinBudget(ids, textByID, req.MaxTokens, s.d.Encoding.Count)
	selected := make(map[string]bool, len(sel.IDs))
	for _, id := range sel.IDs {
		selected[id] = true
	}
	kept := make([]*recall.ScoredResult, 0, len(sel.IDs))
	for _, sr := range top {
		if selected[sr.ID()] {
			kept = append(kept, sr)
		}
	}
	phase("token_filtering", "results_selected", len(kept), "tokens_used", sel.TotalTokens,
		"max_tokens", req.MaxTokens, "truncated", sel.Truncated)
	tr.Visits(scored)
	factTypes := make([]string, len(kept))
	for i, sr := range kept {
		factTypes[i] = sr.Retrieval().FactType
	}
	serialized := 0
	if tr.Enabled() {
		serialized = len(kept)
	}
	phase("result_serialization", "results_serialized", serialized)
	if req.IncludeSourceFacts {
		if err := s.sourceFacts(ctx, st, kept, out); err != nil {
			return nil, err
		}
		phase("source_fact_fetch", "source_facts_returned", len(out.SourceFacts))
	}
	mark = clock.MonoNow()
	var entityMap map[string][]pg.RecallEntity
	if req.IncludeEntities && len(kept) > 0 {
		if entityMap, err = s.entities(ctx, kept, out); err != nil {
			return nil, err
		}
	}
	passthrough := st.reranking != CrossEncoder || served == "rrf" || slices.Contains(scoring.RankScoreProviders, served)
	for _, sr := range kept {
		sc := Scores{Final: sr.Weight, Semantic: sr.Candidate.ArmScores.Semantic, Keyword: sr.Candidate.ArmScores.Keyword}
		if !passthrough {
			v := sr.CrossEncoderScoreNormalized
			sc.Reranker = &v
		}
		if err := checkMetadata(sr.Retrieval()); err != nil {
			return nil, err
		}
		f := Fact{RetrievalResult: sr.Retrieval(), Scores: sc}
		if ents, ok := entityMap[sr.ID()]; ok {
			f.Entities = make([]string, len(ents))
			for i, e := range ents {
				f.Entities[i] = e.CanonicalName
			}
		}
		if req.IncludeSourceFacts {
			f.SourceFactIDs = out.SourceFactIDs[sr.ID()]
		}
		out.Facts = append(out.Facts, f)
	}
	phase("entity_build", "entities_returned", len(out.Entities))
	if st.semaphoreWait > 0 {
		tr.AddPhase("semaphore_wait", st.semaphoreWait, "diagnostic", true)
	}
	out.Trace = tr.Finalize(kept, clock.Since(started))
	if !req.Quiet {
		total := clock.Since(started)
		lines := []string{trace.QueryLine(st.recallID, req.Query, st.thinkingBudget, req.MaxTokens, req.Tags, string(req.TagsMatch))}
		lines = append(lines, tr.LogLines(total)...)
		lines = append(lines, trace.CompleteLine(st.recallID, trace.Summary{Facts: len(kept), FactTokens: sel.TotalTokens,
			Chunks: len(out.Chunks), ChunkTokens: chunkTokens, Entities: len(out.Entities), FactTypes: factTypes,
			Total: total, SemaphoreWait: st.semaphoreWait}))
		slog.InfoContext(ctx, "\n"+strings.Join(lines, "\n"))
	}
	return out, nil
}

func boostDetails(boosts fusion.Boosts) any {
	if len(boosts) == 0 {
		return nil
	}
	m := pyjson.NewOrderedMap()
	for _, b := range boosts {
		m.Set(b.Strategy, b.Level)
	}
	return m
}

// armComposition counts how many of the candidates each arm surfaced.
func armComposition(merged []*recall.MergedCandidate) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for _, c := range merged {
		for _, r := range c.SourceRanks {
			arm := strings.TrimSuffix(r.Key, "_rank")
			n, _ := m.Get(arm)
			count, _ := n.(int)
			m.Set(arm, count+1)
		}
	}
	return m
}

// checkMetadata refuses a fact whose stored metadata is not a JSON object, as building the
// reference's MemoryFact does.
func checkMetadata(r *recall.RetrievalResult) error {
	if r.OtherMetadata == nil {
		return nil
	}
	return &pyval.Exception{Class: "ValidationError", Msg: fmt.Sprintf(
		"1 validation error for MemoryFact\nmetadata\n  Input should be a valid dictionary [type=dict_type, input_value=%s, input_type=%s]"+
			"\n    For further information visit https://errors.pydantic.dev/2.14/v/dict_type",
		pyval.Repr(r.OtherMetadata), pyval.TypeName(r.OtherMetadata))}
}
