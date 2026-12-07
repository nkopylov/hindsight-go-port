package recall

import (
	"slices"
	"testing"
)

func TestConnectionBudget(t *testing.T) {
	two, zero := 2, 0
	for _, c := range []struct {
		req        *int
		configured int
		want       int
	}{{nil, 0, 4}, {nil, 7, 7}, {&two, 7, 2}, {&zero, 7, 4}} {
		if got := ConnectionBudget(c.req, c.configured); got != c.want {
			t.Errorf("ConnectionBudget(%v, %d) = %d, want %d", c.req, c.configured, got, c.want)
		}
	}
}

func TestCombineArms(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	res := func(id string, act *float64) *RetrievalResult { return &RetrievalResult{ID: id, Activation: act} }
	byType := map[string]*Arms{
		"world":       {Graph: []*RetrievalResult{res("w1", f(0.5)), res("w2", nil), res("w3", f(0.9))}},
		"observation": {Graph: []*RetrievalResult{res("o1", f(0)), res("o2", f(0.5))}},
	}
	got := CombineArms([]string{"observation", "world", "experience", "observation"}, byType)
	var ids []string
	for _, r := range got.Graph {
		ids = append(ids, r.ID)
	}
	want := []string{"w3", "o2", "w1", "o2", "o1", "w2", "o1"}
	if !slices.Equal(ids, want) {
		t.Errorf("graph order %v, want %v", ids, want)
	}
	if got.Temporal != nil || got.Semantic != nil {
		t.Errorf("empty arms: temporal %v, semantic %v", got.Temporal, got.Semantic)
	}
}
