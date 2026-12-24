package rerank

import (
	"context"
	"errors"
	"fmt"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/present"
	"log/slog"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/decision"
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
type CrossEncoder struct {
	Model Model
	// Decision ranks instead of Model when it is set; Model then ranks what it fails to, or is nil.
	Decision *decision.Model
}

// ForRecall is recall's reranker: the decision model when there is one, else the configured reranker.
func ForRecall(s *config.StaticConfig, enableReranking bool, dm *decision.Model) (*CrossEncoder, error) {
	if dm != nil && !s.RecallDecisionModelFallback {
		return &CrossEncoder{Decision: dm}, nil
	}
	c, err := FromConfig(s, enableReranking)
	if err != nil {
		return nil, err
	}
	c.Decision = dm
	return c, nil
}

// ProviderName is the configured model's provider, a chain's primary.
func (c *CrossEncoder) ProviderName() string {
	if c.Decision != nil {
		return DecisionProvider
	}
	if f, ok := c.Model.(*Failover); ok {
		return f.Members[0].ProviderName()
	}
	return c.Model.ProviderName()
}

// SetRecorder traces every remote model call through rec.
func (c *CrossEncoder) SetRecorder(rec llm.ModelCallRecorder) {
	for _, m := range c.members() {
		m.recorder = rec
		if l, ok := m.Model.(*listwise); ok {
			l.client.Recorder, _ = rec.(decision.Recorder)
		}
	}
}

// initializer is a model that checks its server (tei) or loads its weights (local) at startup.
type initializer interface {
	Initialize(ctx context.Context) error
}

// Initialize is the startup check of the configured reranker. A single model's failure is returned;
// a failed failover member is logged and benched for the cooldown.
func (c *CrossEncoder) Initialize(ctx context.Context) error {
	if c.Model == nil {
		return nil
	}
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
		pairs[i] = [2]string{query, document(c.Retrieval, false, c.Retrieval.OccurredStart)}
	}
	return pairs
}

func document(r *recall.RetrievalResult, bare bool, date *time.Time) string {
	doc := r.Text
	if !bare && r.Context != nil && *r.Context != "" {
		doc = present.TruncateContextForPrompt(*r.Context) + ": " + doc
	}
	if date != nil {
		t := date.UTC()
		readable, _ := pyfmt.Strftime(t, "%B %d, %Y")
		iso, _ := pyfmt.Strftime(t, "%Y-%m-%d")
		doc = "[Date: " + readable + " (" + iso + ")] " + doc
	}
	return doc
}

// Rerank scores candidates (in RRF order) and orders them by score; see scoring.ScoreReranked.
// The provider is the one a failover chain recorded through SetServedProvider, else the model's.
func (c *CrossEncoder) Rerank(ctx context.Context, query string, candidates []*recall.MergedCandidate, o Options) (Result, error) {
	if c.Decision != nil {
		r, err := c.decide(ctx, query, candidates, o)
		if err == nil || c.Model == nil || ctx.Err() != nil {
			return r, err
		}
		slog.Warn(fmt.Sprintf("Reranking: %s failed (%s); ranking with the fallback reranker", DecisionProvider, err))
	}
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
	return Result{Results: scored(candidates, scores, ok && p.PrunesCandidates()), Provider: served}, nil
}

func scored(candidates []*recall.MergedCandidate, scores []*float64, prunes bool) []*recall.ScoredResult {
	results := scoring.ScoreReranked(candidates, scores, prunes)
	if prunes {
		slog.Info(fmt.Sprintf("Reranking: reranker kept %d/%d candidates as relevant", len(results), len(candidates)))
	}
	return results
}
