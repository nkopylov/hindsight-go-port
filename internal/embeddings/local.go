package embeddings

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/localmodel"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

// LocalBackend is the local provider (LocalSTEmbeddings): a model inside the process, on the CPU.
type LocalBackend struct {
	ModelName string
	model     *localmodel.Embedder
}

// localFromConfig leaves out the asymmetric prefixes: like the original, local does not take them.
func localFromConfig(s *config.StaticConfig) (*Client, error) {
	enc, err := tokenizer.Get(s.TokenizerEncoding)
	if err != nil {
		return nil, err
	}
	return &Client{
		Local:          &LocalBackend{ModelName: cmp.Or(s.EmbeddingsLocalModel, localmodel.DefaultEmbedder)},
		MaxConcurrent:  s.EmbeddingsLocalMaxConcurrent,
		MaxInputTokens: s.EmbeddingsMaxInputTokens,
		Encoding:       enc,
		Clock:          clock.Real{},
	}, nil
}

// Dimension loads the model, downloading it if needed, and returns the length of its vectors.
func (b *LocalBackend) Dimension(ctx context.Context) (int, error) {
	slog.Info("Embeddings: initializing local provider with model " + b.ModelName)
	m, err := localmodel.LoadEmbedder(ctx, b.ModelName)
	if errors.As(err, new(*localmodel.UnsupportedError)) {
		return 0, &config.UnsupportedError{Msg: fmt.Sprintf("HINDSIGHT_API_EMBEDDINGS_LOCAL_MODEL=%s: %s; local runs %s and models built like it. "+
			"Serve this model with Text Embeddings Inference and set HINDSIGHT_API_EMBEDDINGS_PROVIDER=tei", b.ModelName, err, localmodel.DefaultEmbedder)}
	}
	if err != nil {
		return 0, fmt.Errorf("local embeddings model %s: %w", b.ModelName, err)
	}
	b.model = m
	slog.Info(fmt.Sprintf("Embeddings: local provider initialized (dim: %d, device: cpu)", m.Dim))
	return m.Dim, nil
}

// Embed is one forward pass over texts.
func (b *LocalBackend) Embed(ctx context.Context, texts []string) ([][]float64, error) {
	vecs, err := b.model.Embed(ctx, texts)
	if err != nil {
		return nil, err
	}
	out := make([][]float64, len(vecs))
	for i, v := range vecs {
		out[i] = make([]float64, len(v))
		for j, f := range v {
			out[i][j] = float64(f)
		}
	}
	return out, nil
}
