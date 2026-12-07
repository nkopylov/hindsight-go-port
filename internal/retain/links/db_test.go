package links

import (
	"slices"
	"testing"
)

// Orders measured with .venv-ref/bin/python under PYTHONHASHSEED=0: list(set(types)).
func TestFactTypeSetOrder(t *testing.T) {
	cases := []struct{ in, want []string }{
		{[]string{"world"}, []string{"world"}},
		{[]string{"world", "experience"}, []string{"experience", "world"}},
		{[]string{"experience", "world", "world"}, []string{"experience", "world"}},
		{[]string{"observation", "world"}, []string{"world", "observation"}},
		{[]string{"observation", "experience"}, []string{"experience", "observation"}},
		{[]string{"world", "experience", "observation"}, []string{"experience", "world", "observation"}},
		{[]string{"world", "observation", "experience"}, []string{"experience", "world", "observation"}},
		{[]string{"experience", "world", "observation"}, []string{"experience", "world", "observation"}},
		{[]string{"experience", "observation", "world"}, []string{"world", "experience", "observation"}},
		{[]string{"observation", "world", "experience"}, []string{"world", "experience", "observation"}},
		{[]string{"observation", "experience", "world"}, []string{"world", "experience", "observation"}},
		{nil, nil},
	}
	for _, c := range cases {
		if got := factTypeSetOrder(c.in); !slices.Equal(got, c.want) {
			t.Errorf("factTypeSetOrder(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestANNTuning(t *testing.T) {
	all := ANNTuning("pgvector", true, nil)
	if want := [][2]string{{"hnsw.ef_search", "60"}, {"hnsw.iterative_scan", "off"}}; !slices.Equal(all, want) {
		t.Errorf("pgvector, iterative: %v, want %v", all, want)
	}
	if got := ANNTuning("pgvector", false, nil); !slices.Equal(got, [][2]string{{"hnsw.ef_search", "60"}}) {
		t.Errorf("pgvector, no iterative: %v", got)
	}
	rejected := func(n string) bool { return n == "hnsw.iterative_scan" }
	if got := ANNTuning("pgvector", true, rejected); !slices.Equal(got, [][2]string{{"hnsw.ef_search", "60"}}) {
		t.Errorf("pgvector, iterative rejected: %v", got)
	}
	for _, ext := range []string{"vchord", "pgvectorscale", "scann"} {
		if got := ANNTuning(ext, true, nil); len(got) != 0 {
			t.Errorf("%s: %v, want none", ext, got)
		}
	}
}
