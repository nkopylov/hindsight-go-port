// Package refreshtypes holds the vocabulary and report models of a mental model refresh: what a
// refresh did, the scope and window it read, and its trace. ModelDump gives each model's JSON-mode
// dump in field order.
package refreshtypes

import (
	"fmt"
	"slices"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// RefreshMode is full or delta.
type RefreshMode string

const (
	ModeFull  RefreshMode = "full"
	ModeDelta RefreshMode = "delta"
)

// ModeFallbackReason says why a requested delta refresh ran in full or was not applied.
type ModeFallbackReason string

const (
	FallbackNoBaselineContent       ModeFallbackReason = "no_baseline_content"
	FallbackSourceQueryChanged      ModeFallbackReason = "source_query_changed"
	FallbackStructuredDocUnreadable ModeFallbackReason = "structured_doc_unreadable"
	FallbackDeltaOpsFailed          ModeFallbackReason = "delta_ops_failed"
	FallbackDeltaOpsAllSkipped      ModeFallbackReason = "delta_ops_all_skipped"
	FallbackGroundingGone           ModeFallbackReason = "grounding_gone"
)

// RefreshOutcome is what the shared refresh executor (and so a dry run) did with the document.
type RefreshOutcome string

const (
	OutcomeContentWritten                RefreshOutcome = "content_written"
	OutcomeContentUnchanged              RefreshOutcome = "content_unchanged"
	OutcomeContentPreservedNoNewFacts    RefreshOutcome = "content_preserved_no_new_facts"
	OutcomeRefreshFailedEmptyCandidate   RefreshOutcome = "refresh_failed_empty_candidate"
	OutcomeRefreshFailedDeltaNotApplied  RefreshOutcome = "refresh_failed_delta_not_applied"
	OutcomeRefreshFailedStructuredOutput RefreshOutcome = "refresh_failed_structured_output"
	OutcomeRefreshFailedCandidateReject  RefreshOutcome = "refresh_failed_candidate_rejected"
	OutcomeRefreshFailedError            RefreshOutcome = "refresh_failed_error"
)

// RefreshFailureReason says why a refresh refused to write, or the error it died on.
type RefreshFailureReason string

const (
	FailureEmptyCandidate          RefreshFailureReason = "empty_candidate"
	FailureStructuredDocUnreadable RefreshFailureReason = "structured_doc_unreadable"
	FailureDeltaOpsFailed          RefreshFailureReason = "delta_ops_failed"
	FailureDeltaOpsAllSkipped      RefreshFailureReason = "delta_ops_all_skipped"
	FailureDeltaNotApplied         RefreshFailureReason = "delta_not_applied"
	FailureStructuredOutputFailed  RefreshFailureReason = "structured_output_failed"
	FailureCandidateRejected       RefreshFailureReason = "candidate_rejected"
	FailureRetrievalFailed         RefreshFailureReason = "retrieval_failed"
	FailureNoAnswer                RefreshFailureReason = "no_answer"
	FailureUnexpectedError         RefreshFailureReason = "unexpected_error"
)

var (
	RefreshModes        = []RefreshMode{ModeFull, ModeDelta}
	ModeFallbackReasons = []ModeFallbackReason{FallbackNoBaselineContent, FallbackSourceQueryChanged,
		FallbackStructuredDocUnreadable, FallbackDeltaOpsFailed, FallbackDeltaOpsAllSkipped, FallbackGroundingGone}
	// RefreshOutcomes are the outcomes the executor can return; a dry run never reports more.
	RefreshOutcomes = []RefreshOutcome{OutcomeContentWritten, OutcomeContentUnchanged, OutcomeContentPreservedNoNewFacts,
		OutcomeRefreshFailedEmptyCandidate, OutcomeRefreshFailedDeltaNotApplied}
	// RefreshOperationOutcomes are the outcomes recorded on an operation: RefreshOutcomes and the
	// persist-path failures.
	RefreshOperationOutcomes = append(slices.Clone(RefreshOutcomes), OutcomeRefreshFailedStructuredOutput,
		OutcomeRefreshFailedCandidateReject, OutcomeRefreshFailedError)
	RefreshFailureReasons = []RefreshFailureReason{FailureEmptyCandidate, FailureStructuredDocUnreadable,
		FailureDeltaOpsFailed, FailureDeltaOpsAllSkipped, FailureDeltaNotApplied, FailureStructuredOutputFailed,
		FailureCandidateRejected, FailureRetrievalFailed, FailureNoAnswer, FailureUnexpectedError}
)

func (m RefreshMode) Valid() bool          { return slices.Contains(RefreshModes, m) }
func (r ModeFallbackReason) Valid() bool   { return slices.Contains(ModeFallbackReasons, r) }
func (o RefreshOutcome) Valid() bool       { return slices.Contains(RefreshOutcomes, o) }
func (r RefreshFailureReason) Valid() bool { return slices.Contains(RefreshFailureReasons, r) }

// ValidOperationOutcome reports whether o may be recorded on a refresh operation.
func (o RefreshOutcome) ValidOperationOutcome() bool {
	return slices.Contains(RefreshOperationOutcomes, o)
}

// OperationDetails is what a refresh_mental_model operation did, under the operation's details.
type OperationDetails struct {
	Outcome       RefreshOutcome
	FailureReason *RefreshFailureReason
}

func (d OperationDetails) ModelDump() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("operation_type", "refresh_mental_model")
	o.Set("outcome", string(d.Outcome))
	o.Set("failure_reason", optStr(d.FailureReason))
	return o
}

