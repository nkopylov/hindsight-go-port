package kbstore

import (
	"math"
	"reflect"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
)

func TestPageScoreFollowsTheRecipe(t *testing.T) {
	image := float64(0.5*0.4) + float64(0.5*0.9)
	for _, c := range []struct {
		primary float64
		roles   map[string][]float64
		want    float64
	}{
		{0.8, nil, 0.8},
		{0.4, map[string][]float64{"band": {0.1, 0.9}}, image},
		{0.4, map[string][]float64{"band": {0.9}, "page_text": {0.3}, "unit": {0.7, 0.5}}, 0.4*image + 0.6*0.7},
		{0.4, map[string][]float64{"window": {0.7}}, 0.7},
		{0.8, map[string][]float64{"window": {0.7}}, 0.8},
	} {
		if got := PageScore(c.primary, c.roles, 0.6); math.Abs(got-c.want) > 1e-12 {
			t.Errorf("PageScore(%v, %v) = %v, want %v", c.primary, c.roles, got, c.want)
		}
	}
}

func TestPagesLeanOnTheirDocument(t *testing.T) {
	scores := WithDocumentPrior([]string{"deck", "deck", "other"}, []float64{0.80, 0.70, 0.72})
	if scores[1] <= scores[2] {
		t.Errorf("a page of the best document must overtake: %v", scores)
	}
	if got := WithDocumentPrior([]string{"img"}, []float64{0.42}); got[0] != 0.42 {
		t.Errorf("a one-passage document keeps its score, got %v", got)
	}
}

func TestKeywordFusion(t *testing.T) {
	yes := []bool{true, true, true}
	if got := FuseKeyword([]float64{0.5, 0.4}, []float64{0, 0}, 0.2, yes[:2]); !reflect.DeepEqual(got, []float64{0.5, 0.4}) {
		t.Errorf("no keyword match: %v", got)
	}
	if f := FuseKeyword([]float64{0.50, 0.49, 0.10}, []float64{0, 1, 0}, 0.2, yes); f[1] <= f[0] || f[0] <= f[2] {
		t.Errorf("a match lifts a slightly weaker passage: %v", f)
	}
	if got := FuseKeyword([]float64{0.6}, []float64{0.3}, 0.2, yes[:1]); got[0] != 1 {
		t.Errorf("one candidate is the best there is: %v", got)
	}
	if f := FuseKeyword([]float64{0.9, 0.9, 0.1}, []float64{0, 1, 0}, 0.2, []bool{false, true, true}); f[0] != 1 || f[1] != 1 {
		t.Errorf("a passage without text scores by meaning alone: %v", f)
	}
}

func TestOverlappingRangesAreReadOnce(t *testing.T) {
	r := func(d string, a, b int) kb.PassageRange { return kb.PassageRange{DocumentID: d, First: a, Last: b} }
	got := mergedRanges([]kb.PassageRange{r("b", 0, 2), r("a", 5, 9), r("a", 0, 4), r("a", 12, 14), r("a", 8, 11)})
	if want := []kb.PassageRange{r("a", 0, 14), r("b", 0, 2)}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	apart := []kb.PassageRange{r("a", 0, 2), r("a", 4, 6)}
	if got := mergedRanges(apart); !reflect.DeepEqual(got, apart) {
		t.Errorf("got %v", got)
	}
}

func TestVectorIndexFollowsTheDimension(t *testing.T) {
	for _, c := range []struct {
		dim             int
		using, distance string
	}{
		{768, "hnsw (embedding vector_cosine_ops)", "(p.embedding <=> $1::vector)"},
		{3072, "hnsw ((embedding::halfvec(3072)) halfvec_cosine_ops)", "(p.embedding::halfvec(3072) <=> $1::halfvec(3072))"},
		{4001, "", "(p.embedding <=> $1::vector)"},
	} {
		if u, d := indexUsing(c.dim), distance(c.dim, "$1", "p"); u != c.using || d != c.distance {
			t.Errorf("%d: %q %q", c.dim, u, d)
		}
	}
}
