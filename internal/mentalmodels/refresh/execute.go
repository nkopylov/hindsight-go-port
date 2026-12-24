package refresh

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/doc"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels/refreshtypes"
	"github.com/nkopylov/hindsight-go-port/internal/prompts/delta"
	reflectp "github.com/nkopylov/hindsight-go-port/internal/prompts/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/tools"
	pgstore "github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

// LegacyPendingPlaceholder is the body older versions stored on a page before its first refresh.
const LegacyPendingPlaceholder = mentalmodels.LegacyPendingPlaceholder

const (
	defaultBudget         = "mid"
	defaultReflectTokens  = 4096
	defaultDocumentBudget = 2048
	defaultOperationLabel = "refresh_mental_model"
)

// Model is the mental model a refresh runs over, as read before the run.
type Model struct {
	ID string
	// Name "" falls back to ID.
	Name        string
	Tags        []string
	Trigger     *pyjson.OrderedMap
	Content     *string
	SourceQuery string
	// ReflectResponse is the stored reflect_response object; nil when absent.
	ReflectResponse  *pyjson.OrderedMap
	MaxTokens        *int
	LastMemorySeenAt *time.Time
	LastRefreshedAt  *time.Time
}

// TrackingRow is what a delta refresh reads back from the model's row: the source query of its
// last refresh and the stored structure (a decoded JSON value, a JSON string, or nil).
type TrackingRow struct {
	LastRefreshedSourceQuery *string
	StructuredContent        any
}

// NewestQuery bounds a newest-memory reading to a scope and the window (Since, Until].
type NewestQuery struct {
	Until     time.Time
	Since     *time.Time
	FactTypes []string
	Tags      []string
	TagsMatch tags.Match
	TagGroups []tags.Group
}

// Store is the reads a refresh makes.
type Store interface {
	// TrackingRow is nil when the row is gone.
	TrackingRow(ctx context.Context, bankID, id string) (*TrackingRow, error)
	LiveMemoryIDs(ctx context.Context, bankID string, ids []string) (map[string]bool, error)
	PendingConsolidation(ctx context.Context, bankID string) (int64, error)
	// RefreshCutoff is the database's current timestamp, nil when the row is gone.
	RefreshCutoff(ctx context.Context, bankID, id string) (*time.Time, error)
	// CurrentMemorySeenAt is COALESCE(last_memory_seen_at, last_refreshed_at) of the row.
	CurrentMemorySeenAt(ctx context.Context, bankID, id string) (*time.Time, error)
	// OpenWritesFloor is a time every memory write not yet visible is stamped at or after, nil when
	// it cannot tell. It is read before NewestMemoryUpdatedAt.
	OpenWritesFloor(ctx context.Context) *time.Time
	NewestMemoryUpdatedAt(ctx context.Context, bankID string, q NewestQuery) (*time.Time, error)
	// MemoriesUpdatedBetween are the memories NewestMemoryUpdatedAt looks at, oldest first.
	MemoriesUpdatedBetween(ctx context.Context, bankID string, q NewestQuery, limit int) ([]pgstore.StoredMemory, error)
	// CountSiblingDocuments counts the other refreshed models in scope, excluding
	// scope.ExcludeMentalModelIDs.
	CountSiblingDocuments(ctx context.Context, bankID string, scope refreshtypes.Scope) (int64, error)
}

// Reflector runs the reflect pass of a refresh.
type Reflector interface {
	Reflect(ctx context.Context, req reflect.Request) (*reflect.ReflectResult, error)
}

// BankConfig is the part of a bank's resolved config a refresh reads.
type BankConfig struct {
	EnableObservations bool
	// Timezone is default_timezone, the zone the delta prompt shows fact dates in; "" is UTC.
	Timezone string
	// GateDelta is mental_model_delta_use_decision_model.
	GateDelta bool
}

// Deps are the ports a refresh runs over.
type Deps struct {
	Store   Store
	Reflect Reflector
	// Gate is nil without a decision model.
	Gate *Gate
	// BankConfig resolves the bank's config; called only when the stored document cites facts, a
	// delta edit is asked for or there is a Gate.
	BankConfig func(ctx context.Context, bankID string) (BankConfig, error)
	// OpLLM is the LLM of the delta and retraction calls, asked for at most once per run.
	OpLLM func(ctx context.Context) (doc.Caller, error)
	// Monotonic times the run.
	Monotonic clock.Clock
	Encoding  *tokenizer.Encoding

	ReflectMaxCompletionTokens *int
	Temperature                *float64
	StrictSchema               bool
}

