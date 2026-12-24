package refresh

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/difflib"
	"github.com/nkopylov/hindsight-go-port/internal/doc"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels/refreshtypes"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// StructuredOutputFunc extracts schema from a refreshed document's content; only a cancelled
// context is an error.
type StructuredOutputFunc func(ctx context.Context, content string, schema *pyjson.OrderedMap, id string, maxTokens *int) (reflect.StructuredOutput, error)

// Service runs refreshes end to end: the pass, its outcome written to the model, failures
// recorded in the model's history.
type Service struct {
	Engine *engine.Engine
	Models *mentalmodels.Service
	// Deps are the pass's ports; a nil OpLLM is built per run on RefreshLLM.
	Deps       Deps
	RefreshLLM *llm.Provider
	// StructuredOutput is called only for a model whose trigger carries a response_schema.
	StructuredOutput StructuredOutputFunc
}

func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	e := s.Engine
	return e.Pool.AcquireWithRetry(ctx, time.Duration(e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

type tracedCaller struct {
	p      *llm.Provider
	tc     *llm.TraceContext
	safety any
}

func (c tracedCaller) Call(ctx context.Context, r llm.Request) (llm.Result, error) {
	return c.p.Call(llm.WithSafetySettings(llm.WithTraceContext(ctx, c.tc), c.safety), r)
}

func (s *Service) runDeps(bankID, id string) Deps {
	d := s.Deps
	if d.OpLLM != nil {
		return d
	}
	p := s.RefreshLLM
	d.OpLLM = func(ctx context.Context) (doc.Caller, error) {
		if p == nil {
			return nil, &reflect.LLMNotAvailableError{Msg: "Mental model refresh requires an LLM provider."}
		}
		resolved, err := s.Engine.Resolver.Resolve(ctx, bankID, true)
		if err != nil {
			return nil, err
		}
		md := pyjson.NewOrderedMap()
		md.Set("mental_model_id", id)
		op := "mental_model_delta_ops"
		return tracedCaller{p: p, tc: llm.NewTraceContext(&bankID, &op, md), safety: resolved.Get(llm.SafetySettingsField)}, nil
	}
	return d
}

func decodeObject(raw *string) *pyjson.OrderedMap {
	if raw == nil {
		return nil
	}
	v, err := pyjson.LoadsString(*raw)
	if err != nil {
		return nil
	}
	m, _ := v.(*pyjson.OrderedMap)
	return m
}

// ModelFromRow is the refresh's view of a model row.
func ModelFromRow(r *mentalmodels.Row) Model {
	m := Model{ID: r.ID, Name: r.Name, Tags: r.Tags, Trigger: decodeObject(r.Trigger), Content: r.Content,
		ReflectResponse: decodeObject(r.ReflectResponse), LastMemorySeenAt: r.LastMemorySeenAt, LastRefreshedAt: r.LastRefreshedAt}
	if m.Tags == nil {
		m.Tags = []string{}
	}
	if r.SourceQuery != nil {
		m.SourceQuery = *r.SourceQuery
	}
	if r.MaxTokens != nil {
		n := int(*r.MaxTokens)
		m.MaxTokens = &n
	}
	return m
}

func typeAndMessage(err error) string { return pyerrors.Class(err) + ": " + pyerrors.Str(err) }

func (s *Service) model(ctx context.Context, rc *engine.RequestContext, bankID, id string) (*Model, error) {
	got, err := s.Models.Get(ctx, rc, bankID, id, mentalmodels.DetailFull)
	if err != nil || got == nil {
		return nil, err
	}
	m := ModelFromRow(got.Row)
	return &m, nil
}

// Refresh re-runs a model's source query and writes the outcome: the new document, or for a
// pass that found nothing new only the watermark. A pass that cannot produce a document leaves
// the content and watermark alone, records the failure and returns a MentalModelRefreshError.
// Nil without error when the bank has no such model.
func (s *Service) Refresh(ctx context.Context, rc *engine.RequestContext, bankID, id string, mode refreshtypes.RefreshMode) (_ *mentalmodels.Row, err error) {
	ctx, scope, err := s.Engine.Scoped(ctx, rc, bankID, engine.OwnHook)
	if err != nil {
		return nil, err
	}
	mm, err := s.model(ctx, rc, bankID, id)
	if err != nil || mm == nil {
		return nil, err
	}
	if err := scope.CheckWrite(mm.Tags, "mental model '"+id+"'"); err != nil {
		return nil, err
	}
	ctx, span := tracing.StartOperation(ctx, "mental_model_refresh", bankID)
	defer func() { span.Finish(err) }()
	ctx = llm.OperationRun(ctx, &bankID, "refresh_mental_model")
	run, rejected, drafts, err := s.draft(ctx, rc, bankID, *mm, mode)
	var toolErr *reflect.ToolExecutionError
	var noAnswer *reflect.NoAnswerError
	if errors.As(err, &toolErr) || errors.As(err, &noAnswer) {
		reason := refreshtypes.FailureNoAnswer
		if toolErr != nil {
			reason = refreshtypes.FailureRetrievalFailed
		}
		detail := typeAndMessage(err)
		s.RecordFailure(ctx, bankID, id, refreshtypes.OutcomeRefreshFailedError, reason, detail)
		return nil, &tasks.MentalModelRefreshError{
			Msg: fmt.Sprintf("Refresh failed for mental_model_id=%s: %s Previous content preserved in DB; recorded in the model's history for audit.",
				id, detail),
			Outcome: string(refreshtypes.OutcomeRefreshFailedError), Reason: string(reason), Retryable: true, Err: err}
	}
	if err != nil || run == nil {
		return nil, err
	}

	payload := run.ReflectResponse
	payload.Set("outcome", string(run.Outcome))
	if pyval.Truthy(get(mm.Trigger, "keep_trace")) {
		payload.Set("trace", run.ToTrace(s.Engine.Clock.Now().UTC(), false).ModelDump())
	}
	responseSchema := get(mm.Trigger, "response_schema")
	prevStructured := get(mm.ReflectResponse, "structured_output")
	prevBasedOn, hasPrevBasedOn := any(nil), false
	if mm.ReflectResponse != nil {
		prevBasedOn, hasPrevBasedOn = mm.ReflectResponse.Get("based_on")
		hasPrevBasedOn = hasPrevBasedOn && prevBasedOn != nil
	}
	sourceQuery := run.SourceQuery
	full := run.EffectiveMode == refreshtypes.ModeFull
	baseline := run.CurrentContent

	if run.Outcome == refreshtypes.OutcomeContentPreservedNoNewFacts {
		slog.InfoContext(ctx, fmt.Sprintf("[MENTAL_MODELS] Refresh for %s (%s): no new facts found, preserving content", id, run.EffectiveMode))
		if prevStructured != nil {
			payload.Set("structured_output", prevStructured)
		}
		return s.Models.Update(ctx, rc, bankID, id, mentalmodels.Update{ReflectResponse: payload,
			LastRefreshedSourceQuery: &sourceQuery, RefreshWatermark: run.ProcessedWatermark, RefreshCompleted: true,
			FullRefreshCompleted: full, RefreshBaseline: &baseline})
	}

	preserveAndFail := func(reason refreshtypes.RefreshFailureReason, outcome refreshtypes.RefreshOutcome, detail string) error {
		slog.WarnContext(ctx, fmt.Sprintf("[MENTAL_MODELS] Refresh for %s failed (%s); %s", id, reason, detail))
		payload.Set("refresh_skipped", string(reason))
		payload.Set("outcome", string(outcome))
		if prevStructured != nil {
			payload.Set("structured_output", prevStructured)
		}
		if hasPrevBasedOn {
			payload.Set("based_on", prevBasedOn)
		} else {
			payload.Set("based_on", pyjson.NewOrderedMap())
		}
		if _, err := s.Models.Update(ctx, rc, bankID, id, mentalmodels.Update{ReflectResponse: payload, RefreshBaseline: &baseline}); err != nil {
			return err
		}
		s.RecordFailure(ctx, bankID, id, outcome, reason, detail)
		return &tasks.MentalModelRefreshError{
			Msg: fmt.Sprintf("Refresh failed for mental_model_id=%s: %s Previous content preserved in DB; reflect_response.refresh_skipped == '%s' for audit.",
				id, detail, reason),
			Outcome: string(outcome), Reason: string(reason), Retryable: true}
	}

	switch run.Outcome {
	case refreshtypes.OutcomeRefreshFailedEmptyCandidate:
		return nil, preserveAndFail(refreshtypes.FailureEmptyCandidate, run.Outcome,
			"the refresh produced empty content (likely an upstream LLM failure).")
	case refreshtypes.OutcomeRefreshFailedDeltaNotApplied:
		return nil, preserveAndFail(DeltaFailureReason(run.ModeFallbackReason), run.Outcome,
			"delta operations did not reach the document, and the reflect candidate covers only "+
				"memories newer than the last refresh, so writing it would drop the rest of the document. "+
				"If this keeps happening, set the model's refresh mode to full.")
	}

	if rejected != nil {
		err := preserveAndFail(refreshtypes.FailureCandidateRejected, refreshtypes.OutcomeRefreshFailedCandidateReject,
			fmt.Sprintf("the operation validator rejected the new document after %d draft(s): %s.", drafts, reasonOf(rejected)))
		var refusal *tasks.MentalModelRefreshError
		if errors.As(err, &refusal) {
			refusal.Retryable = false
		}
		return nil, err
	}

	if pyval.Truthy(responseSchema) && pyfmt.Strip(run.FinalContent) != "" {
		so := reflect.StructuredOutput{}
		schema, _ := responseSchema.(*pyjson.OrderedMap)
		if schema == nil || s.StructuredOutput == nil {
			msg := "no response_schema, or the content was empty"
			so.Error = &msg
		} else {
			reflectID := "mm-" + pyfmt.Slice(id, 0, 8)
			if so, err = s.StructuredOutput(ctx, run.FinalContent, schema, reflectID, mm.MaxTokens); err != nil {
				return nil, err
			}
		}
		if so.Output == nil {
			why := "None"
			if so.Error != nil {
				why = *so.Error
			}
			return nil, preserveAndFail(refreshtypes.FailureStructuredOutputFailed, refreshtypes.OutcomeRefreshFailedStructuredOutput,
				"structured output extraction failed while a response_schema is configured ("+why+").")
		}
		payload.Set("structured_output", so.Output)
	}

	content := run.FinalContent
	u := mentalmodels.Update{Content: &content, ReflectResponse: payload, LastRefreshedSourceQuery: &sourceQuery,
		RefreshWatermark: run.ProcessedWatermark, RefreshCompleted: true, FullRefreshCompleted: full, RefreshBaseline: &baseline}
	if run.FinalStructured != nil {
		u.StructuredContent = run.FinalStructured.ModelDump()
	}
	return s.Models.Update(ctx, rc, bankID, id, u)
}

// maxRedrafts is how many more drafts a validator can ask for in one refresh.
const maxRedrafts = 3

// draft runs refresh passes until the operation validator accepts the document, or rejects it for good. A redraft is
// always a full refresh with all the reasons so far: a delta would only edit the rejected document.
func (s *Service) draft(ctx context.Context, rc *engine.RequestContext, bankID string, mm Model, mode refreshtypes.RefreshMode) (*Run, *plugin.Rejection, int, error) {
	var reasons []string
	for {
		p := Params{RC: rc, BankID: bankID, Mode: mode}
		if len(reasons) > 0 {
			p.Mode, p.RejectionFeedback = refreshtypes.ModeFull, "- "+strings.Join(reasons, "\n- ")
		}
		drafts := len(reasons) + 1
		run, err := ExecuteRefresh(ctx, s.runDeps(bankID, mm.ID), mm, p)
		if err != nil || run == nil || s.Engine.Validator == nil ||
			run.Outcome != refreshtypes.OutcomeContentWritten && run.Outcome != refreshtypes.OutcomeContentUnchanged {
			return run, nil, drafts, err
		}
		maxTokens := 0
		if mm.MaxTokens != nil {
			maxTokens = *mm.MaxTokens
		}
		var verdict error
		if err := s.Engine.Ask(ctx, "mental_model_candidate", func(v plugin.OperationValidator) error {
			verdict = v.ValidateMentalModelCandidate(ctx, &plugin.MentalModelCandidate{By: engine.Actor(ctx, rc), Bank: bankID, Model: mm.ID,
				Name: mm.Name, SourceQuery: run.SourceQuery, MaxTokens: maxTokens, RefreshMode: string(run.EffectiveMode),
				CurrentContent: run.CurrentContent, Content: run.FinalContent, Attempt: len(reasons), PreviousRejections: slices.Clone(reasons)})
			return verdict
		}); err == nil {
			return run, nil, drafts, nil
		}
		var r *plugin.Rejection
		if !errors.As(verdict, &r) {
			return nil, nil, drafts, verdict
		}
		if !r.Retry || len(reasons) >= maxRedrafts {
			return run, r, drafts, nil
		}
		reasons = append(reasons, reasonOf(r))
	}
}

func reasonOf(r *plugin.Rejection) string {
	if r.Reason == "" {
		return "no reason given"
	}
	return r.Reason
}

// DryRun runs a refresh pass and reports what it would write, writing nothing; nil when the bank
// has no such model.
func (s *Service) DryRun(ctx context.Context, rc *engine.RequestContext, bankID, id string) (*refreshtypes.DryRunResult, error) {
	ctx, _, err := s.Engine.Scoped(ctx, rc, bankID, engine.OwnHook)
	if err == nil {
		err = s.Engine.AskModelRefresh(ctx, rc, bankID, id)
	}
	if err != nil {
		return nil, err
	}
	mm, err := s.model(ctx, rc, bankID, id)
	if err != nil || mm == nil {
		return nil, err
	}
	spanCtx, span := tracing.StartOperation(ctx, "mental_model_dry_run_refresh", bankID)
	run, err := ExecuteRefresh(spanCtx, s.runDeps(bankID, id), *mm, Params{RC: rc, BankID: bankID, OperationLabel: "dry_run_refresh_mental_model"})
	span.Finish(err)
	if err != nil || run == nil {
		return nil, err
	}
	writes := run.Outcome == refreshtypes.OutcomeContentWritten || run.Outcome == refreshtypes.OutcomeContentUnchanged
	preview := run.CurrentContent
	if writes {
		preview = run.FinalContent
	}
	diff := strings.Join(difflib.UnifiedDiff(pyfmt.SplitLines(run.CurrentContent, false), pyfmt.SplitLines(preview, false),
		"current", "preview", ""), "\n")
	basedOn, _ := get(run.ReflectResponse, "based_on").(*pyjson.OrderedMap)
	if basedOn != nil && basedOn.Len() == 0 {
		basedOn = nil
	}
	return &refreshtypes.DryRunResult{MentalModelID: run.MentalModelID, Name: run.Name, RequestedMode: run.RequestedMode,
		EffectiveMode: run.EffectiveMode, ModeFallbackReason: run.ModeFallbackReason, Outcome: run.Outcome, WouldPersist: writes,
		Scope: run.Scope, Window: run.Window, Facts: run.Facts, BasedOn: basedOn, CurrentContent: run.CurrentContent,
		CandidateContent: run.CandidateContent, PreviewContent: preview, Diff: diff, DeltaOperations: run.DeltaOperations,
		Trace: run.ToTrace(s.Engine.Clock.Now().UTC(), true), Usage: run.Usage, DurationMs: run.DurationMs, Warnings: run.Warnings}, nil
}

// RecordFailure adds a failure row to the model's history trimmed to the configured cap. Pausing
// automatic refresh is the worker's, once no retry is left. Best-effort: a failed write is logged.
func (s *Service) RecordFailure(ctx context.Context, bankID, id string, outcome refreshtypes.RefreshOutcome,
	reason refreshtypes.RefreshFailureReason, msg string) {
	st := &s.Engine.Config.Static
	if !st.EnableMentalModelHistory {
		return
	}
	content := pyjson.NewOrderedMap()
	content.Set("kind", mentalmodels.HistoryKindFailure)
	content.Set("outcome", string(outcome))
	content.Set("failure_reason", string(reason))
	content.Set("error_message", msg)
	err := func() error {
		text, err := pyjson.Dumps(content, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return err
		}
		c, err := s.acquire(ctx)
		if err != nil {
			return err
		}
		defer c.Release()
		return s.Models.InsertHistoryRow(ctx, c.Conn, bankID, id, text, st.MentalModelHistoryMaxEntries, true)
	}()
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Failed to record refresh failure for mental model %s: %v", id, err))
	}
}
