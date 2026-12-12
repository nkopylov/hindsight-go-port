// Package rerank is recall's cross-encoder stage: a scoring model over (query, document) pairs
// and the ordering of the merged candidates by its scores.
package rerank

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

// Model scores (query, document) pairs.
type Model interface {
	ProviderName() string
	Predict(ctx context.Context, pairs [][2]string) ([]float64, error)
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
		ce := &CrossEncoder{Model: RRF{}, MaxTokensPerCandidate: s.RerankerMaxTokensPerCandidate}
		if ce.MaxTokensPerCandidate != nil {
			enc, err := tokenizer.Get(s.TokenizerEncoding)
			if err != nil {
				return nil, err
			}
			ce.Encoding = enc
		}
		return ce, nil
	case !slices.Contains(Providers, p):
		quoted := make([]string, len(Providers))
		for i, n := range Providers {
			quoted[i] = "'" + n + "'"
		}
		return nil, errors.New("Unknown reranker provider: " + p + ". Supported: " + strings.Join(quoted, ", "))
	case enableReranking:
		return nil, fmt.Errorf("reranker provider '%s' is not available in this build; set HINDSIGHT_API_RERANKER_PROVIDER=rrf "+
			"or HINDSIGHT_API_ENABLE_RERANKING=false", p)
	}
	return &CrossEncoder{Model: unloaded{p}}, nil
}
