package rerank

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/decision"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

// DecisionProvider names the decision model as the reranker that served a recall.
const DecisionProvider = "decision_model"

const (
	typesafeModel         = "jev-latest"
	typesafeURL           = "https://api.typesafe.ai"
	typesafeMaxConcurrent = 24
	typesafeMaxTokens     = 26_000
)

// Options are what one recall asks of a decision model; any other reranker only orders.
type Options struct {
	// Now is when the question is asked.
	Now time.Time
	// Prune drops the candidates judged no help, Dedup those repeating a better one.
	Prune, Dedup bool
	// Embeddings reads the candidates' stored embeddings, nil when there are none; Dedup compares only alike ones.
	Embeddings func(ctx context.Context, ids []string) map[string][]float32
}

func (c *CrossEncoder) decide(ctx context.Context, query string, candidates []*recall.MergedCandidate, o Options) (Result, error) {
	out := Result{Results: []*recall.ScoredResult{}, Provider: DecisionProvider}
	if len(candidates) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	docs, ro := decisionInput(candidates, o)
	if o.Dedup && o.Embeddings != nil {
		ro.Vectors = o.read(ctx, candidates)
	}
	values, err := c.Decision.RankRecall(ctx, query, docs, ro)
	if err != nil {
		return Result{}, err
	}
	scores := make([]*float64, len(values))
	for i := range values {
		scores[i] = &values[i]
	}
	out.Results = scored(candidates, scores, o.Prune || o.Dedup)
	return out, nil
}

// decisionInput is the document of each candidate, with what all of them share told once instead of on each.
func decisionInput(candidates []*recall.MergedCandidate, o Options) ([]string, decision.RecallOptions) {
	ro := decision.RecallOptions{Prune: o.Prune, Dedup: o.Dedup, Kinds: make([]string, len(candidates))}
	contexts := map[string]bool{}
	pooled := ""
	for i, c := range candidates {
		ro.Kinds[i] = c.Retrieval.FactType
		if s := deref(c.Retrieval.Context); s != "" {
			contexts[s], pooled = true, s
		}
	}
	day, _ := pyfmt.Strftime(o.Now.UTC(), "%Y-%m-%d")
	ro.SharedContext = "Current date: " + day
	if len(contexts) == 1 {
		ro.SharedContext += "\n\n" + pooled
	}
	docs := make([]string, len(candidates))
	for i, c := range candidates {
		docs[i] = document(c.Retrieval, len(contexts) == 1, cmp.Or(c.Retrieval.OccurredStart, c.Retrieval.MentionedAt))
	}
	return docs, ro
}

// read starts reading the stored embeddings and returns the wait for them.
func (o Options) read(ctx context.Context, candidates []*recall.MergedCandidate) func() [][]float32 {
	ids := make([]string, len(candidates))
	for i, c := range candidates {
		ids[i] = c.Retrieval.ID
	}
	read := make(chan map[string][]float32, 1)
	go func() { read <- o.Embeddings(ctx, ids) }()
	return func() [][]float32 {
		byID := <-read
		if byID == nil {
			return nil
		}
		l := make([][]float32, len(ids))
		for i, id := range ids {
			l[i] = byID[id]
		}
		return l
	}
}

// listwise is the deprecated provider typesafe: a decision model ranks each query's documents by one question.
type listwise struct {
	client *decision.Model
	prune  bool
	logged sync.Once
}

func newListwise(s *config.StaticConfig, c config.RerankMember) (*listwise, error) {
	slog.Warn("Reranker provider 'typesafe' is deprecated and will be removed in a future release. " +
		"Set up the shared decision model instead (HINDSIGHT_API_DECISION_MODEL_PROVIDER=typesafe " +
		"and HINDSIGHT_API_DECISION_MODEL_API_KEY): recall then ranks with it in place of the reranker.")
	if deref(c.TypesafeAPIKey) == "" {
		return nil, fmt.Errorf("%s is required when %s is 'typesafe'", c.EnvName("TYPESAFE_API_KEY"), c.EnvName("PROVIDER"))
	}
	m, err := decision.New(s, &config.DecisionModel{Provider: "typesafe", APIKey: *c.TypesafeAPIKey, Model: cmp.Or(c.TypesafeModel, typesafeModel),
		BaseURL: cmp.Or(c.TypesafeBaseURL, typesafeURL), Timeout: c.TypesafeTimeout, MaxConcurrent: cmp.Or(c.TypesafeMaxConcurrent, typesafeMaxConcurrent),
		MaxRequestTokens: new(typesafeMaxTokens)})
	if err != nil {
		return nil, err
	}
	return &listwise{client: m.WithoutRetries(), prune: c.TypesafePruneCandidates}, nil
}

func (l *listwise) ProviderName() string   { return "typesafe" }
func (l *listwise) PrunesCandidates() bool { return l.prune }

func (l *listwise) Initialize(context.Context) error {
	flag := "False"
	if l.prune {
		flag = "True"
	}
	l.logged.Do(func() {
		slog.Info(fmt.Sprintf("Reranker: initializing TypeSafe provider at %s with model %s (prune_candidates=%s)", l.client.BaseURL, l.client.Name, flag))
	})
	return nil
}

func (l *listwise) Predict(ctx context.Context, pairs [][2]string) ([]float64, error) {
	byQuery := map[string][]int{}
	for i, p := range pairs {
		byQuery[p[0]] = append(byQuery[p[0]], i)
	}
	scores := make([]float64, len(pairs))
	g, ctx := errgroup.WithContext(ctx)
	for query, indices := range byQuery {
		g.Go(func() error {
			docs := make([]string, len(indices))
			for i, at := range indices {
				docs[i] = pairs[at][1]
			}
			ranked, err := l.client.Rank(ctx, query, docs, decision.RankOptions{Prune: l.prune})
			for i, s := range ranked {
				scores[indices[i]] = s
			}
			return err
		})
	}
	return scores, g.Wait()
}
