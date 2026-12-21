package rerank

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/localmodel"
)

// local is the local provider (LocalSTCrossEncoder): a model inside the process, on the CPU, that
// returns raw logits.
type local struct {
	modelName string
	envName   func(suffix string) string
	timeout   time.Duration // for one call; 0 is no limit
	slots     chan struct{}

	mu    sync.Mutex
	model *localmodel.CrossEncoder
}

func (*local) ProviderName() string { return "local" }

// Initialize loads the model once, downloading it if needed.
func (l *local) Initialize(ctx context.Context) error {
	_, err := l.load(ctx)
	return err
}

func (l *local) load(ctx context.Context) (*localmodel.CrossEncoder, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.model != nil {
		return l.model, nil
	}
	slog.Info("Reranker: initializing local provider with model " + l.modelName)
	m, err := localmodel.LoadCrossEncoder(ctx, l.modelName)
	if errors.As(err, new(*localmodel.UnsupportedError)) {
		return nil, &config.UnsupportedError{Msg: fmt.Sprintf("%s=%s: %s; local runs %s and models built like it. "+
			"Serve this model with Text Embeddings Inference and set %s=tei", l.envName("LOCAL_MODEL"), l.modelName, err, localmodel.DefaultCrossEncoder, l.envName("PROVIDER"))}
	}
	if err != nil {
		return nil, fmt.Errorf("local reranker model %s: %w", l.modelName, err)
	}
	l.model = m
	slog.Info(fmt.Sprintf("Reranker: local provider initialized (device: cpu, max_concurrent=%d)", cap(l.slots)))
	return m, nil
}

// Predict scores the pairs. When the time runs out it returns a TimeoutError with the scores so far.
func (l *local) Predict(ctx context.Context, pairs [][2]string) ([]float64, error) {
	m, err := l.load(ctx)
	if err != nil {
		return nil, err
	}
	select {
	case l.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-l.slots }()
	tctx := ctx
	if l.timeout > 0 {
		var cancel context.CancelFunc
		tctx, cancel = context.WithTimeout(ctx, l.timeout)
		defer cancel()
	}
	scores, err := m.Predict(tctx, pairs)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, &TimeoutError{Scores: scores, Timeout: l.timeout, Model: l.modelName}
	}
	out := make([]float64, len(scores))
	for i, s := range scores {
		out[i] = *s
	}
	return out, nil
}