// Scope is the memory scope a refresh resolved to. Nil Tags, TagGroups and FactTypes are null;
// a non-nil empty slice is [].
type Scope struct {
	Tags                  []string
	TagsMatch             tags.Match
	TagGroups             []tags.Group
	FactTypes             []string
	ExcludeMentalModels   bool
	ExcludeMentalModelIDs []string
}

func (s Scope) ModelDump() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("tags", nullableStrings(s.Tags))
	o.Set("tags_match", string(s.TagsMatch))
	if s.TagGroups == nil {
		o.Set("tag_groups", nil)
	} else {
		groups := make([]any, len(s.TagGroups))
		for i, g := range s.TagGroups {
			groups[i] = dumpGroup(g)
		}
		o.Set("tag_groups", groups)
	}
	o.Set("fact_types", nullableStrings(s.FactTypes))
	o.Set("exclude_mental_models", s.ExcludeMentalModels)
	o.Set("exclude_mental_model_ids", strList(s.ExcludeMentalModelIDs))
	return o
}

func dumpGroup(g tags.Group) *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	switch g.Kind {
	case tags.Leaf:
		o.Set("tags", strList(g.Tags))
		o.Set("match", string(g.Match))
		o.Set("resolve", string(g.Resolve))
	case tags.And, tags.Or:
		kids := make([]any, len(g.Filters))
		for i, f := range g.Filters {
			kids[i] = dumpGroup(f)
		}
		o.Set(map[tags.GroupKind]string{tags.And: "and", tags.Or: "or"}[g.Kind], kids)
	case tags.Not:
		o.Set("not", dumpGroup(*g.Filter))
	default:
		panic(fmt.Sprintf("refreshtypes: tag group kind %d", g.Kind))
	}
	return o
}

// Window is the time window a refresh read memories from.
type Window struct {
	CreatedAfter  *time.Time
	CreatedBefore time.Time
	Watermark     *time.Time
}

func (w Window) ModelDump() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("created_after", optTime(w.CreatedAfter))
	o.Set("created_before", JSONTime(w.CreatedBefore))
	o.Set("watermark", optTime(w.Watermark))
	return o
}

// FactCounts are the facts a refresh retrieved and used, by fact type, as int64 values in
// insertion order. Nil is {}.
type FactCounts struct {
	Retrieved *pyjson.OrderedMap
	Used      *pyjson.OrderedMap
}

func (c FactCounts) ModelDump() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("retrieved", orEmpty(c.Retrieved))
	o.Set("used", orEmpty(c.Used))
	return o
}