// Params are the per-run inputs besides the model.
type Params struct {
	RC     *engine.RequestContext
	BankID string
	// Mode overrides trigger.mode for this run; "" keeps it.
	Mode refreshtypes.RefreshMode
	// RejectionFeedback lists why earlier drafts were rejected; "" is none.
	RejectionFeedback string
	// OperationLabel "" is refresh_mental_model.
	OperationLabel string
}

// Run is everything one refresh pass produced, before anything is written.
type Run struct {
	MentalModelID      string
	Name               string
	RequestedMode      refreshtypes.RefreshMode
	EffectiveMode      refreshtypes.RefreshMode
	ModeFallbackReason *refreshtypes.ModeFallbackReason
	Scope              refreshtypes.Scope
	Window             refreshtypes.Window
	Facts              refreshtypes.FactCounts
	CurrentContent     string
	CandidateContent   string
	FinalContent       string
	FinalStructured    *doc.Document
	DeltaOperations    *refreshtypes.DeltaOperations
	// ReflectResponse is the reflect_response payload to persist.
	ReflectResponse    *pyjson.OrderedMap
	SourceQuery        string
	ProcessedWatermark *time.Time
	Outcome            refreshtypes.RefreshOutcome
	Retraction         *refreshtypes.Retraction
	ToolCalls          []refreshtypes.TraceToolCall
	LLMCalls           []refreshtypes.LLMCallTrace
	Usage              llm.TokenUsage
	DurationMs         int64
	Warnings           []string
}

// ToTrace renders the run as a trace recorded at recordedAt; tool outputs are kept only when
// includeToolOutputs is set.
func (r *Run) ToTrace(recordedAt time.Time, includeToolOutputs bool) refreshtypes.Trace {
	calls := slices.Clone(r.ToolCalls)
	if !includeToolOutputs {
		for i := range calls {
			calls[i].Output = nil
		}
	}
	usage := r.Usage
	return refreshtypes.Trace{RecordedAt: &recordedAt, EffectiveMode: r.EffectiveMode,
		ModeFallbackReason: r.ModeFallbackReason, Outcome: r.Outcome, ToolCalls: calls, LLMCalls: r.LLMCalls,
		DeltaOperations: r.DeltaOperations, Retraction: r.Retraction, Usage: &usage, DurationMs: r.DurationMs,
		Warnings: r.Warnings}
}

func fallbackPtr(r refreshtypes.ModeFallbackReason) *refreshtypes.ModeFallbackReason { return &r }

