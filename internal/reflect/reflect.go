package reflect

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/directives"
	"github.com/nkopylov/hindsight-go-port/internal/doc"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	knowledge "github.com/nkopylov/hindsight-go-port/internal/knowledge/service"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	reflectp "github.com/nkopylov/hindsight-go-port/internal/prompts/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/tools"
	pgstore "github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// Budget levels and the share of reflect_max_iterations each gets.
var budgetMultipliers = map[string]float64{"low": 0.5, "mid": 1.0, "high": 2.0}

// Request is one reflect: the caller's question and the options that shape the loop.
type Request struct {
	RC     *engine.RequestContext
	BankID string
	Query  string
	// Context is extra context for the agent; nil is none.
	Context *string
	// Budget is low, mid or high; "" is low.
	Budget         string
	MaxTokens      int
	ResponseSchema *pyjson.OrderedMap
	Tags           []string
	TagsMatch      tags.Match
	TagGroups      []tags.Group
	// ApplyAllDirectives applies every active directive, ignoring the tag scope.
	ApplyAllDirectives    bool
	ExcludeMentalModelIDs []string
	// FactTypes nil retrieves every type.
	FactTypes           []string
	ExcludeMentalModels bool

	RecallIncludeChunks         *bool
	RecallMaxTokens             *int
	RecallChunksMaxTokens       *int
	ObservationsMaxTokens       *int
	ObservationsIncludeEntities *bool
	MentalModelsSearchMaxTokens *int

	CreatedAfter, CreatedBefore *time.Time
	AnswerAsDocument            bool
	// Abstain allows an empty answer: retrieval that does not answer the query gives Abstained.
	Abstain bool
	// EvidenceTextOnly shows the model each retrieved memory as its text and dates only.
	EvidenceTextOnly bool
	// OperationLabel is "reflect" (empty) or a mental-model refresh label.
	OperationLabel string
	// SessionCheck is the check a coding agent's session runs by itself.
	SessionCheck bool
	// MaxLLMCalls caps the run's LLM calls (Params.MaxLLMCalls); nil is no cap.
	MaxLLMCalls *int
}

// Fact is a memory or mental model the answer is based on. Tags and Metadata nil are None.
type Fact struct {
	ID, Text, FactType                                                    string
	Context, OccurredStart, OccurredEnd, MentionedAt, DocumentID, ChunkID *string
	Tags                                                                  []string
	Metadata                                                              *pyjson.OrderedMap
}

// BasedOn is the evidence of an answer, by fact type in the order the result reports it.
type BasedOn struct {
	World, Experience, Opinion, Observation []Fact
	MentalModels                            []Fact
	Directives                              []DirectiveInfo
}

// Memories are the world, experience, opinion and observation facts in that order.
func (b *BasedOn) Memories() []Fact {
	return slices.Concat(b.World, b.Experience, b.Opinion, b.Observation)
}

// ReflectResult is a finished reflect.
type ReflectResult struct {
	Text string
	// Abstained is an Abstain request whose retrieval did not answer it: Text is empty.
	Abstained             bool
	Document              *doc.Document
	BasedOn               BasedOn
	StructuredOutput      *pyjson.OrderedMap
	StructuredOutputError *string
	Usage                 llm.TokenUsage
	ToolTrace             []ToolCall
	LLMTrace              []LLMCall
	DirectivesApplied     []DirectiveInfo
}

// TimeoutError is a reflect that ran past reflect_wall_timeout.
type TimeoutError struct{ Msg string }

func (e *TimeoutError) Error() string   { return e.Msg }
func (e *TimeoutError) PyClass() string { return "TimeoutError" }

// LLMNotAvailableError is a reflect with LLM provider "none".
type LLMNotAvailableError struct{ Msg string }

func (e *LLMNotAvailableError) Error() string   { return e.Msg }
func (e *LLMNotAvailableError) PyClass() string { return "LLMNotAvailableError" }

