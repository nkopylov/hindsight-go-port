package remote

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// Retry bounds the retries of one logical call: MaxRetries extra attempts per request, and no more
// than BudgetSeconds spent on failed attempts and backoff.
type Retry struct {
	MaxRetries     int
	InitialBackoff float64 // seconds
	MaxBackoff     float64 // seconds
	BudgetSeconds  float64

	Sleep  func(context.Context, time.Duration) error
	Jitter func() float64
	Now    func() time.Time
}

// NewRetry is a policy that waits for real.
func NewRetry(maxRetries int, initialBackoff, maxBackoff, budget float64) Retry {
	return Retry{MaxRetries: maxRetries, InitialBackoff: initialBackoff, MaxBackoff: maxBackoff, BudgetSeconds: budget,
		Sleep: sleep, Jitter: jitter, Now: clock.MonoNow}
}

// Budget is the retry time one logical call has left; its concurrent requests share it.
type Budget struct {
	mu   sync.Mutex
	left float64
}

// Budget is a full budget for one logical call.
func (r Retry) Budget() *Budget { return &Budget{left: max(0, r.BudgetSeconds)} }

func (b *Budget) spend(seconds float64) (left float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.left = max(0, b.left-max(0, seconds))
	return b.left
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// jitter is a factor in [0.8, 1.2).
func jitter() float64 { return 0.8 + 0.4*rand.Float64() }

func errorLabel(err error) string {
	var se *StatusError
	if errors.As(err, &se) {
		return fmt.Sprintf("HTTP %d", se.Code)
	}
	var c llm.PyClasser
	if errors.As(err, &c) {
		return c.PyClass()
	}
	return "Exception"
}

// Do runs f until it succeeds, fails for good or r and budget allow no further attempt.
func Do[T any](ctx context.Context, r Retry, budget *Budget, provider string, f func() (T, error)) (T, error) {
	attempts := r.MaxRetries + 1
	for attempt := 0; ; attempt++ {
		started := r.Now()
		v, err := f()
		if err == nil || ctx.Err() != nil || !IsTransient(err) {
			return v, err
		}
		left := budget.spend(r.Now().Sub(started).Seconds())
		detail := []rune(err.Error())
		detail = detail[:min(len(detail), 200)]
		if attempt >= attempts-1 {
			slog.Error(fmt.Sprintf("%s call failed after %d attempt(s) (%s): %s", provider, attempts, errorLabel(err), string(detail)))
			return v, err
		}
		if left <= 0 {
			slog.Error(fmt.Sprintf("%s call failed on attempt %d/%d (%s) and the %.1fs retry budget is exhausted, giving up: %s",
				provider, attempt+1, attempts, errorLabel(err), r.BudgetSeconds, string(detail)))
			return v, err
		}
		wait := min(min(r.InitialBackoff*math.Pow(2, float64(attempt)), r.MaxBackoff)*r.Jitter(), left)
		left = budget.spend(wait)
		slog.Warn(fmt.Sprintf("%s call failed (attempt %d/%d, %s), retrying in %.2fs (%.1fs of retry budget left): %s",
			provider, attempt+1, attempts, errorLabel(err), wait, left, string(detail)))
		llm.RecordRetriedAttempt(ctx, err, r.Now().Sub(started))
		if err := r.Sleep(ctx, time.Duration(wait*float64(time.Second))); err != nil {
			return v, err
		}
	}
}
