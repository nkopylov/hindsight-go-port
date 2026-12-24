package rerank

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/decision"
)

func decisionModel(t *testing.T, status int, body string) *decision.Model {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	m, err := decision.New(&config.StaticConfig{TokenizerEncoding: "o200k_base"}, &config.DecisionModel{Provider: "typesafe", Model: "jev", BaseURL: srv.URL, Timeout: 5, MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestDecisionModelReplacesTheReranker(t *testing.T) {
	good := `{"answers":{"m0":{"noul":0.1},"m1":{"noul":0.9},"m2":{"noul":0.5}}}`
	for name, c := range map[string]struct {
		status   int
		fallback Model
		o        Options
		served   string
		order    string
		fails    bool
	}{
		"ranked":                 {status: 200, served: DecisionProvider, order: "b c a"},
		"pruned":                 {status: 200, o: Options{Prune: true}, served: DecisionProvider, order: "b c"},
		"failed":                 {status: 400, fails: true},
		"failed with a fallback": {status: 400, fallback: RRF{}, served: "rrf", order: "a b c"},
	} {
		t.Run(name, func(t *testing.T) {
			ce := &CrossEncoder{Model: c.fallback, Decision: decisionModel(t, c.status, good)}
			if err := ce.Initialize(t.Context()); err != nil || ce.ProviderName() != DecisionProvider {
				t.Fatalf("%v, provider %s", err, ce.ProviderName())
			}
			r, err := ce.Rerank(context.Background(), "q", candidates(3), c.o)
			var ids []string
			for _, sr := range r.Results {
				ids = append(ids, sr.ID())
			}
			if (err != nil) != c.fails || r.Provider != c.served || strings.Join(ids, " ") != c.order {
				t.Errorf("%v from %s, %v", ids, r.Provider, err)
			}
		})
	}
}

func TestTypesafeNeedsAKey(t *testing.T) {
	_, err := FromConfig(&config.StaticConfig{RerankerProvider: "typesafe", TokenizerEncoding: "o200k_base"}, true)
	if err == nil || err.Error() != "HINDSIGHT_API_RERANKER_TYPESAFE_API_KEY is required when HINDSIGHT_API_RERANKER_PROVIDER is 'typesafe'" {
		t.Errorf("got %v", err)
	}
}
