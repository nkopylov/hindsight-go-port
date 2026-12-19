package recall

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

func unit(id, text string, tagList ...string) *RetrievalResult {
	return &RetrievalResult{ID: id, Text: text, FactType: "world", Tags: tagList}
}

func ids(rs []*RetrievalResult) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.ID
	}
	return out
}

func TestOrderSeedIDs(t *testing.T) {
	ts := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	later := &RetrievalResult{ID: "e", Text: "b", FactType: "world", OccurredStart: &ts}
	seeds := []*RetrievalResult{unit("d", "c"), unit("a", "b", "z"), unit("d", "a"), later, unit("c", "b"), unit("b", "b", "y")}
	got := OrderSeedIDs(seeds)
	want := []string{"c", "b", "a", "e", "d"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestCompareTieKeyChunkBeforeID(t *testing.T) {
	c0, c1 := "s_0", "s_1"
	a := &RetrievalResult{ID: "a", Text: "same", FactType: "world", ChunkID: &c1}
	b := &RetrievalResult{ID: "b", Text: "same", FactType: "world", ChunkID: &c0}
	none := &RetrievalResult{ID: "c", Text: "same", FactType: "world"}
	if CompareTieKey(b, a) >= 0 || CompareTieKey(none, b) >= 0 {
		t.Fatal("chunk id does not decide before id")
	}
}

func TestMergeGraph(t *testing.T) {
	a, b, c, d := unit("4", "alpha"), unit("3", "beta", "x"), unit("2", "gamma"), unit("1", "delta", "x")
	e := Expansion{
		Entity:   []ExpansionRow{{a, 1}, {b, 1}},
		Semantic: []ExpansionRow{{c, 0.2}, {c, 0.7}, {d, math.Tanh(0.5)}, {a, 0.1}},
		Causal:   []ExpansionRow{{c, 0.3}, {c, 0.1}},
	}
	got, err := MergeGraph(e, 10, Filter{TagsMatch: tags.Any})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"2", "4", "3", "1"}; !slices.Equal(ids(got), want) {
		t.Fatalf("order %v, want %v", ids(got), want)
	}
	wantAct := []float64{0.7 + 0.3, math.Tanh(0.5) + 0.1, math.Tanh(0.5), math.Tanh(0.5)}
	for i, r := range got {
		if *r.Activation != wantAct[i] {
			t.Errorf("%s activation %v, want %v", r.ID, *r.Activation, wantAct[i])
		}
	}
	if a.Activation != nil {
		t.Error("the merge changed an input row")
	}

	got, _ = MergeGraph(e, 2, Filter{Tags: []string{"x"}, TagsMatch: tags.AnyStrict})
	if want := []string{}; !slices.Equal(ids(got), want) {
		t.Fatalf("budget before the tag filter: %v", ids(got))
	}
	got, _ = MergeGraph(e, -1, Filter{TagsMatch: tags.Any})
	if want := []string{"2", "4", "3"}; !slices.Equal(ids(got), want) {
		t.Fatalf("negative budget: %v", ids(got))
	}
	if _, err := MergeGraph(Expansion{}, 5, Filter{Tags: []string{"x"}, TagsMatch: "bogus"}); err == nil {
		t.Fatal("unknown tags_match: no error")
	}
}
