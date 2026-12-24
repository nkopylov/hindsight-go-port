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
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	cprompts "github.com/nkopylov/hindsight-go-port/internal/prompts/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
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
	for _, name := range []string{"JSONDecodeError", "ValidationError", "OutputTooLongError", "_IncompleteAnswerError"} {
		if pyerrors.IsInstance(err, name) {
			return FailFast
		}
	}
	if r, ok := exc.(*llm.ResponseError); ok && !r.Retryable {
		return FailFast
	}
	return Retry
}

// IncompleteAnswerError is a re-asked answer that still leaves a newer fact's change without its
// new text.
type IncompleteAnswerError struct{ Msg string }

func (e *IncompleteAnswerError) Error() string   { return e.Msg }
func (e *IncompleteAnswerError) PyClass() string { return "_IncompleteAnswerError" }

// factsFormat is the batch response model as a response format: the provider validates the reply
// into a *core.FactBatchResponse.
type factsFormat struct{ *jsonschema.Schema }

func (factsFormat) Validate(v any) (any, error) { return cprompts.ValidateReply(v) }

// FactsFormat is the response format of a batch whose facts carry the aliases factIDs; strict
// picks the one-shape-per-verdict schema.
func FactsFormat(factIDs []string, strict bool) llm.ResponseFormat {
	if strict {
		return factsFormat{jsonschema.ConsolidationFactsStrict(factIDs)}
	}
	return factsFormat{jsonschema.ConsolidationFacts(factIDs)}
}

// CallWithOneReask is the batch's answer, asking once more with the errors when the reply misses
// the schema or incomplete lists errors for it. A second schema miss returns the validation
// error, a second incomplete answer an *IncompleteAnswerError.
func CallWithOneReask(ctx context.Context, l LLM, req llm.Request, incomplete func(*core.FactBatchResponse) []string) (*core.FactBatchResponse, error) {
	first := req
	first.SkipValidation = true
	res, err := l.Call(ctx, first)
	if err != nil {
		return nil, err
	}
	answer, ok := res.Content.(*core.FactBatchResponse)
	var why, errs string
	if !ok {
		model, ok := req.ResponseFormat.(llm.ReplyModel)
		if !ok {
			model = factsFormat{jsonschema.ConsolidationFacts(nil)}
		}
		v, err := llm.ValidateReply(model, res.Content)
		var verr *pyerrors.ValidationError
		if errors.As(err, &verr) {
			why, errs = cprompts.WhySchema, cprompts.SchemaErrorLines(verr)
		} else if err != nil {
			return nil, err
		} else {
			answer = v.(*core.FactBatchResponse)
		}
	}
	if answer != nil {
		lines := incomplete(answer)
		if len(lines) == 0 {
			return answer, nil
		}
		why, errs = cprompts.WhyIncomplete, strings.Join(lines, "\n")
	}
	correction, err := cprompts.ReaskCorrection(why, errs)
	if err != nil {
		return nil, err
	}
	slog.Warn("[CONSOLIDATION] reply discarded (" + why + "), asking again with the errors:\n" + errs)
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
	if still := incomplete(r); len(still) > 0 {
		return nil, &IncompleteAnswerError{Msg: strings.Join(still, "; ")}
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
	// Outage is set when a single fact failed on a provider outage (5xx, timeout, 429 without a
	// reset hint, 402): the caller retries the operation later instead of marking it failed.
	Outage error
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
	tz, err := cprompts.BankTimezone(cfg.DefaultTimezone)
	if err != nil {
		return nil, err
	}
	notes := make([]core.FactNote, len(batch.Ordered))
	for i, m := range batch.Ordered {
		notes[i] = core.FactNote{FactID: m.ID, Note: core.FactSentence(m.Text)}
		if t := batch.FactTime[m.ID]; t != nil {
			notes[i].Note = t.Time().In(tz).Format("2006-01-02 15:04") + ": " + notes[i].Note
		}
	}
	earlierStateNotes := pyfmt.Strip(cfg.batchConfig().ObservationsMission) == ""
	promptChars := utf8.RuneCountInString(batch.System) + utf8.RuneCountInString(batch.User)
	req := llm.Request{Messages: batch.Messages(), ResponseFormat: FactsFormat(batch.FactIDs, cfg.StrictSchema),
		Temperature: cfg.Temperature, Scope: "consolidation", StrictSchema: &cfg.StrictSchema,
		MaxCompletionTokens: cfg.MaxCompletionTokens, MaxRetries: cfg.LLMMaxRetries, CacheSystem: true}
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
		res, err := b.attempt(ctx, req, batch, poolText, notes, earlierStateNotes, remainingSlots, maxObservations)
		if err == nil {
			res.ObsCount, res.PromptChars, res.FailedAttempts = len(observations), promptChars, failed
			return res, nil
		}
		if ctx.Err() != nil {
			return nil, err
		}
		class := ClassifyBatchFailure(err)
		metrics.Default().RecordConsolidationBatchFailure(ctx, string(class), pyerrors.Class(err))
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
	if len(memories) == 1 && lastErr != nil {
		if c, ok := llm.StatusCodeOf(lastErr); llm.IsTransientRemoteError(lastErr) || (ok && c == 402) {
			return &BatchLLMResult{Creates: []*core.CreateAction{}, Updates: []*core.UpdateAction{}, Deletes: []core.DeleteAction{},
				Skips: []core.SkipAction{}, ObsCount: len(observations), PromptChars: promptChars, Failed: true, FailedAttempts: failed,
				Outage: lastErr}, nil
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
	notes []core.FactNote, earlierStateNotes bool, remainingSlots *int, maxObservations int) (*BatchLLMResult, error) {
	answer, err := CallWithOneReask(ctx, b.LLM, req, batch.BlankCorrections)
	if err != nil {
		return nil, err
	}
	actions, err := answer.WithRealIDs(batch.RealID).ToActions(poolText, notes, batch.StatedAfter, earlierStateNotes)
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