// DeltaOperations are the operations a delta refresh applied and skipped, as JSON objects.
type DeltaOperations struct {
	Applied []*pyjson.OrderedMap
	Skipped []*pyjson.OrderedMap
}

func (d DeltaOperations) ModelDump() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("applied", objects(d.Applied))
	o.Set("skipped", objects(d.Skipped))
	return o
}

// Retraction is the cited facts that no longer exist and what was done about them.
type Retraction struct {
	FactIDs        []string
	FactTexts      []string
	Applied        bool
	DeferredReason *string
}

func (r Retraction) ModelDump() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("fact_ids", strList(r.FactIDs))
	o.Set("fact_texts", strList(r.FactTexts))
	o.Set("applied", r.Applied)
	o.Set("deferred_reason", optStr(r.DeferredReason))
	return o
}

// TraceToolCall is one reflect tool call of a refresh. Output is kept only by a dry run.
type TraceToolCall struct {
	Tool        string
	Reason      *string
	Input       *pyjson.OrderedMap
	Output      *pyjson.OrderedMap
	UpdatedAt   *time.Time
	ResultCount *int64
	DurationMs  int64
	Iteration   int64
	StartedAtMs int64
}

func (c TraceToolCall) ModelDump() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("tool", c.Tool)
	o.Set("reason", optStr(c.Reason))
	o.Set("input", orEmpty(c.Input))
	if c.Output == nil {
		o.Set("output", nil)
	} else {
		o.Set("output", c.Output)
	}
	o.Set("updated_at", optTime(c.UpdatedAt))
	if c.ResultCount == nil {
		o.Set("result_count", nil)
	} else {
		o.Set("result_count", *c.ResultCount)
	}
	o.Set("duration_ms", c.DurationMs)
	o.Set("iteration", c.Iteration)
	o.Set("started_at_ms", c.StartedAtMs)
	return o
}

// LLMCallTrace is one LLM call of a reflect run.
type LLMCallTrace struct {
	Scope                     string
	DurationMs, StartedAtMs   int64
	InputTokens, OutputTokens int64
}

func (c LLMCallTrace) ModelDump() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("scope", c.Scope)
	o.Set("duration_ms", c.DurationMs)
	o.Set("started_at_ms", c.StartedAtMs)
	o.Set("input_tokens", c.InputTokens)
	o.Set("output_tokens", c.OutputTokens)
	return o
}

// Trace is a refresh's execution trace, persisted under reflect_response.trace when the trigger
// keeps traces.
type Trace struct {
	RecordedAt         *time.Time
	EffectiveMode      RefreshMode
	ModeFallbackReason *ModeFallbackReason
	Outcome            RefreshOutcome
	ToolCalls          []TraceToolCall
	LLMCalls           []LLMCallTrace
	DeltaOperations    *DeltaOperations
	Retraction         *Retraction
	Usage              *llm.TokenUsage
	DurationMs         int64
	Warnings           []string
}

func (t Trace) ModelDump() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("recorded_at", optTime(t.RecordedAt))
	o.Set("effective_mode", string(t.EffectiveMode))
	o.Set("mode_fallback_reason", optStr(t.ModeFallbackReason))
	o.Set("outcome", string(t.Outcome))
	o.Set("tool_calls", dumpAll(t.ToolCalls))
	o.Set("llm_calls", dumpAll(t.LLMCalls))
	o.Set("delta_operations", optDump(t.DeltaOperations))
	o.Set("retraction", optDump(t.Retraction))
	if t.Usage == nil {
		o.Set("usage", nil)
	} else {
		o.Set("usage", DumpUsage(*t.Usage))
	}
	o.Set("duration_ms", t.DurationMs)
	o.Set("warnings", strList(t.Warnings))
	return o
}