// Service runs reflects over the engine's bank, directives, tools and the reflect LLM.
type Service struct {
	Engine     *engine.Engine
	Banks      *banks.Service
	Directives *directives.Service
	Tools      *tools.Tools
	Store      *pgstore.Store
	// ResolveTagGroups resolves the fuzzy leaves of tag groups against the bank's tags.
	ResolveTagGroups func(ctx context.Context, bankID string, groups []tags.Group) ([]tags.Group, error)
	EmbedQuery       func(ctx context.Context, q string) ([]float64, error)
	// LLM is the reflect model; nil with provider "none".
	LLM      *llm.Provider
	Encoding *tokenizer.Encoding
}

func intOption(v any) (int, bool) {
	switch x := v.(type) {
	case int64:
		return int(x), true
	case float64:
		return int(x), true
	case int:
		return x, true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func configGet(cfg *pyjson.OrderedMap, key string, def any) any {
	if cfg == nil {
		return def
	}
	if v, ok := cfg.Get(key); ok {
		return v
	}
	return def
}

func reflectOption(override any, defaults *pyjson.OrderedMap, key string, shipped any) any {
	if override != nil {
		return override
	}
	if defaults != nil {
		if v, ok := defaults.Get(key); ok && v != nil {
			return v
		}
	}
	return shipped
}

func intPtrAny(p *int) any {
	if p == nil {
		return nil
	}
	return int64(*p)
}

func boolPtrAny(p *bool) any {
	if p == nil {
		return nil
	}
	return *p
}

func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	st := &s.Engine.Config.Static
	return s.Engine.Pool.AcquireWithRetry(ctx, time.Duration(st.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

// Reflect answers req with the agent loop over the bank's tools, then builds the evidence the
// answer cites.
func (s *Service) Reflect(ctx context.Context, req Request) (*ReflectResult, error) {
	timeline := []timelineMark{{"entry", clock.MonoNow()}}
	mark := func(step string) { timeline = append(timeline, timelineMark{step, clock.MonoNow()}) }
	e := s.Engine
	st := &e.Config.Static
	query := llm.SanitizeText(req.Query)
	var agentContext string
	if req.Context != nil {
		agentContext = llm.SanitizeText(*req.Context)
	}
	if pyfmt.Strip(query) == "" && pyfmt.Strip(agentContext) == "" {
		return nil, &engine.ErrValue{Msg: "Reflect requires a non-empty query."}
	}
	if st.LLMProvider == "none" || s.LLM == nil {
		return nil, &LLMNotAvailableError{Msg: "Reflect requires an LLM provider. Current provider is set to 'none'. " +
			"Set HINDSIGHT_API_LLM_PROVIDER to a real provider (e.g., openai, anthropic, gemini)."}
	}
	ctx, scope, err := e.Scoped(ctx, req.RC, req.BankID, engine.OwnHook)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ask := &plugin.ReflectRequest{By: engine.Actor(ctx, req.RC), Bank: req.BankID, Query: query, Budget: req.Budget, Context: agentContext,
		Operation: plugin.Reflect}
	if req.SessionCheck {
		ask.Operation = plugin.SessionCheck
	}
	if err := e.Ask(ctx, "reflect", func(v plugin.OperationValidator) error { return v.ValidateReflect(ctx, ask) }); err != nil {
		return nil, err
	}
	bankID := req.BankID
	label := req.OperationLabel
	if label == "" {
		label = "reflect"
	}
	tagGroups := scope.Narrow(req.TagGroups)
	requestedTagGroups := tagGroups
	if s.ResolveTagGroups != nil && tagGroups != nil {
		if tagGroups, err = s.ResolveTagGroups(ctx, bankID, tagGroups); err != nil {
			return nil, err
		}
	}
	clk := e.Clock
	if clk == nil {
		clk = clock.Real{}
	}
	prefix := bankID
	if r := []rune(prefix); len(r) > 8 {
		prefix = string(r[:8])
	}
	reflectID := fmt.Sprintf("%s-%d-%s", prefix, clk.Now().UnixMilli()%100000, ids.NewHex()[:6])
	tagsInfo := ""
	if len(req.Tags) > 0 {
		tagsInfo = fmt.Sprintf(", tags=%s (%s)", pyval.ReprStrings(req.Tags), string(matchOr(req.TagsMatch)))
	}
	slog.Info(fmt.Sprintf("[REFLECT %s] Starting agentic reflect, query_length=%d%s", reflectID, pyfmt.Len(query), tagsInfo))
	slog.Debug(fmt.Sprintf("[REFLECT %s] query preview: %s", reflectID, pyval.Repr(pyfmt.Slice(query, 0, 50))))

	mark("validate")
	profile, err := s.Banks.EnsureProfile(ctx, req.RC, bankID)
	if err != nil {
		return nil, err
	}
	mark("profile")
	resolved, err := e.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return nil, err
	}
	mark("config")
	budget := req.Budget
	if budget == "" {
		budget = "low"
	}
	mult, ok := budgetMultipliers[budget]
	if !ok {
		mult = 1.0
	}
	maxIterations := max(1, int(float64(st.ReflectMaxIterations)*mult))
	wallTimeout := st.ReflectWallTimeout

	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	fresh, err := s.Store.ConsolidationFreshness(ctx, c.Conn, bankID)
	c.Release()
	if err != nil {
		return nil, err
	}
	mark("freshness")

	cfg, err := e.Resolver.BankConfig(ctx, bankID, true)
	if err != nil {
		return nil, err
	}
	sourceFactsMaxTokens, _ := intOption(configGet(cfg, "reflect_source_facts_max_tokens", int64(-1)))
	defaults, _ := configGet(cfg, "reflect_default_options", nil).(*pyjson.OrderedMap)
	obsMaxTokens, _ := intOption(reflectOption(intPtrAny(req.ObservationsMaxTokens), defaults,
		"reflect_search_observations_max_tokens", int64(DefaultObservationsToolMaxTokens)))
	obsEntities := pyval.Truthy(reflectOption(boolPtrAny(req.ObservationsIncludeEntities), defaults,
		"reflect_search_observations_include_entities", true))
	mmSearchMaxTokens, _ := intOption(reflectOption(intPtrAny(req.MentalModelsSearchMaxTokens), defaults,
		"reflect_search_mental_models_max_tokens", int64(tools.DefaultMentalModelsSearchMaxTokens)))

	includeChunks := pyval.Truthy(configGet(cfg, "recall_include_chunks", true))
	if req.RecallIncludeChunks != nil {
		includeChunks = *req.RecallIncludeChunks
	}
	storeText := pyval.Truthy(configGet(cfg, "store_document_text", true))
	if !storeText {
		includeChunks = false
	}
	recallMaxTokens, _ := intOption(configGet(cfg, "recall_max_tokens", int64(2048)))
	if req.RecallMaxTokens != nil {
		recallMaxTokens = *req.RecallMaxTokens
	}
	recallChunksMaxTokens, _ := intOption(configGet(cfg, "recall_chunks_max_tokens", int64(1000)))
	if req.RecallChunksMaxTokens != nil {
		recallChunksMaxTokens = *req.RecallChunksMaxTokens
	}
	limits := ToolLimits{RecallMaxTokens: recallMaxTokens, RecallChunkMaxTokens: recallChunksMaxTokens,
		ObservationsMaxTokens: obsMaxTokens, MentalModelsReadMaxTokens: DefaultMentalModelsReadMaxTokens}

	includeObservations := req.FactTypes == nil || slices.Contains(req.FactTypes, "observation")
	recallFactTypes := []string{}
	ft := req.FactTypes
	if len(ft) == 0 {
		ft = []string{"world", "experience"}
	}
	for _, f := range ft {
		if f == "world" || f == "experience" {
			recallFactTypes = append(recallFactTypes, f)
		}
	}
	filter := tools.Filter{Tags: req.Tags, TagsMatch: req.TagsMatch, TagGroups: tagGroups,
		CreatedAfter: req.CreatedAfter, CreatedBefore: req.CreatedBefore}
	funcs := s.toolFuncs(req, bankID, filter, requestedTagGroups, recallFactTypes, includeChunks, mmSearchMaxTokens,
		sourceFactsMaxTokens, obsEntities, scope, fresh, resolved.Get("enable_text_search") == false)

	dopts := directives.ListOptions{}
	if !req.ApplyAllDirectives {
		dopts = directives.ListOptions{Tags: req.Tags, Match: req.TagsMatch, Groups: tagGroups, IsolationMode: true}
	}
	dirs, err := s.ActiveDirectives(ctx, req.RC, bankID, dopts)
	if err != nil {
		return nil, err
	}
	if len(dirs) > 0 {
		slog.Info(fmt.Sprintf("[REFLECT %s] Loaded %d directives", reflectID, len(dirs)))
	}
	hasMentalModels := false
	if !req.ExcludeMentalModels {
		c, err := s.acquire(ctx)
		if err != nil {
			return nil, err
		}
		var n int64
		err = c.Conn.QueryRow(ctx, "SELECT COUNT(*) FROM "+e.Names.Table(ctx, "mental_models")+" WHERE bank_id = $1", bankID).Scan(&n)
		c.Release()
		if err != nil {
			return nil, err
		}
		hasMentalModels = n > 0
		if hasMentalModels {
			slog.Info(fmt.Sprintf("[REFLECT %s] Bank has %d mental models", reflectID, n))
		}
	}
	mark("directives_and_pages")

	var lang string
	if v, ok := resolved.Get("llm_output_language").(string); ok {
		lang = v
	} else if st.LLMOutputLanguage != nil {
		lang = *st.LLMOutputLanguage
	}
	tz := time.UTC
	if name, _ := resolved.Get("default_timezone").(string); name != "" {
		if tz, err = time.LoadLocation(name); err != nil {
			return nil, err
		}
	}
	disp := map[string]int{"skepticism": profile.Disposition.Skepticism, "literalism": profile.Disposition.Literalism,
		"empathy": profile.Disposition.Empathy}
	maxTokens := req.MaxTokens
	p := Params{
		LLM: s.LLM, BankID: bankID, Query: query, Context: agentContext,
		Profile: reflectp.BankProfile{Name: profile.Name, Mission: profile.Mission, Disposition: disp},
		Tools:   funcs, MaxIterations: maxIterations, MaxTokens: &maxTokens, ResponseSchema: req.ResponseSchema,
		Directives: dirs, HasMentalModels: hasMentalModels, IncludeObservations: includeObservations,
		IncludeRecall: len(recallFactTypes) > 0, Budget: budget, MaxContextTokens: st.ReflectMaxContextTokens,
		OutputLanguage: lang, StoreDocumentText: storeText, AnswerAsDocument: req.AnswerAsDocument,
		ObservationsShowSourceFacts: sourceFactsMaxTokens != -1, Abstain: req.Abstain, EvidenceTextOnly: req.EvidenceTextOnly,
		ToolLimits: &limits, ReflectID: reflectID, TZ: tz, Clock: clk, Encoding: s.Encoding,
		Temperature: st.LLMTemperatureReflect, StrictToolTurns: st.LLMStrictSchemaReflectToolTurns,
		StrictStructured: st.LLMStrictSchemaReflect, MaxCompletionTokens: st.ReflectMaxCompletionTokens, MaxLLMCalls: req.MaxLLMCalls,
	}

	refresh := strings.HasSuffix(req.OperationLabel, "refresh_mental_model")
	useDecision, decided := resolved.Get("reflect_use_decision_model"), ""
	if refresh {
		useDecision = resolved.Get("mental_model_refresh_use_decision_model")
	}
	if dm := e.Decision.Reflect; dm != nil && pyval.Truthy(useDecision) {
		p.Decision, decided = dm, ", decision model "+dm.Name
	}
	if !refresh { // a refresh has its own span
		var span *tracing.Span
		ctx, span = tracing.StartOperation(ctx, "reflect", bankID)
		defer span.End()
	}
	op := label
	tc := llm.OperationTraceContext(ctx, &bankID, &op, nil)
	if tc != nil {
		ctx = llm.WithTraceContext(ctx, tc)
	}
	ctx = llm.WithSafetySettings(ctx, resolved.Get(llm.SafetySettingsField))
	start := clock.MonoNow()
	res, timedOut, err := runWithin(ctx, time.Duration(wallTimeout)*time.Second, refresh, clock.Monotonic{},
		func(ctx context.Context) (*Result, error) { return Run(ctx, p) })
	if err != nil {
		if timedOut {
			mark("agent")
			slog.Error(fmt.Sprintf("[REFLECT %s] Wall-clock timeout after %.1fs (limit: %ds) | %s | query_length=%d", reflectID,
				clock.Since(start).Seconds(), wallTimeout, stepTimings(timeline), pyfmt.Len(query)))
			return nil, &TimeoutError{Msg: fmt.Sprintf("Reflect operation timed out after %d seconds. "+
				"Consider reducing the budget or simplifying the query.", wallTimeout)}
		}
		if ctx.Err() != nil {
			slog.Info(fmt.Sprintf("[REFLECT %s] Cancelled after %.1fs: client disconnected", reflectID, clock.Since(start).Seconds()))
		}
		return nil, err
	}
	out := &ReflectResult{Text: res.Text, Abstained: res.Abstained, Document: res.Document, StructuredOutput: res.StructuredOutput,
		StructuredOutputError: res.StructuredOutputError, Usage: res.Usage, ToolTrace: res.ToolTrace, LLMTrace: res.LLMTrace,
		DirectivesApplied: res.DirectivesApplied}
	if out.BasedOn, err = s.basedOn(ctx, bankID, res, dirs); err != nil {
		return nil, err
	}
	slog.Info(fmt.Sprintf("[REFLECT %s] Complete: %d chars, %d iterations, %d tool calls%s | total=%dms", reflectID,
		len([]rune(res.Text)), res.Iterations, res.ToolsCalled, decided, clock.Since(start).Milliseconds()))
	e.Tell(ctx, "reflect", func(v plugin.OperationValidator) error {
		return v.OnReflectComplete(ctx, &plugin.ReflectResult{Request: ask, Text: out.Text, InputTokens: int(out.Usage.InputTokens),
			OutputTokens: int(out.Usage.OutputTokens), TotalTokens: int(out.Usage.TotalTokens)})
	})
	return out, nil
}

// ActiveDirectives are the bank's first 100 active directives in o's scope.
func (s *Service) ActiveDirectives(ctx context.Context, rc *engine.RequestContext, bankID string, o directives.ListOptions) ([]Directive, error) {
	limit := int64(100)
	o.Match, o.ActiveOnly, o.Limit = matchOr(o.Match), true, &limit
	page, err := s.Directives.List(ctx, rc, bankID, o)
	if err != nil {
		return nil, err
	}
	var out []Directive
	for _, d := range page.Items {
		out = append(out, Directive{ID: d.ID, Name: d.Name, Content: d.Content})
	}
	return out, nil
}

func matchOr(m tags.Match) tags.Match {
	if m == "" {
		return tags.Any
	}
	return m
}

func (s *Service) toolFuncs(req Request, bankID string, filter tools.Filter, requestedTagGroups []tags.Group,
	recallFactTypes []string, includeChunks bool, mmSearchMaxTokens, sourceFactsMaxTokens int, obsEntities bool,
	scope engine.Scope, fresh pgstore.Freshness, noTextSearch bool) ToolFuncs {
	withConn := func(ctx context.Context, f func(c *pool.Conn) (*pyjson.OrderedMap, error)) (*pyjson.OrderedMap, error) {
		c, err := s.acquire(ctx)
		if err != nil {
			return nil, err
		}
		defer c.Release()
		return f(c)
	}
	strIDs := func(xs []any) []string {
		out := make([]string, len(xs))
		for i, x := range xs {
			out[i] = pyStr(x)
		}
		return out
	}
	excluded := map[string]bool{}
	for _, id := range req.ExcludeMentalModelIDs {
		excluded[id] = true
	}
	var recallTypes []string
	if req.FactTypes != nil {
		recallTypes = recallFactTypes
	}
	recallFilter := filter
	recallFilter.TagGroups = requestedTagGroups
	refresh, maxPictures := strings.HasSuffix(req.OperationLabel, "refresh_mental_model"), s.maxPictures()
	return ToolFuncs{
		SearchMentalModels: func(ctx context.Context, q any, n int) (*pyjson.OrderedMap, error) {
			vec, err := s.EmbedQuery(ctx, pyStr(q))
			if err != nil {
				return nil, err
			}
			return withConn(ctx, func(c *pool.Conn) (*pyjson.OrderedMap, error) {
				return s.Tools.SearchMentalModels(ctx, c.Conn, bankID, pyStr(q), vec, tools.MentalModelsOptions{
					MaxResults: n, FullPagesMaxTokens: mmSearchMaxTokens, Tags: filter.Tags, TagsMatch: filter.TagsMatch,
					TagGroups: filter.TagGroups, ExcludeIDs: req.ExcludeMentalModelIDs, LastMemoryWriteAt: fresh.LastMemoryWriteAt,
					NoTextSearch: noTextSearch})
			})
		},
		ReadMentalModels: func(ctx context.Context, idList []any, n int) (*pyjson.OrderedMap, error) {
			wanted := []string{}
			for _, id := range strIDs(idList) {
				if !excluded[id] {
					wanted = append(wanted, id)
				}
			}
			return withConn(ctx, func(c *pool.Conn) (*pyjson.OrderedMap, error) {
				return s.Tools.ReadMentalModels(ctx, c.Conn, bankID, wanted, n, scope.Read)
			})
		},
		SearchObservations: func(ctx context.Context, q any, n int) (*pyjson.OrderedMap, error) {
			return s.Tools.SearchObservations(ctx, req.RC, bankID, pyStr(q), tools.ObservationsOptions{Filter: filter,
				MaxTokens: n, PendingConsolidation: int(fresh.Pending), SourceFactsMaxTokens: sourceFactsMaxTokens,
				IncludeEntities: obsEntities})
		},
		Recall: func(ctx context.Context, q any, n, chunks int) (*pyjson.OrderedMap, []knowledge.Picture, error) {
			return s.Tools.Recall(ctx, req.RC, bankID, pyStr(q), tools.RecallOptions{Filter: recallFilter, MaxTokens: n,
				ConnectionBudget: 1, MaxChunkTokens: chunks, FactTypes: recallTypes, IncludeChunks: includeChunks,
				IncludeDocuments: !refresh, MaxPictures: maxPictures})
		},
		Expand: func(ctx context.Context, idList []any) (*pyjson.OrderedMap, error) {
			return withConn(ctx, func(c *pool.Conn) (*pyjson.OrderedMap, error) {
				return s.Tools.Expand(ctx, c.Conn, bankID, strIDs(idList), filter.Tags, filter.TagsMatch, filter.TagGroups)
			})
		},
	}
}

// maxPictures is how many pictures of linked knowledge banks one recall may show the model: none unless it is known to
// read images.
func (s *Service) maxPictures() int {
	cfg := s.Tools.Static
	if !cfg.ReflectKBSearchImages {
		return 0
	}
	vision := cfg.ReflectLLMVision
	if vision == nil {
		vision = s.LLM.SupportsVision()
	}
	if vision == nil || !*vision {
		return 0
	}
	return cfg.ReflectKBSearchMaxImages
}

type timelineMark struct {
	step string
	at   time.Time
}

// stepTimings is "step=Nms" per step, each the time since the mark before it.
func stepTimings(marks []timelineMark) string {
	parts := make([]string, 0, len(marks))
	for i := 1; i < len(marks); i++ {
		parts = append(parts, fmt.Sprintf("%s=%dms", marks[i].step, marks[i].at.Sub(marks[i-1].at).Milliseconds()))
	}
	return strings.Join(parts, " ")
}
