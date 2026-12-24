package rerank

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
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

	traced    bool
	modelName string
	// retry is nil for a model that retries by itself (tei) or never (local, rrf).
	retry    *remote.Retry
	recorder llm.ModelCallRecorder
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
	predict := func(ctx context.Context) ([]float64, error) {
		if m.retry == nil {
			return m.Model.Predict(ctx, pairs)
		}
		return remote.Do(ctx, *m.retry, m.retry.Budget(), m.ProviderName(), func() ([]float64, error) { return m.Model.Predict(ctx, pairs) })
	}
	if !m.traced {
		return predict(ctx)
	}
	return llm.TraceModelCall(ctx, m.recorder, llm.ModelOwner{Provider: m.ProviderName(), Model: m.modelName}, traceScope,
		len(pairs), traceInput(pairs, docs), predict, traceOutput)
}

// PrunesCandidates implements Pruner for the model behind the member.
func (m *Member) PrunesCandidates() bool {
	p, ok := m.Model.(Pruner)
	return ok && p.PrunesCandidates()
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

// hostedModel is a reranking API reached over HTTP; slots, when set, caps the requests in flight.
type hostedModel struct {
	name   string
	client *cohere.Client
	slots  chan struct{}
}

func (r *hostedModel) ProviderName() string { return r.name }

func (r *hostedModel) Predict(ctx context.Context, pairs [][2]string) ([]float64, error) {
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
