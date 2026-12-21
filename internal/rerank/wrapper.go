package rerank

import (
	"context"
	"errors"
	"fmt"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/present"
	"log/slog"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/scoring"
)

// Result is one rerank: the scored candidates, best first, and the provider that scored them.
type Result struct {
	Results  []*recall.ScoredResult
	Provider string
}

// Pruner is a Model whose score of exactly 0.0 is a verdict to drop the candidate.
type Pruner interface{ PrunesCandidates() bool }

// TimeoutError is a Model that ran out of time: Scores[i] is nil for each pair it did not score.
type TimeoutError struct {
	Scores  []*float64
	Timeout time.Duration
	Model   string
}

func (e *TimeoutError) PyClass() string { return "RerankTimeoutError" }

func (e *TimeoutError) Error() string {
	scored := 0
	for _, s := range e.Scores {
		if s != nil {
			scored++
		}
	}
	return fmt.Sprintf("Reranker '%s' exhausted its %gs budget after scoring %d/%d candidates", e.Model, e.Timeout.Seconds(), scored, len(e.Scores))
}

type servedKey struct{}

// SetServedProvider records which provider produced the scores of the Predict call running in ctx;
// a failover chain calls it with the member that answered.
func SetServedProvider(ctx context.Context, name string) {
	if p, ok := ctx.Value(servedKey{}).(*string); ok {
		*p = name
	}
}

// CrossEncoder orders merged candidates by a Model's scores.
type CrossEncoder struct{ Model Model }

// ProviderName is the configured model's provider, a chain's primary.
func (c *CrossEncoder) ProviderName() string {
	if f, ok := c.Model.(*Failover); ok {
		return f.Members[0].ProviderName()
	}
	return c.Model.ProviderName()
}

// SetRecorder traces every remote model call through rec.
func (c *CrossEncoder) SetRecorder(rec llm.ModelCallRecorder) {
	for _, m := range c.members() {
		m.recorder = rec
	}
}

// initializer is a model that checks its server (tei) or loads its weights (local) at startup.
type initializer interface {
	Initialize(ctx context.Context) error
}

// Initialize is the startup check of the configured reranker. A single model's failure is returned;
// a failed failover member is logged and benched for the cooldown.
func (c *CrossEncoder) Initialize(ctx context.Context) error {
	f, ok := c.Model.(*Failover)
	if !ok {
		return initMember(ctx, c.Model)
	}
	errs := make([]error, len(f.Members))
	var wg sync.WaitGroup
	for i, m := range f.Members {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = initMember(ctx, m)
		}()
	}
	wg.Wait()
	ready := false
	for i, err := range errs {
		if err == nil {
			ready = true
			continue
		}
		f.mu.Lock()
		f.until[i] = f.now().Add(cooldown)
		f.mu.Unlock()
		slog.Warn(fmt.Sprintf("Reranker member %d (%s) failed to initialize: %s; it will be retried on use after %.0fs",
			i, f.Members[i].ProviderName(), err, cooldown.Seconds()))
	}
	if !ready {
		slog.Error("Reranker: no member of the failover chain initialized; recall will retry them per request")
	}
	return nil
}

func (c *CrossEncoder) members() []*Member {
	models := []Model{c.Model}
	if f, ok := c.Model.(*Failover); ok {
		models = f.Members
	}
	var out []*Member
	for _, m := range models {
		if mm, ok := m.(*Member); ok {
			out = append(out, mm)
		}
	}
	return out
}

// Pairs is the (query, document) pair of each candidate: the capped context and then the occurred_start
// date prefix the text. Stored times are UTC, as the database driver returns them.
func Pairs(query string, candidates []*recall.MergedCandidate) [][2]string {
	pairs := make([][2]string, len(candidates))
	for i, c := range candidates {
		r := c.Retrieval
		doc := r.Text
		if r.Context != nil && *r.Context != "" {
			doc = present.TruncateContextForPrompt(*r.Context) + ": " + doc
		}
		if r.OccurredStart != nil {
			t := r.OccurredStart.UTC()
			readable, _ := pyfmt.Strftime(t, "%B %d, %Y")
			iso, _ := pyfmt.Strftime(t, "%Y-%m-%d")
			doc = "[Date: " + readable + " (" + iso + ")] " + doc
		}
		pairs[i] = [2]string{query, doc}
	}
	return pairs
}

// Rerank scores candidates (in RRF order) and orders them by score; see scoring.ScoreReranked.
// The provider is the one a failover chain recorded through SetServedProvider, else the model's.
func (c *CrossEncoder) Rerank(ctx context.Context, query string, candidates []*recall.MergedCandidate) (Result, error) {
	if len(candidates) == 0 {
		return Result{Results: []*recall.ScoredResult{}, Provider: c.Model.ProviderName()}, nil
	}
	pairs := Pairs(query, candidates)
	var served string
	raw, err := c.Model.Predict(context.WithValue(ctx, servedKey{}, &served), pairs)
	var scores []*float64
	var te *TimeoutError
	switch {
	case errors.As(err, &te):
		scores = te.Scores
	case err != nil:
		return Result{}, err
	default:
		scores = make([]*float64, len(raw))
		for i := range raw {
			scores[i] = &raw[i]
		}
	}
	if served == "" {
		served = c.Model.ProviderName()
	}
	p, ok := c.Model.(Pruner)
	return Result{Results: scoring.ScoreReranked(candidates, scores, ok && p.PrunesCandidates()), Provider: served}, nil
}