func isCancel(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func intValue(v any) *int {
	switch x := v.(type) {
	case int64:
		n := int(x)
		return &n
	case float64:
		n := int(x)
		return &n
	case bool:
		n := 0
		if x {
			n = 1
		}
		return &n
	}
	return nil
}

func stringList(v any, what string) ([]string, error) {
	if v == nil {
		return nil, nil
	}
	items, ok := v.([]any)
	if !ok {
		return nil, pyval.ValueError(what + " must be a list of strings")
	}
	out := make([]string, len(items))
	for i, x := range items {
		s, ok := x.(string)
		if !ok {
			return nil, pyval.ValueError(what + " must be a list of strings")
		}
		out[i] = s
	}
	return out, nil
}

// triggerOptions are the reflect options a refresh reads from its trigger.
type triggerOptions struct {
	factTypes                   []string
	excludeMentalModels         bool
	excludeIDs                  []string
	includeChunks               *bool
	recallMaxTokens             *int
	recallChunksMaxTokens       *int
	observationsMaxTokens       int
	observationsIncludeEntities bool
	budget                      string
	requestedMode               refreshtypes.RefreshMode
}

func parseTrigger(trig *pyjson.OrderedMap, forced refreshtypes.RefreshMode) (triggerOptions, error) {
	var o triggerOptions
	var err error
	if o.factTypes, err = stringList(get(trig, "fact_types"), "fact_types"); err != nil {
		return o, err
	}
	o.excludeMentalModels = pyval.Truthy(get(trig, "exclude_mental_models"))
	if o.excludeIDs, err = stringList(orEmptyList(get(trig, "exclude_mental_model_ids")), "exclude_mental_model_ids"); err != nil {
		return o, err
	}
	if b, ok := get(trig, "include_chunks").(bool); ok {
		o.includeChunks = &b
	}
	o.recallMaxTokens = intValue(get(trig, "recall_max_tokens"))
	o.recallChunksMaxTokens = intValue(get(trig, "recall_chunks_max_tokens"))
	o.observationsMaxTokens = reflect.DefaultObservationsToolMaxTokens
	if v := get(trig, "reflect_search_observations_max_tokens"); v != nil {
		if n := intValue(v); n != nil {
			o.observationsMaxTokens = *n
		}
	}
	o.observationsIncludeEntities = true
	if v := get(trig, "reflect_search_observations_include_entities"); v != nil {
		o.observationsIncludeEntities = pyval.Truthy(v)
	}
	o.budget = defaultBudget
	if raw := get(trig, "budget"); pyval.Truthy(raw) {
		s, _ := raw.(string)
		if s != "low" && s != "mid" && s != "high" {
			return o, pyval.ValueError(pyval.Repr(raw) + " is not a valid Budget")
		}
		o.budget = s
	}
	switch mode := get(trig, "mode"); {
	case forced != "":
		o.requestedMode = forced
	case pyval.Truthy(mode):
		o.requestedMode = refreshtypes.RefreshMode(pyStr(mode))
	default:
		o.requestedMode = refreshtypes.ModeFull
	}
	return o, nil
}

func factEntry(f reflect.Fact, factType string) *pyjson.OrderedMap {
	opt := func(s *string) any {
		if s == nil {
			return nil
		}
		return *s
	}
	m := pyjson.NewOrderedMap()
	m.Set("id", f.ID)
	m.Set("text", f.Text)
	m.Set("type", factType)
	m.Set("context", opt(f.Context))
	m.Set("occurred_start", opt(f.OccurredStart))
	m.Set("occurred_end", opt(f.OccurredEnd))
	m.Set("mentioned_at", opt(f.MentionedAt))
	return m
}

// serializeBasedOn is the reflect result's evidence as the stored based_on payload: per fact type,
// {id, text, type, context} entries, every type the result reports.
func serializeBasedOn(b reflect.BasedOn) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for _, kv := range []struct {
		key   string
		facts []reflect.Fact
	}{{"world", b.World}, {"experience", b.Experience}, {"opinion", b.Opinion}, {"observation", b.Observation},
		{"mental-models", b.MentalModels}} {
		list := make([]any, 0, len(kv.facts))
		for _, f := range kv.facts {
			list = append(list, factEntry(f, kv.key))
		}
		out.Set(kv.key, list)
	}
	dirs := make([]any, 0, len(b.Directives))
	for _, d := range b.Directives {
		m := pyjson.NewOrderedMap()
		m.Set("id", d.ID)
		m.Set("text", d.Content)
		m.Set("type", "directives")
		m.Set("context", nil)
		dirs = append(dirs, m)
	}
	out.Set("directives", dirs)
	return out
}

func listOf(m *pyjson.OrderedMap, k string) []any {
	l, _ := get(m, k).([]any)
	return l
}

// mergePreviousBasedOn appends to payload, per fact type, the previous entries whose id the new
// ones do not carry.
func mergePreviousBasedOn(payload, prev *pyjson.OrderedMap) {
	if prev == nil {
		return
	}
	for ftype, v := range prev.All() {
		prevFacts, ok := v.([]any)
		if !ok {
			continue
		}
		newIDs := map[string]bool{}
		for _, f := range listOf(payload, ftype) {
			if s, ok := get(f.(*pyjson.OrderedMap), "id").(string); ok {
				newIDs[s] = true
			}
		}
		var carried []any
		for _, f := range prevFacts {
			m, ok := f.(*pyjson.OrderedMap)
			if !ok {
				continue
			}
			if s, ok := get(m, "id").(string); ok && newIDs[s] {
				continue
			}
			carried = append(carried, m)
		}
		if len(carried) > 0 {
			payload.Set(ftype, append(listOf(payload, ftype), carried...))
		}
	}
}

func promptFact(f any) delta.Fact {
	m, _ := f.(*pyjson.OrderedMap)
	field := func(k string) string {
		if m == nil {
			return ""
		}
		v, ok := m.Get(k)
		if !ok {
			return ""
		}
		return pyStr(v)
	}
	text, _ := get(m, "text").(string)
	return delta.Fact{ID: field("id"), Type: field("type"), Text: text, OccurredStart: get(m, "occurred_start"),
		OccurredEnd: get(m, "occurred_end"), MentionedAt: get(m, "mentioned_at")}
}

func promptFacts(facts []any) []delta.Fact {
	out := make([]delta.Fact, len(facts))
	for i, f := range facts {
		out[i] = promptFact(f)
	}
	return out
}

func objects(l []*pyjson.OrderedMap) []any {
	out := make([]any, len(l))
	for i, x := range l {
		out[i] = x
	}
	return out
}