// DryRunResult is the preview of a refresh that changed nothing.
type DryRunResult struct {
	MentalModelID      string
	Name               string
	RequestedMode      RefreshMode
	EffectiveMode      RefreshMode
	ModeFallbackReason *ModeFallbackReason
	Outcome            RefreshOutcome
	WouldPersist       bool
	Scope              Scope
	Window             Window
	Facts              FactCounts
	// BasedOn maps a fact type to its evidence objects ([]any of *pyjson.OrderedMap). Nil is {}.
	BasedOn          *pyjson.OrderedMap
	CurrentContent   string
	CandidateContent string
	PreviewContent   string
	Diff             string
	DeltaOperations  *DeltaOperations
	Retraction       *Retraction
	Trace            Trace
	Usage            llm.TokenUsage
	DurationMs       int64
	Warnings         []string
}

func (r DryRunResult) ModelDump() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("mental_model_id", r.MentalModelID)
	o.Set("name", r.Name)
	o.Set("requested_mode", string(r.RequestedMode))
	o.Set("effective_mode", string(r.EffectiveMode))
	o.Set("mode_fallback_reason", optStr(r.ModeFallbackReason))
	o.Set("outcome", string(r.Outcome))
	o.Set("would_persist", r.WouldPersist)
	o.Set("scope", r.Scope.ModelDump())
	o.Set("window", r.Window.ModelDump())
	o.Set("facts", r.Facts.ModelDump())
	o.Set("based_on", orEmpty(r.BasedOn))
	o.Set("current_content", r.CurrentContent)
	o.Set("candidate_content", r.CandidateContent)
	o.Set("preview_content", r.PreviewContent)
	o.Set("diff", r.Diff)
	o.Set("delta_operations", optDump(r.DeltaOperations))
	o.Set("retraction", optDump(r.Retraction))
	o.Set("trace", r.Trace.ModelDump())
	o.Set("usage", DumpUsage(r.Usage))
	o.Set("duration_ms", r.DurationMs)
	o.Set("warnings", strList(r.Warnings))
	return o
}

// DumpUsage is TokenUsage's model dump.
func DumpUsage(u llm.TokenUsage) *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("input_tokens", u.InputTokens)
	o.Set("output_tokens", u.OutputTokens)
	o.Set("total_tokens", u.TotalTokens)
	o.Set("cached_tokens", u.CachedTokens)
	o.Set("thoughts_tokens", u.ThoughtsTokens)
	return o
}

// JSONTime is a datetime in JSON mode: offset zero as Z, any other offset as ±HH:MM, six
// fraction digits when microseconds are non-zero, no offset for a naive (pyfmt.Naive) value.
func JSONTime(t time.Time) string {
	b := t.AppendFormat(nil, "2006-01-02T15:04:05")
	if us := t.Nanosecond() / 1000; us != 0 {
		b = fmt.Appendf(b, ".%06d", us)
	}
	if t.Location() == pyfmt.Naive {
		return string(b)
	}
	switch _, off := t.Zone(); {
	case off == 0:
		b = append(b, 'Z')
	case off < 0:
		b = fmt.Appendf(b, "-%02d:%02d", -off/3600, -off%3600/60)
	default:
		b = fmt.Appendf(b, "+%02d:%02d", off/3600, off%3600/60)
	}
	return string(b)
}

type dumper interface{ ModelDump() *pyjson.OrderedMap }

func dumpAll[T dumper](l []T) []any {
	out := make([]any, len(l))
	for i, x := range l {
		out[i] = x.ModelDump()
	}
	return out
}

func optDump[T any, P interface {
	*T
	dumper
}](p P) any {
	if p == nil {
		return nil
	}
	return p.ModelDump()
}

func optStr[S ~string](s *S) any {
	if s == nil {
		return nil
	}
	return string(*s)
}

func optTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return JSONTime(*t)
}

func orEmpty(m *pyjson.OrderedMap) *pyjson.OrderedMap {
	if m == nil {
		return pyjson.NewOrderedMap()
	}
	return m
}

func strList(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}

func nullableStrings(l []string) any {
	if l == nil {
		return nil
	}
	return strList(l)
}

func objects(l []*pyjson.OrderedMap) []any {
	out := make([]any, len(l))
	for i, m := range l {
		out[i] = m
	}
	return out
}
