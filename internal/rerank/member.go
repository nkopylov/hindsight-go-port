package rerank

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/rerank/cohere"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

const traceScope = "rerank"

// Member is a configured reranker: its model behind the per-candidate token cap, the trace row of
// each call to a model and, for a remote one, the retries.
type Member struct {
	Model
	// MaxTokensPerCandidate cuts each document to that many tokens of Encoding; nil sends it whole.
	MaxTokensPerCandidate *int
	Encoding              *tokenizer.Encoding

	traced bool
	// ownRetries: the model retries by itself (tei) or never (local), the member adds no retry policy.
	ownRetries bool
	modelName  string
	retry      retry
	recorder   llm.ModelCallRecorder
}

func (m *Member) Predict(ctx context.Context, pairs [][2]string) ([]float64, error) {
	docs := make([]string, len(pairs))
	for i, p := range pairs {
		docs[i] = p[1]
	}
	if m.MaxTokensPerCandidate != nil && len(pairs) > 0 {
		cut := make([][2]string, len(pairs))
		for i, tr := range m.Encoding.TruncateMany(docs, *m.MaxTokensPerCandidate) {
			docs[i] = tr.Text
			cut[i] = [2]string{pairs[i][0], tr.Text}
		}
		pairs = cut
	}
	if !m.traced {
		return m.Model.Predict(ctx, pairs)
	}
	return llm.TraceModelCall(ctx, m.recorder, llm.ModelOwner{Provider: m.ProviderName(), Model: m.modelName}, traceScope,
		len(pairs), traceInput(pairs, docs), func(ctx context.Context) ([]float64, error) {
			if m.ownRetries {
				return m.Model.Predict(ctx, pairs)
			}
			return m.retry.call(ctx, m.ProviderName(), func() ([]float64, error) { return m.Model.Predict(ctx, pairs) })
		}, traceOutput)
}

func traceInput(pairs [][2]string, docs []string) *pyjson.OrderedMap {
	queries, documents := []any{}, make([]any, len(docs))
	seen := map[string]bool{}
	for i, p := range pairs {
		if !seen[p[0]] {
			seen[p[0]] = true
			queries = append(queries, p[0])
		}
		documents[i] = docs[i]
	}
	in := pyjson.NewOrderedMap()
	in.Set("queries", queries)
	in.Set("documents", documents)
	return in
}

func traceOutput(scores []float64) any {
	l := make([]any, len(scores))
	for i, s := range scores {
		l[i] = s
	}
	out := pyjson.NewOrderedMap()
	out.Set("scores", l)
	return out
}

// remote is a Cohere-compatible endpoint; slots, when set, caps the requests in flight.
type remote struct {
	name   string
	client *cohere.Client
	slots  chan struct{}
}

func (r *remote) ProviderName() string { return r.name }

func (r *remote) Predict(ctx context.Context, pairs [][2]string) ([]float64, error) {
	if r.slots != nil {
		select {
		case r.slots <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		defer func() { <-r.slots }()
	}
	return r.client.Predict(ctx, pairs)
}

// retry bounds the retries of one call: maxRetries extra attempts, and no more than budget seconds
// spent on failed attempts and backoff.
type retry struct {
	maxRetries                         int
	initialBackoff, maxBackoff, budget float64

	sleep  func(context.Context, time.Duration) error
	jitter func() float64
	now    func() time.Time
}

func sleepCtx(ctx context.Context, d time.Duration) error {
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
	var se *cohere.StatusError
	if errors.As(err, &se) {
		return fmt.Sprintf("HTTP %d", se.Code)
	}
	var c llm.PyClasser
	if errors.As(err, &c) {
		return c.PyClass()
	}
	return "Exception"
}

func (r retry) call(ctx context.Context, provider string, f func() ([]float64, error)) ([]float64, error) {
	attempts := r.maxRetries + 1
	left := max(0, r.budget)
	for attempt := 0; ; attempt++ {
		started := r.now()
		scores, err := f()
		if err == nil || ctx.Err() != nil || !cohere.IsTransient(err) {
			return scores, err
		}
		left = max(0, left-r.now().Sub(started).Seconds())
		detail := []rune(err.Error())
		detail = detail[:min(len(detail), 200)]
		if attempt >= attempts-1 {
			slog.Error(fmt.Sprintf("%s call failed after %d attempt(s) (%s): %s", provider, attempts, errorLabel(err), string(detail)))
			return nil, err
		}
		if left <= 0 {
			slog.Error(fmt.Sprintf("%s call failed on attempt %d/%d (%s) and the %.1fs retry budget is exhausted, giving up: %s",
				provider, attempt+1, attempts, errorLabel(err), r.budget, string(detail)))
			return nil, err
		}
		wait := min(min(r.initialBackoff*math.Pow(2, float64(attempt)), r.maxBackoff)*r.jitter(), left)
		left -= wait
		slog.Warn(fmt.Sprintf("%s call failed (attempt %d/%d, %s), retrying in %.2fs (%.1fs of retry budget left): %s",
			provider, attempt+1, attempts, errorLabel(err), wait, left, string(detail)))
		llm.RecordRetriedAttempt(ctx, err, r.now().Sub(started))
		if err := r.sleep(ctx, time.Duration(wait*float64(time.Second))); err != nil {
			return nil, err
		}
	}
}

func newRetry(maxRetries int, initialBackoff, maxBackoff, budget float64) retry {
	return retry{maxRetries: maxRetries, initialBackoff: initialBackoff, maxBackoff: maxBackoff, budget: budget,
		sleep: sleepCtx, jitter: jitter, now: clock.MonoNow}
}