func sortedIDs(ids map[string]bool) []string {
	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func docBudget(maxTokens *int) int {
	if maxTokens != nil && *maxTokens != 0 {
		return *maxTokens
	}
	return defaultDocumentBudget
}

func opBudget(docMax int) int { return max(defaultDocumentBudget, int(float64(docMax)*1.5)) }

// ExecuteRefresh runs one refresh pass over mm and reports what it produced. It writes nothing.
// A nil run means the row disappeared mid-flight.
func ExecuteRefresh(ctx context.Context, deps Deps, mm Model, p Params) (*Run, error) {
	started := deps.Monotonic.Now()
	trig := mm.Trigger
	if trig == nil {
		trig = pyjson.NewOrderedMap()
	}
	opts, err := parseTrigger(trig, p.Mode)
	if err != nil {
		return nil, err
	}
	currentContent := ""
	if mm.Content != nil {
		currentContent = pyfmt.Strip(*mm.Content)
	}
	name := mm.Name
	if name == "" {
		name = mm.ID
	}

	useDelta := false
	var modeFallback *refreshtypes.ModeFallbackReason
	var storedStructured any
	hasDeltaBaseline := currentContent != "" && currentContent != LegacyPendingPlaceholder
	if opts.requestedMode == refreshtypes.ModeDelta && !hasDeltaBaseline {
		modeFallback = fallbackPtr(refreshtypes.FallbackNoBaselineContent)
	} else if opts.requestedMode == refreshtypes.ModeDelta {
		row, err := deps.Store.TrackingRow(ctx, p.BankID, mm.ID)
		if err != nil {
			return nil, err
		}
		var lastSQ *string
		if row != nil {
			lastSQ = row.LastRefreshedSourceQuery
		}
		useDelta = lastSQ == nil || *lastSQ == mm.SourceQuery
		if !useDelta {
			modeFallback = fallbackPtr(refreshtypes.FallbackSourceQueryChanged)
		}
		if row != nil {
			storedStructured = row.StructuredContent
			if s, ok := storedStructured.(string); ok {
				if storedStructured, err = pyjson.LoadsString(s); err != nil {
					storedStructured = nil
				}
			}
		}
	}

	var retracted doc.RetractedGrounding
	var deferredReason *string
	retractionHandled := false
	var retractionOps *refreshtypes.DeltaOperations
	var storedBasedOn *pyjson.OrderedMap
	if hasDeltaBaseline {
		storedBasedOn, _ = get(mm.ReflectResponse, "based_on").(*pyjson.OrderedMap)
		if cited := doc.BasedOnFactIDs(storedBasedOn); len(cited) > 0 {
			cfg, err := deps.BankConfig(ctx, p.BankID)
			if err != nil {
				return nil, err
			}
			live, err := deps.Store.LiveMemoryIDs(ctx, p.BankID, cited)
			if err != nil {
				return nil, err
			}
			retracted = doc.PartitionRetracted(storedBasedOn, live)
			if retracted.Any() && (useDelta || retracted.Unresolvable()) {
				pending, err := deps.Store.PendingConsolidation(ctx, p.BankID)
				if err != nil {
					return nil, err
				}
				if cfg.EnableObservations && pending != 0 {
					reason := strconv.FormatInt(pending, 10) + " fact(s) are still pending consolidation"
					deferredReason = &reason
				}
			}
		}
	}

	goneCitations := 0
	if retracted.Unresolvable() && deferredReason == nil {
		if useDelta {
			useDelta = false
			modeFallback = fallbackPtr(refreshtypes.FallbackGroundingGone)
		}
		goneCitations = retracted.CitedCount
		retracted = doc.RetractedGrounding{}
	} else if !useDelta {
		retracted = doc.RetractedGrounding{}
	}

	tf, err := mentalmodels.ResolveRefreshTagFiltering(mm.Tags, trig)
	if err != nil {
		return nil, err
	}
	excludeSet := map[string]bool{mm.ID: true}
	for _, id := range opts.excludeIDs {
		excludeSet[id] = true
	}
	scope := refreshtypes.Scope{Tags: tf.Tags, TagsMatch: tags.Match(tf.TagsMatch), TagGroups: tf.TagGroups,
		FactTypes: opts.factTypes, ExcludeMentalModels: opts.excludeMentalModels, ExcludeMentalModelIDs: sortedIDs(excludeSet)}

	cutoff, err := deps.Store.RefreshCutoff(ctx, p.BankID, mm.ID)
	if err != nil || cutoff == nil {
		return nil, err
	}

	maxTokens := defaultReflectTokens
	if mm.MaxTokens != nil {
		maxTokens = *mm.MaxTokens
	}
	label := p.OperationLabel
	if label == "" {
		label = defaultOperationLabel
	}
	mmSearch := tools.RefreshMentalModelsSearchMaxTokens
	obsMax, obsEntities := opts.observationsMaxTokens, opts.observationsIncludeEntities
	req := reflect.Request{RC: p.RC, BankID: p.BankID, Query: mm.SourceQuery, Budget: opts.budget, MaxTokens: maxTokens,
		Tags: tf.Tags, TagsMatch: tags.Match(tf.TagsMatch), TagGroups: tf.TagGroups, ExcludeMentalModelIDs: scope.ExcludeMentalModelIDs,
		FactTypes: opts.factTypes, ExcludeMentalModels: opts.excludeMentalModels, RecallIncludeChunks: opts.includeChunks,
		RecallMaxTokens: opts.recallMaxTokens, RecallChunksMaxTokens: opts.recallChunksMaxTokens,
		ObservationsMaxTokens: &obsMax, ObservationsIncludeEntities: &obsEntities, MentalModelsSearchMaxTokens: &mmSearch,
		CreatedBefore: cutoff, AnswerAsDocument: true, OperationLabel: label}

	var createdAfter *time.Time
	if useDelta {
		if seen := mm.LastMemorySeenAt; seen != nil {
			createdAfter = seen
		} else if mm.LastRefreshedAt != nil {
			createdAfter = mm.LastRefreshedAt
		}
		req.CreatedAfter = createdAfter
	}
	current, err := deps.Store.CurrentMemorySeenAt(ctx, p.BankID, mm.ID)
	if err != nil {
		return nil, err
	}
	floor := deps.Store.OpenWritesFloor(ctx)
	inScope := NewestQuery{Until: *cutoff, Since: createdAfter,
		FactTypes: opts.factTypes, Tags: tf.Tags, TagsMatch: tags.Match(tf.TagsMatch), TagGroups: tf.TagGroups}
	newest, err := deps.Store.NewestMemoryUpdatedAt(ctx, p.BankID, inScope)
	if err != nil {
		return nil, err
	}
	newestInScope, watermark := Watermark(newest, current, floor)

	contextText := reflectp.MentalModelRefreshContext(name, createdAfter != nil)
	if p.RejectionFeedback != "" {
		contextText += "\n\nEarlier drafts of this page were rejected by the page's publication rules:\n" +
			p.RejectionFeedback + "\nWrite a new version that fixes all of this."
	}
	req.Context = &contextText

	window := refreshtypes.Window{CreatedAfter: createdAfter, CreatedBefore: *cutoff, Watermark: watermark}

	hasSources := newestInScope != nil
	if !hasSources && !opts.excludeMentalModels {
		if !hasDeltaBaseline || mm.LastMemorySeenAt == nil {
			n, err := deps.Store.CountSiblingDocuments(ctx, p.BankID, scope)
			if err != nil {
				return nil, err
			}
			hasSources = n != 0
		}
	}

	result := &reflect.ReflectResult{}
	basedOn := pyjson.NewOrderedMap()
	var gate *gated
	if createdAfter != nil && newestInScope != nil {
		if gate, err = gateDelta(ctx, deps, p, mm.SourceQuery, currentContent, inScope); err != nil {
			return nil, err
		}
	}
	if gate != nil {
		slog.InfoContext(ctx, fmt.Sprintf("[MENTAL_MODELS] Refresh for %s: delta gate kept %d of %d new memories; skipping the reflect loop",
			mm.ID, gate.kept, sumCounts(gate.listed)))
		basedOn = gate.basedOn
	} else if hasSources {
		if result, err = deps.Reflect.Reflect(ctx, req); err != nil {
			return nil, err
		}
		basedOn = serializeBasedOn(result.BasedOn)
	}

	retrieved, err := CountRetrievedFacts(result.ToolTrace)
	if err != nil {
		return nil, err
	}
	if gate != nil {
		retrieved = gate.listed
	}
	used := pyjson.NewOrderedMap()
	var supporting []any
	for ft, v := range basedOn.All() {
		l := v.([]any)
		if len(l) > 0 {
			used.Set(ft, int64(len(l)))
		}
		supporting = append(supporting, l...)
	}
	facts := refreshtypes.FactCounts{Retrieved: retrieved, Used: used}

	if useDelta {
		mergePreviousBasedOn(basedOn, storedBasedOn)
	}

	payload := pyjson.NewOrderedMap()
	payload.Set("text", result.Text)
	payload.Set("based_on", basedOn)
	payload.Set("mental_models", []any{})
	if !hasSources {
		payload.Set("reflect_skipped", "no_sources_in_scope")
	}
	if gate != nil {
		counts := pyjson.NewOrderedMap()
		counts.Set("memories", sumCounts(gate.listed))
		counts.Set("kept", gate.kept)
		payload.Set("delta_gate", counts)
	}

	var warnings []string
	retrievedTotal, usedTotal := sumCounts(retrieved), sumCounts(used)
	if goneCitations > 0 {
		tail := "."
		if !hasSources {
			tail = ", which is nothing in its scope: the document is emptied."
		}
		warnings = append(warnings, fmt.Sprintf("None of the %d fact(s) this document cited exist any more, so it is rebuilt "+
			"from what the bank holds now", goneCitations)+tail)
	}
	switch {
	case !hasSources:
		if goneCitations == 0 {
			warnings = append(warnings, "Nothing in this document's scope was readable, so the reflect loop was skipped and the "+
				"document left as it is. Check the resolved scope — tags, tag_groups and fact_types all "+
				"narrow it — and, in delta mode, the time window: only memories changed after the last "+
				"refresh are in range.")
		}
	case retrievedTotal == 0:
		warnings = append(warnings, "Retrieval returned no facts at all. Check the resolved scope and the time window — "+
			"in delta mode nothing created after the last refresh is in range.")
	case usedTotal == 0 && gate == nil:
		warnings = append(warnings, fmt.Sprintf("Retrieval returned %d fact(s) but the reflect agent used none of them, ", retrievedTotal)+
			"so the document was written from an empty evidence set. The source query may not match "+
			"what the retrieved memories are about.")
	}

	finish := func(effective refreshtypes.RefreshMode, fallback *refreshtypes.ModeFallbackReason, finalContent string,
		finalStructured *doc.Document, ops *refreshtypes.DeltaOperations, outcome refreshtypes.RefreshOutcome) *Run {
		var retraction *refreshtypes.Retraction
		if retracted.Any() {
			texts := make([]string, len(retracted.Facts))
			for i, f := range retracted.Facts {
				texts[i], _ = get(asMap(f), "text").(string)
			}
			retraction = &refreshtypes.Retraction{FactIDs: sortedIDs(retracted.IDs()), FactTexts: texts,
				Applied: retractionHandled, DeferredReason: deferredReason}
		}
		llmCalls := make([]refreshtypes.LLMCallTrace, len(result.LLMTrace))
		for i, c := range result.LLMTrace {
			llmCalls[i] = refreshtypes.LLMCallTrace{Scope: c.Scope, DurationMs: c.DurationMS, StartedAtMs: c.StartedAtMS,
				InputTokens: c.InputTokens, OutputTokens: c.OutputTokens}
		}
		return &Run{MentalModelID: mm.ID, Name: name, RequestedMode: opts.requestedMode, EffectiveMode: effective,
			ModeFallbackReason: fallback, Scope: scope, Window: window, Facts: facts, CurrentContent: currentContent,
			CandidateContent: result.Text, FinalContent: finalContent, FinalStructured: finalStructured,
			DeltaOperations: ops, ReflectResponse: payload, SourceQuery: mm.SourceQuery, ProcessedWatermark: watermark,
			Outcome: outcome, Retraction: retraction, ToolCalls: SummarizeToolCalls(result.ToolTrace, createdAfter),
			LLMCalls: llmCalls, Usage: result.Usage, DurationMs: deps.Monotonic.Now().Sub(started).Milliseconds(),
			Warnings: warnings}
	}

	finalContent := result.Text
	var finalStructured *doc.Document
	deltaApplied, unsayApplied := false, false
	var deltaOps *refreshtypes.DeltaOperations
	var opLLM doc.Caller
	getOpLLM := func() (doc.Caller, error) {
		if opLLM == nil {
			c, err := deps.OpLLM(ctx)
			if err != nil {
				return nil, err
			}
			opLLM = c
		}
		return opLLM, nil
	}

	if useDelta {
		currentDoc := doc.FromStored(storedStructured, currentContent)
		supportingFacts := promptFacts(supporting)
		docMax := docBudget(mm.MaxTokens)

		if retracted.Any() && deferredReason == nil {
			err := func() error {
				outBudget := opBudget(docMax)
				prompt := delta.StructuredRetractionPrompt(deps.Encoding, delta.RetractionPrompt{
					CurrentDocumentJSON: currentDoc.ModelDumpJSON(), RetractedFacts: promptFacts(retracted.Facts),
					SurvivingFacts: supportingFacts, SourceQuery: mm.SourceQuery, MaxOutputTokens: &outBudget})
				c, err := getOpLLM()
				if err != nil {
					return err
				}
				list, err := doc.RequestDeltaOperations(ctx, c, doc.DeltaRequest{
					SystemPrompt: delta.StructuredRetractionSystemPrompt, UserPrompt: prompt,
					Scope: "mental_model_retraction_ops", StrictSchema: deps.StrictSchema,
					MaxCompletionTokens: deps.ReflectMaxCompletionTokens, Temperature: deps.Temperature})
				if err != nil {
					return err
				}
				outcome := doc.ApplyOperations(currentDoc, list.Operations)
				retractionOps = &refreshtypes.DeltaOperations{Applied: outcome.Applied, Skipped: outcome.Skipped}
				retractionHandled = true
				cleaned := doc.DropInlineCitations(outcome.Document, retracted.IDs())
				if len(outcome.Applied) > 0 || cleaned.ModelDumpJSON() != outcome.Document.ModelDumpJSON() {
					currentDoc = cleaned
					unsayApplied = true
				}
				return nil
			}()
			if err != nil {
				if isCancel(ctx, err) {
					return nil, err
				}
				warnings = append(warnings, fmt.Sprintf("%d fact(s) this document cites no longer exist, but the ", len(retracted.Facts))+
					"pass that removes them failed. The document still states them; the next "+
					"refresh will retry.")
			}
		} else if retracted.Any() {
			warnings = append(warnings, fmt.Sprintf("%d fact(s) this document cites no longer exist, but removing "+
				"them was deferred: %s. Facts deleted by a re-ingest come "+
				"back under new ids once consolidation catches up, and removing content before that "+
				"would delete claims that are still true. The next refresh will retry.", len(retracted.Facts), *deferredReason))
		}

		if len(supporting) == 0 {
			payload.Set("delta_applied", unsayApplied)
			if retractionOps != nil {
				payload.Set("delta_operations_applied", objects(retractionOps.Applied))
				payload.Set("delta_operations_skipped", objects(retractionOps.Skipped))
			}
			if !unsayApplied {
				payload.Set("delta_skipped_reason", "no_new_facts")
			}
			if retractionHandled {
				payload.Set("based_on", doc.PruneBasedOn(basedOnOf(payload), retracted.IDs()))
			}
			if unsayApplied {
				return finish(refreshtypes.ModeDelta, nil, doc.RenderDocument(currentDoc), &currentDoc, retractionOps,
					refreshtypes.OutcomeContentWritten), nil
			}
			return finish(refreshtypes.ModeDelta, nil, currentContent, nil, retractionOps,
				refreshtypes.OutcomeContentPreservedNoNewFacts), nil
		}

		deltaMax := opBudget(docMax)
		documentTokens := deps.Encoding.Count(currentContent)
		cfg, err := deps.BankConfig(ctx, p.BankID)
		if err != nil {
			return nil, err
		}
		tz := time.UTC
		if cfg.Timezone != "" {
			if tz, err = time.LoadLocation(cfg.Timezone); err != nil {
				return nil, err
			}
		}
		prompt := delta.StructuredDeltaPrompt(deps.Encoding, delta.DeltaPrompt{
			CurrentDocumentJSON: currentDoc.ModelDumpJSON(), SupportingFacts: supportingFacts, SourceQuery: mm.SourceQuery,
			MaxOutputTokens: &deltaMax, DocumentTokens: &documentTokens, DocumentBudget: &docMax, TZ: tz})
		c, err := getOpLLM()
		if err != nil {
			return nil, err
		}
		list, err := doc.RequestDeltaOperations(ctx, c, doc.DeltaRequest{
			SystemPrompt: delta.StructuredDeltaSystemPrompt, UserPrompt: prompt, Scope: "mental_model_delta_ops",
			Document: &currentDoc, StrictSchema: deps.StrictSchema, MaxCompletionTokens: deps.ReflectMaxCompletionTokens,
			Temperature: deps.Temperature})
		var rateLimited *llm.RateLimitResetError
		switch {
		case err != nil && (isCancel(ctx, err) || llm.IsTransientRemoteError(err) || errors.As(err, &rateLimited)):
			return nil, err
		case err != nil:
			modeFallback = fallbackPtr(refreshtypes.FallbackDeltaOpsFailed)
		default:
			outcome := doc.ApplyOperations(currentDoc, list.Operations)
			deltaOps = &refreshtypes.DeltaOperations{Applied: outcome.Applied, Skipped: outcome.Skipped}
			if len(list.Operations) > 0 && len(outcome.Applied) == 0 {
				modeFallback = fallbackPtr(refreshtypes.FallbackDeltaOpsAllSkipped)
			} else {
				applied := outcome.Document
				finalStructured = &applied
				finalContent = doc.RenderDocument(applied)
				deltaApplied = true
				finalTokens := deps.Encoding.Count(finalContent)
				payload.Set("document_tokens", int64(finalTokens))
				payload.Set("document_budget", int64(docMax))
				if finalTokens > docMax {
					warnings = append(warnings, fmt.Sprintf("The document is ~%d tokens, over its %d-token ", finalTokens, docMax)+
						"budget. Delta refreshes were asked to reclaim space from superseded "+
						"content; if it keeps growing, raise max_tokens or narrow the source query.")
				}
				if len(outcome.Skipped) > 0 {
					warnings = append(warnings, fmt.Sprintf("%d of %d delta operation(s) ", len(outcome.Skipped), len(list.Operations))+
						"were rejected and their content did not reach the document. See the skipped "+
						"operations for the reason each was dropped.")
				}
			}
		}

		if retractionOps != nil {
			merged := &refreshtypes.DeltaOperations{Applied: slices.Clone(retractionOps.Applied), Skipped: slices.Clone(retractionOps.Skipped)}
			if deltaOps != nil {
				merged.Applied = append(merged.Applied, deltaOps.Applied...)
				merged.Skipped = append(merged.Skipped, deltaOps.Skipped...)
			}
			deltaOps = merged
		}
		if retractionHandled && deltaApplied {
			payload.Set("based_on", doc.PruneBasedOn(basedOnOf(payload), retracted.IDs()))
		}
		payload.Set("delta_applied", deltaApplied)
		if deltaOps != nil {
			payload.Set("delta_operations_applied", objects(deltaOps.Applied))
			payload.Set("delta_operations_skipped", objects(deltaOps.Skipped))
		}
		if !deltaApplied && createdAfter != nil {
			reason := "unknown reason"
			if modeFallback != nil {
				reason = string(*modeFallback)
			}
			warnings = append(warnings, "Delta operations were not applied "+
				"("+reason+"), and the reflect candidate was "+
				"synthesised only from memories created after "+
				pyfmt.Isoformat(*createdAfter)+" — writing it would drop everything the document "+
				"knew from older memories. The existing content is preserved and the refresh fails.")
		}
	}

	effective := refreshtypes.ModeFull
	if deltaApplied {
		effective = refreshtypes.ModeDelta
	}
	writeEmpty := goneCitations > 0 && !hasSources
	if !hasSources && !deltaApplied && !writeEmpty {
		if prev := get(mm.ReflectResponse, "based_on"); pyval.Truthy(prev) {
			payload.Set("based_on", prev)
		} else {
			payload.Set("based_on", pyjson.NewOrderedMap())
		}
		return finish(effective, modeFallback, currentContent, nil, deltaOps, refreshtypes.OutcomeContentPreservedNoNewFacts), nil
	}
	if pyfmt.Strip(finalContent) == "" && gate == nil && !writeEmpty {
		warnings = append(warnings, "The refresh produced empty content, which usually means an upstream LLM failure. "+
			"A real refresh would preserve the existing content and fail.")
		return finish(effective, modeFallback, finalContent, nil, deltaOps, refreshtypes.OutcomeRefreshFailedEmptyCandidate), nil
	}
	if useDelta && !deltaApplied && createdAfter != nil {
		return finish(effective, modeFallback, finalContent, nil, deltaOps, refreshtypes.OutcomeRefreshFailedDeltaNotApplied), nil
	}
	if finalStructured == nil {
		var structured doc.Document
		if result.Document != nil {
			structured = *result.Document
		} else {
			structured = doc.SplitMarkdown(finalContent)
		}
		finalStructured = &structured
		finalContent = doc.RenderDocument(structured)
	}
	outcome := refreshtypes.OutcomeContentUnchanged
	if pyfmt.Strip(finalContent) != currentContent {
		outcome = refreshtypes.OutcomeContentWritten
	}
	return finish(effective, modeFallback, finalContent, finalStructured, deltaOps, outcome), nil
}

func asMap(v any) *pyjson.OrderedMap {
	m, _ := v.(*pyjson.OrderedMap)
	return m
}

func basedOnOf(payload *pyjson.OrderedMap) *pyjson.OrderedMap { return asMap(get(payload, "based_on")) }

func sumCounts(m *pyjson.OrderedMap) int64 {
	var n int64
	for _, v := range m.All() {
		c, _ := v.(int64)
		n += c
	}
	return n
}
