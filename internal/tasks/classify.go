// Package tasks holds the engine side of a task's outcome: how the error a task handler returned
// becomes a retry, a deferral, a failure the engine records itself, or an error for the worker.
package tasks

import (
	"context"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// RetryTaskAt asks the worker to put the task back to pending until At, counting a retry.
type RetryTaskAt struct {
	At  time.Time
	Msg string
}

func (e *RetryTaskAt) Error() string   { return e.Msg }
func (e *RetryTaskAt) PyClass() string { return "RetryTaskAt" }

// DeferOperation asks the worker to put the task back to pending until At without counting a retry.
type DeferOperation struct {
	At     time.Time
	Reason string
	Err    error
}

func (e *DeferOperation) Error() string   { return e.Reason }
func (e *DeferOperation) PyClass() string { return "DeferOperation" }
func (e *DeferOperation) Unwrap() error   { return e.Err }

// MentalModelRefreshError is a refresh that could not produce content; Retryable false means a
// validator rejected the document for good.
type MentalModelRefreshError struct {
	Msg       string
	Outcome   string
	Reason    string
	Retryable bool
}

func (e *MentalModelRefreshError) Error() string   { return e.Msg }
func (e *MentalModelRefreshError) PyClass() string { return "MentalModelRefreshError" }

const (
	embeddingsDownDefer      = 60 * time.Second
	modelMismatchDefer       = 60 * time.Second
	consolidationBackoffBase = 5
	consolidationBackoffMax  = 1800
	reembedGuardSQLState     = "HS503"
)

// RateLimitDeferredTasks are the task types whose upstream 429 the worker defers instead of failing.
var RateLimitDeferredTasks = []string{"knowledge_ingest"}

func rateLimitDeferred(taskType string) bool {
	for _, t := range RateLimitDeferredTasks {
		if t == taskType {
			return true
		}
	}
	return false
}

// ConsolidationRetryBackoff is the delay before the retry-th consolidation retry: 5 s doubling to 1800 s.
func ConsolidationRetryBackoff(retryCount int) int {
	if retryCount < 0 {
		return consolidationBackoffBase >> min(-retryCount, 63)
	}
	if retryCount >= 9 {
		return consolidationBackoffMax
	}
	return min(consolidationBackoffBase<<retryCount, consolidationBackoffMax)
}

var backpressureMarkers = []string{"fold behind", "write bound", "StatusCode.UNAVAILABLE", "writes are shed"}

// IsStoreBackpressure reports a store shedding the write: a refusal marker in the text of any
// link of the cause/context chain.
func IsStoreBackpressure(err error) bool {
	return pyerrors.Walk(err, func(link error) bool {
		text := pyerrors.StrOf(link)
		for _, m := range backpressureMarkers {
			if strings.Contains(text, m) {
				return true
			}
		}
		return false
	})
}

// IsAppendConflict reports an append that lost its race on its document, anywhere in the chain.
func IsAppendConflict(err error) bool {
	return pyerrors.Walk(err, func(link error) bool {
		c := pyerrors.ClassOf(link)
		return c != "" && (pyerrors.IsInstanceClass(c, "ConcurrentAppendConflict") || pyerrors.IsInstanceClass(c, "StoreWriteConflict"))
	})
}

// IsUpstreamRateLimit reports an upstream 429 anywhere in the chain.
func IsUpstreamRateLimit(err error) bool {
	return pyerrors.Walk(err, func(link error) bool {
		c, ok := pyerrors.LinkStatusCode(link)
		return ok && c == 429
	})
}

// IsEmbeddingModelMismatch reports Postgres refusing a write because this server runs another
// embedding model: the re-embed guard's SQLSTATE or pgvector's dimension complaint.
func IsEmbeddingModelMismatch(err error) bool {
	if pyerrors.SQLState(err) == reembedGuardSQLState {
		return true
	}
	text := pyerrors.Str(err)
	return strings.Contains(text, "different vector dimensions") ||
		(strings.Contains(text, " dimensions, not ") && strings.Contains(text, "expected "))
}

func isInvalidEmbeddingDimension(err error) bool {
	m := pyfmt.Lower(pyerrors.Str(err))
	return strings.Contains(m, "different vector dimensions") ||
		(strings.Contains(m, "embedding") && strings.Contains(m, "dimension") && strings.Contains(m, "expected"))
}

// IsNonRetryable reports a failure a rerun repeats: an invalid retain request, a constraint
// violation other than a foreign-key race, a poisoned embedding dimension, a provider refusing
// the content or the credentials (401/403), or a refresh a validator rejected for good.
func IsNonRetryable(err error) bool {
	if pyerrors.IsInstance(err, "ForeignKeyViolationError") {
		return false
	}
	if pyerrors.IsInstance(err, "InvalidRetainRequestError") ||
		pyerrors.IsInstance(err, "IntegrityConstraintViolationError") ||
		isInvalidEmbeddingDimension(err) ||
		pyerrors.IsInstance(err, "ProviderContentPolicyError") ||
		pyerrors.IsInstance(err, "ProviderAuthError") {
		return true
	}
	if c, ok := pyerrors.StatusCodeOf(err); ok && (c == 401 || c == 403) {
		return true
	}
	if r, ok := pyerrors.Outer(err).(*MentalModelRefreshError); ok && !r.Retryable {
		return true
	}
	return false
}

// Effects are the writes the engine makes while it classifies a failure.
type Effects interface {
	MarkFailed(ctx context.Context, errorMessage string)
	// ConsolidationFailed fires consolidation.completed with status failed.
	ConsolidationFailed(ctx context.Context, errorMessage string)
	// RefreshFailed fires mental_model.refreshed with status failed.
	RefreshFailed(ctx context.Context, err error, errorMessage string)
	// PauseAutomaticRefresh stamps the model's last_refresh_failed_at.
	PauseAutomaticRefresh(ctx context.Context)
	// OtherPendingConsolidation is another pending consolidation of the bank, or "".
	OtherPendingConsolidation(ctx context.Context) string
	MarkSuperseded(ctx context.Context, supersededBy, errorMessage string)
}

// Task is what the classification reads of the task that failed.
type Task struct {
	Type         string
	BankID       string
	HasOperation bool
	RetryCount   int
	MaxRetries   int
	RetryBackoff time.Duration
	Now          time.Time
}

// Classify is the engine's answer to a handler's error, checked in a fixed order: nil when
// the engine handled it (dropped, failed, superseded), a *RetryTaskAt or *DeferOperation for the
// worker to schedule, or an error for the worker to classify (retries exhausted, store
// backpressure, a deferred task type's 429).
func Classify(ctx context.Context, t Task, err error, fx Effects) error {
	outer := pyerrors.Outer(err)
	switch o := outer.(type) {
	case *llm.RateLimitResetError:
		return &DeferOperation{At: o.RetryAt, Reason: pyerrors.Str(err), Err: err}
	case *RetryTaskAt, *DeferOperation:
		return outer
	}
	switch {
	case pyerrors.IsInstance(err, "EmbeddingsUnavailableError"):
		return &DeferOperation{At: t.Now.Add(embeddingsDownDefer), Reason: pyerrors.Str(err), Err: err}
	case pyerrors.IsInstance(err, "BankDeletedError"):
		return nil
	case IsEmbeddingModelMismatch(err):
		return &DeferOperation{At: t.Now.Add(modelMismatchDefer), Reason: pyerrors.Str(err), Err: err}
	case rateLimitDeferred(t.Type) && IsUpstreamRateLimit(err), IsStoreBackpressure(err):
		return err
	}
	msg := pyerrors.FormatTaskError(err)
	if t.Type == "file_convert_retain" || (t.Type == "knowledge_ingest" && pyerrors.IsInstance(err, "ValueError")) {
		if t.HasOperation {
			fx.MarkFailed(ctx, msg)
		}
		return nil
	}
	if IsNonRetryable(err) {
		refreshFinalFailure(ctx, t, err, msg, fx)
		if t.Type == "consolidation" && t.HasOperation {
			fx.ConsolidationFailed(ctx, msg)
		}
		if t.HasOperation {
			fx.MarkFailed(ctx, msg)
		}
		return nil
	}
	if t.Type == "consolidation" && t.HasOperation {
		if t.BankID != "" {
			if by := fx.OtherPendingConsolidation(ctx); by != "" {
				fx.MarkSuperseded(ctx, by, msg)
				return nil
			}
		}
		fx.ConsolidationFailed(ctx, msg)
		return &RetryTaskAt{At: t.Now.Add(time.Duration(ConsolidationRetryBackoff(t.RetryCount)) * time.Second), Msg: msg}
	}
	if t.RetryCount < t.MaxRetries {
		return &RetryTaskAt{At: t.Now.Add(t.RetryBackoff), Msg: msg}
	}
	refreshFinalFailure(ctx, t, err, msg, fx)
	return err
}

// refreshFinalFailure is a refresh that failed with no retry left: it pauses automatic refresh
// unless the failure was temporary, then fires the failed webhook.
func refreshFinalFailure(ctx context.Context, t Task, err error, msg string, fx Effects) {
	if t.Type != "refresh_mental_model" {
		return
	}
	if !transientRemote(err) {
		fx.PauseAutomaticRefresh(ctx)
	}
	if t.HasOperation {
		fx.RefreshFailed(ctx, err, msg)
	}
}

var transientNames = map[string]bool{"APIConnectionError": true, "APIError": true, "APITimeoutError": true,
	"ConnectionError": true, "InternalServerError": true, "RateLimitError": true, "ServiceUnavailableError": true,
	"Timeout": true, "TimeoutError": true}

// transientRemote is is_transient_remote_error: Go's own errors by llm.IsTransientRemoteError, and
// a chain of Python classes (a reflect timeout is a TimeoutError) by the reference's names.
func transientRemote(err error) bool {
	if llm.IsTransientRemoteError(err) {
		return true
	}
	verdict := false
	pyerrors.Walk(err, func(link error) bool {
		class := pyerrors.ClassOf(link)
		if pyerrors.IsInstanceClass(class, "ProviderAuthError") || pyerrors.IsInstanceClass(class, "ProviderContentPolicyError") {
			return true
		}
		if c, ok := pyerrors.LinkStatusCode(link); ok {
			verdict = c >= 500 || c == 408 || c == 409 || c == 425 || c == 429
			return true
		}
		if transientNames[class] || pyerrors.IsInstanceClass(class, "TimeoutError") || pyerrors.IsInstanceClass(class, "ConnectionError") {
			verdict = true
			return true
		}
		return false
	})
	return verdict
}
