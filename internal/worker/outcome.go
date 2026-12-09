package worker

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// RetryAt asks the worker to put the task back to pending until At, counting a retry.
type RetryAt = tasks.RetryTaskAt

// Defer asks the worker to put the task back to pending until At without counting a retry.
type Defer = tasks.DeferOperation

// WallTimeoutError is a task cut off by its wall-clock ceiling: Message is what the row records,
// Stage the stage it was in.
type WallTimeoutError struct {
	Message string
	Stage   string
}

func (e *WallTimeoutError) Error() string   { return e.Message }
func (e *WallTimeoutError) PyClass() string { return "_WallTimeoutExceeded" }

const (
	appendConflictDeferBase    = 2.0
	appendConflictDeferMax     = 300.0
	rateLimitDeferBase         = 15.0
	storeBackpressureMaxDefers = 180

	// AppendConflictDefersKey, RateLimitDefersKey and StoreBackpressureDefersKey are the
	// result_metadata counters of each kind of deferral.
	AppendConflictDefersKey    = "append_conflict_defers"
	RateLimitDefersKey         = "rate_limit_defers"
	StoreBackpressureDefersKey = "store_backpressure_defers"

	// StoreBackpressureStage is the stage the timeout notification names for a store that never
	// stopped shedding.
	StoreBackpressureStage = "store_backpressure.backoff"
)

// Uniform is random.uniform(lo, hi).
type Uniform func(lo, hi float64) float64

// DefaultUniform draws from math/rand.
func DefaultUniform(lo, hi float64) float64 { return lo + (hi-lo)*rand.Float64() }

// NoJitter is the midpoint of [lo, hi]: a jitter of 0.
func NoJitter(lo, hi float64) float64 { return (lo + hi) / 2 }

// AppendConflictDeferSeconds is the jittered backoff of the deferCount-th deferral (1-based):
// base doubling up to 300 s, times U(0.5, 1.5).
func AppendConflictDeferSeconds(deferCount int, base float64, uniform Uniform) float64 {
	delay := base * math.Ldexp(1, max(0, deferCount-1))
	return math.Min(delay, appendConflictDeferMax) * uniform(0.5, 1.5)
}

// TimedeltaSeconds is timedelta(seconds=x) for a finite x: whole microseconds, the fraction
// rounded half to even the way CPython accumulates it.
func TimedeltaSeconds(x float64) time.Duration {
	intPart, frac := math.Modf(x)
	us := int64(intPart) * 1_000_000
	if frac == 0 {
		return time.Duration(us) * time.Microsecond
	}
	// The conversion rounds the product, so it cannot be fused into Modf's subtraction.
	whole, left := math.Modf(float64(1e6 * frac))
	us += int64(whole)
	if left != 0 {
		r := math.Round(left)
		if math.Abs(r-left) == 0.5 {
			odd := float64(us & 1)
			r = 2*math.Round((left+odd)*0.5) - odd
		}
		us += int64(r)
	}
	return time.Duration(us) * time.Microsecond
}

// ActionKind is what the worker writes for a finished execution.
type ActionKind int

const (
	// ActionNone writes nothing: the execution was cancelled.
	ActionNone ActionKind = iota
	ActionCompleted
	ActionFailed
	ActionRetry
	ActionDefer
)

// Action is the terminal write of one execution.
type Action struct {
	Kind     ActionKind
	At       time.Time
	Message  string
	Metadata *pyjson.OrderedMap
	// Direct writes once, without the terminal write's retries.
	Direct bool
	// NotifyStage, when set, runs the wall-timeout notification with Message and this stage.
	NotifyStage string
}

// Classifier holds what the worker's classification reads besides the error.
type Classifier struct {
	Now               time.Time
	BackpressureDefer time.Duration
	Uniform           Uniform
	// DeferCount is the operation's result_metadata counter of key; 0 when it cannot be read.
	DeferCount func(key string) int
}

func counter(key string, n int) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set(key, int64(n))
	return m
}

// Classify is the worker's write for an execution of taskType that ended with err: a wall
// timeout fails, a deferral or retry is scheduled, a shedding store is deferred up to 180 times,
// a deferred task type's 429 and a lost append race are deferred with jitter, anything else fails.
// A cancelled execution writes nothing.
func (c Classifier) Classify(ctx context.Context, taskType string, err error) Action {
	if err == nil {
		return Action{Kind: ActionCompleted}
	}
	if ctx.Err() != nil && errors.Is(err, context.Canceled) {
		return Action{Kind: ActionNone}
	}
	switch o := pyerrors.Outer(err).(type) {
	case *WallTimeoutError:
		return Action{Kind: ActionFailed, Message: o.Message, NotifyStage: o.Stage}
	case *Defer:
		return Action{Kind: ActionDefer, At: o.At, Message: o.Reason}
	case *RetryAt:
		return Action{Kind: ActionRetry, At: o.At, Message: o.Msg}
	}
	text := pyfmt.Slice(pyerrors.Str(err), 0, 400)
	stuck := ""
	if tasks.IsStoreBackpressure(err) {
		n := c.DeferCount(StoreBackpressureDefersKey) + 1
		if n <= storeBackpressureMaxDefers {
			return Action{Kind: ActionDefer, At: c.Now.Add(c.BackpressureDefer),
				Message:  fmt.Sprintf("store backpressure (deferral #%d): %s", n, text),
				Metadata: counter(StoreBackpressureDefersKey, n)}
		}
		stuck = fmt.Sprintf("the store kept shedding this write: deferred %d times "+
			"for backpressure and never accepted it. Last error: ", storeBackpressureMaxDefers)
	}
	if rateLimitDeferred(taskType) && tasks.IsUpstreamRateLimit(err) {
		n := c.DeferCount(RateLimitDefersKey) + 1
		return Action{Kind: ActionDefer, Direct: true,
			At:       c.Now.Add(TimedeltaSeconds(AppendConflictDeferSeconds(n, rateLimitDeferBase, c.Uniform))),
			Message:  fmt.Sprintf("upstream rate limit (deferral #%d): %s", n, text),
			Metadata: counter(RateLimitDefersKey, n)}
	}
	if tasks.IsAppendConflict(err) {
		n := c.DeferCount(AppendConflictDefersKey) + 1
		return Action{Kind: ActionDefer, Direct: true,
			At:       c.Now.Add(TimedeltaSeconds(AppendConflictDeferSeconds(n, appendConflictDeferBase, c.Uniform))),
			Message:  fmt.Sprintf("append conflict (deferral #%d): %s", n, text),
			Metadata: counter(AppendConflictDefersKey, n)}
	}
	a := Action{Kind: ActionFailed, Message: stuck + pyerrors.FormatTaskError(err)}
	if stuck != "" {
		a.NotifyStage = StoreBackpressureStage
	}
	return a
}

func rateLimitDeferred(taskType string) bool {
	for _, t := range tasks.RateLimitDeferredTasks {
		if t == taskType {
			return true
		}
	}
	return false
}
