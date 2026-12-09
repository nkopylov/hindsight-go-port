package budget

import (
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var ported int

func countWords(s string) int { return len(strings.Fields(s)) }

type kv struct{ id, text string }

func sel(pairs []kv, maxTokens int) FactSelection {
	ids := make([]string, len(pairs))
	m := map[string]string{}
	for i, p := range pairs {
		ids[i], m[p.id] = p.id, p.text
	}
	return SelectFactsWithinBudget(ids, m, maxTokens, countWords)
}

func check(t *testing.T, got FactSelection, ids []string, total int, truncated bool) {
	t.Helper()
	ported++
	if !slices.Equal(got.IDs, ids) || (total >= 0 && got.TotalTokens != total) || got.Truncated != truncated {
		t.Errorf("got %+v, want ids %v total %d truncated %v", got, ids, total, truncated)
	}
}

// test_fact_budget_selection.py
func TestPortedFactBudget(t *testing.T) {
	check(t, sel([]kv{{"rank-1", "one two"}, {"rank-2", "three four"}, {"rank-3", "five six"}}, 4), []string{"rank-1", "rank-2"}, 4, true)
	check(t, sel([]kv{{"f1", "a b c"}, {"f2", "d e f"}}, 100), []string{"f1", "f2"}, 6, false)
	check(t, sel([]kv{{"long", "a b c d e f g h"}, {"short-1", "i j"}, {"short-2", "k l"}}, 5), []string{"short-1", "short-2"}, 4, true)
	check(t, SelectFactsWithinBudget([]string{"present", "absent"}, map[string]string{"present": "a b"}, 100, countWords),
		[]string{"present"}, 2, false)
	check(t, sel(nil, 100), []string{}, 0, false)
	check(t, sel([]kv{{"rank-1", "a b c d e"}, {"rank-2", "f g h i j"}}, 2), []string{"rank-1"}, 5, true)
	check(t, sel([]kv{{"rank-1", "a b c d e"}}, 2), []string{"rank-1"}, 5, true)
	check(t, SelectFactsWithinBudget([]string{"absent", "rank-1", "rank-2"}, map[string]string{"rank-1": "a b c", "rank-2": "d e f"},
		1, countWords), []string{"rank-1"}, 3, true)
	check(t, sel([]kv{{"rank-1", "a b c"}}, 0), []string{}, 0, true)
	check(t, sel([]kv{{"rank-1", "a b c"}}, -1), []string{}, -1, true)
}

func fixedConfig(function string) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("recall_budget_function", function)
	m.Set("recall_budget_fixed_low", int64(100))
	m.Set("recall_budget_fixed_mid", int64(300))
	m.Set("recall_budget_fixed_high", int64(1000))
	m.Set("recall_budget_adaptive_low", 0.025)
	m.Set("recall_budget_adaptive_mid", 0.075)
	m.Set("recall_budget_adaptive_high", 0.25)
	m.Set("recall_budget_min", int64(20))
	m.Set("recall_budget_max", int64(2000))
	return m
}

func resolveEq(t *testing.T, cfg *pyjson.OrderedMap, budget string, maxTokens, want int) {
	t.Helper()
	got, err := ResolveThinkingBudget(cfg, budget, maxTokens)
	if err != nil || got != want {
		t.Errorf("ResolveThinkingBudget(%s, %d) = %d, %v; want %d", budget, maxTokens, got, err, want)
	}
}

// test_recall_budget_config.py, the _resolve_thinking_budget classes (the config and validation
// classes are ported in internal/configresolver).
func TestPortedResolveThinkingBudget(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"fixed/low_mid_high_match_fixed_values", func(t *testing.T) {
			c := fixedConfig("fixed")
			resolveEq(t, c, Low, 4096, 100)
			resolveEq(t, c, Mid, 4096, 300)
			resolveEq(t, c, High, 4096, 1000)
		}},
		{"fixed/none_budget_defaults_to_mid", func(t *testing.T) { resolveEq(t, fixedConfig("fixed"), "", 4096, 300) }},
		{"fixed/max_tokens_does_not_affect_fixed_function", func(t *testing.T) {
			resolveEq(t, fixedConfig("fixed"), Mid, 1, 300)
			resolveEq(t, fixedConfig("fixed"), Mid, 1_000_000, 300)
		}},
		{"fixed/per_bank_overrides_take_effect", func(t *testing.T) {
			c := fixedConfig("fixed")
			c.Set("recall_budget_fixed_mid", int64(42))
			resolveEq(t, c, Mid, 4096, 42)
		}},
		{"adaptive/scales_with_max_tokens", func(t *testing.T) {
			resolveEq(t, fixedConfig("adaptive"), Mid, 4096, 307)
			resolveEq(t, fixedConfig("adaptive"), Mid, 8192, 614)
		}},
		{"adaptive/clamps_to_floor_when_max_tokens_tiny", func(t *testing.T) { resolveEq(t, fixedConfig("adaptive"), Low, 100, 20) }},
		{"adaptive/clamps_to_ceiling_when_max_tokens_huge", func(t *testing.T) {
			resolveEq(t, fixedConfig("adaptive"), High, 100_000, 2000)
		}},
		{"adaptive/none_budget_defaults_to_mid", func(t *testing.T) { resolveEq(t, fixedConfig("adaptive"), "", 4096, 307) }},
		{"adaptive/custom_clamps_per_bank", func(t *testing.T) {
			c := fixedConfig("adaptive")
			c.Set("recall_budget_min", int64(500))
			c.Set("recall_budget_max", int64(600))
			resolveEq(t, c, Mid, 4096, 500)
			resolveEq(t, c, High, 4096, 600)
		}},
		{"fallbacks/empty_config_uses_legacy_defaults", func(t *testing.T) {
			resolveEq(t, pyjson.NewOrderedMap(), Low, 4096, 100)
			resolveEq(t, pyjson.NewOrderedMap(), Mid, 4096, 300)
			resolveEq(t, pyjson.NewOrderedMap(), High, 4096, 1000)
		}},
		{"fallbacks/unknown_function_falls_back_to_fixed", func(t *testing.T) {
			c := pyjson.NewOrderedMap()
			c.Set("recall_budget_function", "garbage")
			resolveEq(t, c, Mid, 4096, 300)
		}},
	}
	for _, c := range cases {
		ported++
		t.Run(c.name, c.run)
	}
}

func TestPortedCount(t *testing.T) {
	ported = 0
	t.Run("", TestPortedFactBudget)
	t.Run("", TestPortedResolveThinkingBudget)
	if ported < 21 {
		t.Errorf("%d ported cases, want at least 21", ported)
	}
	t.Logf("%d ported cases", ported)
}
