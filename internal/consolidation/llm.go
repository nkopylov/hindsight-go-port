package consolidation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	cprompts "github.com/nkopylov/hindsight-go-port/internal/prompts/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// FailureClass is how the batch attempt loop treats an error of the LLM call.
type FailureClass string

const (
	// Propagate: not a batch failure; the caller's handler sees it.
	Propagate FailureClass = "propagate"
	// FailFast: a re-send of the identical payload cannot help.
	FailFast FailureClass = "fail_fast"
	// Retry: transport-shaped; an unchanged re-send may succeed.
	Retry FailureClass = "retry"
)

const (
	outerRetryInitialBackoff = 1.0
	outerRetryMaxBackoff     = 8.0
)

// ClassifyBatchFailure decides how the batch attempt loop reacts to err.
func ClassifyBatchFailure(err error) FailureClass {
	exc := pyerrors.Outer(err)
	if _, ok := exc.(*llm.RateLimitResetError); ok {
		return Propagate
	}
	if c, ok := pyerrors.LinkStatusCode(exc); ok && (c == 401 || c == 403) {
		return Propagate
	}
	for _, name := range []string{"JSONDecodeError", "ValidationError", "OutputTooLongError"} {
		if pyerrors.IsInstance(err, name) {
			return FailFast
		}
	}
	if r, ok := exc.(*llm.ResponseError); ok && !r.Retryable {
		return FailFast
	}
	return Retry
}

// factsFormat is the batch response model as a response format: the provider validates the reply
// into a *core.FactBatchResponse.
type factsFormat struct{ *jsonschema.Schema }

func (factsFormat) Validate(v any) (any, error) { return cprompts.ValidateReply(v) }

// FactsFormat is the response format of a batch whose facts carry the aliases factIDs.
func FactsFormat(factIDs []string) llm.ResponseFormat {
	return factsFormat{jsonschema.ConsolidationFacts(factIDs)}
}

// CallWithOneReask is the batch's answer, asking once more with the validation errors when the
// reply misses the schema; a second miss returns the validation error.
func CallWithOneReask(ctx context.Context, l LLM, req llm.Request) (*core.FactBatchResponse, error) {
	first := req
	first.SkipValidation = true
	res, err := l.Call(ctx, first)
	if err != nil {
		return nil, err
	}
	if r, ok := res.Content.(*core.FactBatchResponse); ok {
		return r, nil
	}
	answer, err := cprompts.ValidateReply(res.Content)
	var verr *pyerrors.ValidationError
	if !errors.As(err, &verr) {
		return answer, err
	}
	correction, err := cprompts.ReaskCorrection(verr)
	if err != nil {
		return nil, err
	}
	slog.Warn("[CONSOLIDATION] reply did not match the schema, asking again with the errors:\n" + errorLines(verr))
	second := req
	if second.Messages, err = llm.ReaskMessages(req.Messages, res.Content, correction); err != nil {
		return nil, err
	}
	res, err = l.Call(ctx, second)
	if err != nil {
		return nil, err
	}
	r, ok := res.Content.(*core.FactBatchResponse)
	if !ok {
		return nil, fmt.Errorf("consolidation: the LLM answered a %T", res.Content)
	}
	return r, nil
}

// BatchLLMResult is one batch's LLM outcome.
type BatchLLMResult struct {
	Creates        []*core.CreateAction
	Updates        []*core.UpdateAction
	Deletes        []core.DeleteAction
	Skips          []core.SkipAction
	ObsCount       int
	PromptChars    int
	Failed         bool
	FailedAttempts int
}

// BatchMemory is one fact of a batch as the consolidation reads it.
type BatchMemory struct {
	ID   string
	Text string
	cprompts.Times
}

