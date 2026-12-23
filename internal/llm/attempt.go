package llm

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

// RunAttempt runs one upstream attempt (counted from 0) with the attempt permits held. An attempt
// that fails with its permits held leaves the task's stage marked ".backoff".
func (p CallParams) RunAttempt(ctx context.Context, name string, attempt int, exchange func() error) (err error) {
	if p.AttemptPermits != nil {
		release, err := p.AttemptPermits(ctx)
		if err != nil {
			return err
		}
		defer release()
	}
	defer func() {
		if s, ok := stage.Get(ctx); p.AttemptPermits != nil && err != nil && ok && !strings.HasSuffix(s, ".backoff") {
			stage.Set(ctx, s+".backoff")
		}
	}()
	stage.Set(ctx, fmt.Sprintf("llm.%s.%s.attempt=%d/%d", name, p.Scope, attempt+1, p.MaxRetries+1))
	return exchange()
}

// Backoff is the exponential wait after attempt (counted from 0), without jitter.
func (p CallParams) Backoff(attempt int) time.Duration {
	return time.Duration(math.Min(p.InitialBackoff*math.Ldexp(1, attempt), p.MaxBackoff) * float64(time.Second))
}

// Sleep waits d or until ctx is done.
func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Calls traces the calls of one provider.
type Calls struct {
	Provider, Model string
	Recorder        Recorder
}

// Record counts a call in the metrics and traces it.
func (c Calls) Record(ctx context.Context, r CallRecord) {
	r.Provider, r.Model = c.Provider, c.Model
	r.Measure(ctx)
	if c.Recorder != nil {
		c.Recorder.RecordLLMCall(ctx, r)
	}
}

// Retried traces a failed attempt that is about to be retried, with the usage of the reply it
// got; usage is consumed, so that a later attempt does not report it again.
func (c Calls) Retried(ctx context.Context, p CallParams, err error, d time.Duration, usage *TokenUsage) {
	c.Record(ctx, CallRecord{Scope: p.Scope, Messages: p.Messages, Usage: *usage, Duration: d, Err: err})
	*usage = TokenUsage{}
	SetResponseUsage(ctx, TokenUsage{})
}
