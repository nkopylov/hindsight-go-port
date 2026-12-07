// Package rerank is recall's cross-encoder stage: a scoring model over (query, document) pairs
// and the ordering of the merged candidates by its scores.
package rerank

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

// Model scores (query, document) pairs.
type Model interface {
	ProviderName() string
	Predict(ctx context.Context, pairs [][2]string) ([]float64, error)
}

// Result is one rerank: the scored candidates, best first, and the provider that scored them.
type Result struct {
	Results  []*recall.ScoredResult
	Provider string
}

// CrossEncoder orders merged candidates by a Model's scores.
type CrossEncoder struct{ Model Model }

// ProviderName is the configured model's provider.
func (c *CrossEncoder) ProviderName() string { return c.Model.ProviderName() }

// Pairs is the (query, document) pair of each candidate: the context and the occurred_start
// date prefix the text.
func Pairs(query string, candidates []*recall.MergedCandidate) [][2]string {
	pairs := make([][2]string, len(candidates))
	for i, c := range candidates {
		r := c.Retrieval
		doc := r.Text
		if r.Context != nil && *r.Context != "" {
			doc = *r.Context + ": " + doc
		}
		if r.OccurredStart != nil {
			t := r.OccurredStart.UTC()
			doc = fmt.Sprintf("[Date: %s %02d, %04d (%04d-%02d-%02d)] %s",
				t.Month().String(), t.Day(), t.Year(), t.Year(), int(t.Month()), t.Day(), doc)
		}
		pairs[i] = [2]string{query, doc}
	}
	return pairs
}

// Rerank scores candidates. Scores outside [0, 1] are normalized by a sigmoid; NaN counts as 0.
func (c *CrossEncoder) Rerank(ctx context.Context, query string, candidates []*recall.MergedCandidate) (Result, error) {
	provider := c.Model.ProviderName()
	if len(candidates) == 0 {
		return Result{Provider: provider}, nil
	}
	scores, err := c.Model.Predict(ctx, Pairs(query, candidates))
	if err != nil {
		return Result{}, err
	}
	normalized := slices.Clone(scores)
	if len(scores) == 0 || pyMin(scores) < 0 || pyMax(scores) > 1 {
		for i, s := range scores {
			normalized[i] = 1 / (1 + math.Exp(-s))
		}
	}
	out := make([]*recall.ScoredResult, 0, min(len(candidates), len(scores)))
	for i := range min(len(candidates), len(scores)) {
		raw, norm := scores[i], normalized[i]
		if math.IsNaN(raw) {
			raw = 0
		}
		if math.IsNaN(norm) {
			norm = 0
		}
		sr := recall.NewScoredResult(candidates[i])
		sr.CrossEncoderScore, sr.CrossEncoderScoreNormalized, sr.Weight = raw, norm, norm
		out = append(out, sr)
	}
	slices.SortStableFunc(out, func(a, b *recall.ScoredResult) int { return cmp.Compare(b.Weight, a.Weight) })
	return Result{Results: out, Provider: provider}, nil
}

// pyMin and pyMax keep the first of equal or unordered (NaN) values, as min() and max() do.
func pyMin(xs []float64) float64 {
	m := xs[0]
	for _, x := range xs[1:] {
		if x < m {
			m = x
		}
	}
	return m
}

func pyMax(xs []float64) float64 {
	m := xs[0]
	for _, x := range xs[1:] {
		if x > m {
			m = x
		}
	}
	return m
}

// RRF is the passthrough model: every pair scores 0.5, so the RRF order stands.
type RRF struct{}

func (RRF) ProviderName() string { return "rrf" }

func (RRF) Predict(_ context.Context, pairs [][2]string) ([]float64, error) {
	out := make([]float64, len(pairs))
	for i := range out {
		out[i] = 0.5
	}
	return out, nil
}

// unloaded stands for a configured provider that was not loaded because reranking was off at
// startup; a bank that turns reranking on gets this error from recall.
type unloaded struct{ name string }

func (u unloaded) ProviderName() string { return u.name }

func (u unloaded) Predict(context.Context, [][2]string) ([]float64, error) {
	return nil, fmt.Errorf("reranker provider '%s' was not loaded: reranking was disabled at startup", u.name)
}

// Providers are the reranker providers the configuration accepts.
var Providers = []string{"local", "tei", "cohere", "zeroentropy", "siliconflow", "nvidia", "typesafe", "hindsight",
	"alibaba", "google", "flashrank", "onnx", "litellm", "litellm-sdk", "rrf", "jina-mlx"}

// FromConfig builds the configured reranker. Only "rrf" runs; any other known provider is
// accepted unloaded while reranking is disabled globally and is a startup error otherwise.
func FromConfig(s *config.StaticConfig, enableReranking bool) (*CrossEncoder, error) {
	p := strings.ToLower(s.RerankerProvider)
	switch {
	case p == "rrf":
		return &CrossEncoder{RRF{}}, nil
	case !slices.Contains(Providers, p):
		quoted := make([]string, len(Providers))
		for i, n := range Providers {
			quoted[i] = "'" + n + "'"
		}
		return nil, fmt.Errorf("Unknown reranker provider: %s. Supported: %s", p, strings.Join(quoted, ", "))
	case enableReranking:
		return nil, fmt.Errorf("reranker provider '%s' is not available in this build; set HINDSIGHT_API_RERANKER_PROVIDER=rrf "+
			"or HINDSIGHT_API_ENABLE_RERANKING=false", p)
	}
	return &CrossEncoder{unloaded{p}}, nil
}