// Batcher runs the LLM step of consolidation batches.
type Batcher struct {
	LLM    LLM
	Config *Config
	// Sleep waits between attempts; nil sleeps on the context.
	Sleep func(ctx context.Context, d time.Duration) error
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ConsolidateBatch makes the single LLM call of a batch against the pooled observations, with up
// to Config.MaxAttempts attempts; a batch the model could not answer comes back Failed.
func (b *Batcher) ConsolidateBatch(ctx context.Context, memories []BatchMemory, observations []cprompts.Observation,
	sourceFacts map[string]cprompts.SourceFact, remainingSlots *int, maxObservations int, closest map[string][]string) (*BatchLLMResult, error) {
	cfg := b.Config
	in := cprompts.BatchInput{Observations: observations, SourceFacts: sourceFacts, Config: cfg.batchConfig(),
		RemainingSlots: remainingSlots, MaxObservations: maxObservations, Closest: closest}
	for _, m := range memories {
		in.Memories = append(in.Memories, cprompts.Memory{ID: m.ID, Text: m.Text, Times: m.Times})
	}
	batch, err := cprompts.BuildBatch(in)
	if err != nil {
		return nil, err
	}
	poolText := make(map[string]string, len(observations))
	for _, o := range observations {
		poolText[o.ID] = o.Text
	}
	notes := make([]core.FactNote, len(batch.Ordered))
	for i, m := range batch.Ordered {
		notes[i] = core.FactNote{FactID: m.ID, Note: core.FactSentence(m.Text)}
		if t := batch.FactTime[m.ID]; t != nil {
			notes[i].Note = minuteStamp(t) + ": " + notes[i].Note
		}
	}
	after := func(a, b *pyiso.DateTime) bool { return a != nil && b != nil && a.Time().After(b.Time()) }
	statedAfter := func(fid, oid string) bool { return after(batch.ObsTime[oid], batch.FactTime[fid]) }
	marked := func(fid, oid string) bool {
		for _, id := range closest[fid] {
			if id == oid {
				return true
			}
		}
		return after(batch.ObsTime[oid], batch.NewestFact)
	}
	promptChars := utf8.RuneCountInString(batch.System) + utf8.RuneCountInString(batch.User)
	req := llm.Request{Messages: batch.Messages(), ResponseFormat: FactsFormat(batch.FactIDs),
		Temperature: cfg.Temperature, Scope: "consolidation", StrictSchema: &cfg.StrictSchema,
		MaxCompletionTokens: cfg.MaxCompletionTokens, MaxRetries: cfg.LLMMaxRetries}
	label := batchLabel(memories)
	sleep := b.Sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	failed := 0
	attempts := 0
	var lastErr error
	for attempt := 1; attempt <= cfg.MaxAttempts; attempt++ {
		attempts = attempt
		res, err := b.attempt(ctx, req, batch, poolText, notes, statedAfter, marked, remainingSlots, maxObservations)
		if err == nil {
			res.ObsCount, res.PromptChars, res.FailedAttempts = len(observations), promptChars, failed
			return res, nil
		}
		if ctx.Err() != nil {
			return nil, err
		}
		class := ClassifyBatchFailure(err)
		failed++
		if class == Propagate {
			slog.Warn(fmt.Sprintf("[CONSOLIDATION] LLM batch call for %s raised a non-batch failure (%s); propagating to "+
				"the task handler rather than marking the memories failed: %s", label, pyerrors.Class(err), pyerrors.Str(err)))
			return nil, err
		}
		lastErr = err
		if class == FailFast {
			slog.Warn(fmt.Sprintf("[CONSOLIDATION] LLM batch call failed (attempt %d/%d) for %s with a non-retryable %s; "+
				"not re-sending the identical payload: %s", attempt, cfg.MaxAttempts, label, pyerrors.Class(err), pyerrors.Str(err)))
			break
		}
		slog.Warn(fmt.Sprintf("[CONSOLIDATION] LLM batch call failed (attempt %d/%d) for %s: %s",
			attempt, cfg.MaxAttempts, label, pyerrors.Str(err)))
		if attempt < cfg.MaxAttempts {
			secs := min(outerRetryInitialBackoff*float64(int(1)<<(attempt-1)), outerRetryMaxBackoff)
			if err := sleep(ctx, time.Duration(secs*float64(time.Second))); err != nil {
				return nil, err
			}
		}
	}
	last := "None"
	if lastErr != nil {
		last = pyerrors.Str(lastErr)
	}
	slog.Error(fmt.Sprintf("[CONSOLIDATION] LLM batch call failed after %d/%d attempt(s) for %s, skipping batch "+
		"(the caller will bisect it). Last error: %s", attempts, cfg.MaxAttempts, label, last))
	return &BatchLLMResult{Creates: []*core.CreateAction{}, Updates: []*core.UpdateAction{}, Deletes: []core.DeleteAction{},
		Skips: []core.SkipAction{}, ObsCount: len(observations), PromptChars: promptChars, Failed: true, FailedAttempts: failed}, nil
}

func (b *Batcher) attempt(ctx context.Context, req llm.Request, batch *cprompts.Batch, poolText map[string]string,
	notes []core.FactNote, statedAfter, marked func(string, string) bool, remainingSlots *int, maxObservations int) (*BatchLLMResult, error) {
	answer, err := CallWithOneReask(ctx, b.LLM, req)
	if err != nil {
		return nil, err
	}
	actions, err := answer.WithRealIDs(batch.RealID).ToActions(poolText, notes, statedAfter, marked)
	if err != nil {
		return nil, err
	}
	creates := actions.Creates
	if remainingSlots != nil && *remainingSlots >= 0 && len(creates) > *remainingSlots {
		slog.Info(fmt.Sprintf("[CONSOLIDATION] Truncating %d creates to %d (max_observations_per_scope=%d)",
			len(creates), *remainingSlots, maxObservations))
		creates = creates[:*remainingSlots]
	}
	return &BatchLLMResult{Creates: creates, Updates: actions.Updates, Deletes: actions.Deletes, Skips: actions.Skips}, nil
}

func errorLines(e *pyerrors.ValidationError) string {
	errs := e.Errors[:min(len(e.Errors), 10)]
	lines := make([]string, len(errs))
	for i, le := range errs {
		parts := make([]string, len(le.Loc))
		for k, p := range le.Loc {
			parts[k] = fmt.Sprint(p)
		}
		loc := strings.Join(parts, ".")
		if loc == "" {
			loc = "(top level)"
		}
		lines[i] = "- " + loc + ": " + le.Msg
	}
	return strings.Join(lines, "\n")
}

func minuteStamp(t *pyiso.DateTime) string {
	return fmt.Sprintf("%04d-%02d-%02d %02d:%02d", t.Year, t.Month, t.Day, t.Hour, t.Minute)
}

func batchLabel(memories []BatchMemory) string {
	ids := make([]string, len(memories))
	for i, m := range memories {
		ids[i] = m.ID
	}
	label := strings.Join(ids, ", ")
	if len(ids) > 5 {
		label = fmt.Sprintf("%s, ... +%d more", strings.Join(ids[:3], ", "), len(ids)-3)
	}
	return fmt.Sprintf("%d memories [%s]", len(ids), label)
}
