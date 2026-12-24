package rerank

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

type fixed []float64

func (fixed) ProviderName() string { return "fixed" }

func (f fixed) Predict(context.Context, [][2]string) ([]float64, error) { return f, nil }

func candidates(n int) []*recall.MergedCandidate {
	out := make([]*recall.MergedCandidate, n)
	for i := range out {
		out[i] = &recall.MergedCandidate{Retrieval: &recall.RetrievalResult{ID: string(rune('a' + i)), Text: "t"}}
	}
	return out
}

func TestPortedRRFPassthroughKeepsOrder(t *testing.T) {
	r, err := (&CrossEncoder{Model: RRF{}}).Rerank(context.Background(), "q", candidates(3), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Provider != "rrf" || r.Results[0].ID() != "a" || r.Results[2].ID() != "c" || r.Results[1].Weight != 0.5 {
		t.Errorf("rrf: %+v", r)
	}
}

func TestPortedRerankNormalizesOutOfRangeScores(t *testing.T) {
	r, err := (&CrossEncoder{Model: fixed{-1, 3, math.NaN()}}).Rerank(context.Background(), "q", candidates(3), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Results[0].ID() != "b" || math.Abs(r.Results[0].Weight-1/(1+math.Exp(-3))) > 1e-15 {
		t.Errorf("sigmoid order: %s %v", r.Results[0].ID(), r.Results[0].Weight)
	}
	for _, sr := range r.Results {
		if sr.ID() == "c" && (sr.CrossEncoderScore != 0 || sr.Weight != 0) {
			t.Errorf("NaN not zeroed: %+v", sr)
		}
	}
}

func TestPortedPairs(t *testing.T) {
	ctx := "chat"
	at := time.Date(2023, 5, 8, 13, 0, 0, 0, time.UTC)
	c := &recall.MergedCandidate{Retrieval: &recall.RetrievalResult{Text: "hi", Context: &ctx, OccurredStart: &at}}
	if got := Pairs("q", []*recall.MergedCandidate{c})[0][1]; got != "[Date: May 08, 2023 (2023-05-08)] chat: hi" {
		t.Errorf("pair %q", got)
	}
}

// Port of test_decision_reranker.py test_a_huge_per_memory_context_does_not_push_the_memory_out
// (0bf8178a2): each memory keeps its cut context, then its own text whole.
func TestPortedPairsCapContext(t *testing.T) {
	huge := strings.Repeat("transcript line\n", 2500)
	a, b := "a "+huge, "b "+huge
	pairs := Pairs("q", []*recall.MergedCandidate{
		{Retrieval: &recall.RetrievalResult{Text: "THE MEMORY A", Context: &a}},
		{Retrieval: &recall.RetrievalResult{Text: "THE MEMORY B", Context: &b}},
	})
	for i, want := range []struct{ start, end string }{{"a transcript", "...: THE MEMORY A"}, {"b transcript", "...: THE MEMORY B"}} {
		doc := pairs[i][1]
		if !strings.HasPrefix(doc, want.start) || !strings.HasSuffix(doc, want.end) || len(doc) >= 300 {
			t.Errorf("pair %d: %d bytes, %q...%q", i, len(doc), doc[:20], doc[len(doc)-20:])
		}
	}
}
