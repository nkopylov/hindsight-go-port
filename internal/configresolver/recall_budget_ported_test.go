package configresolver

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var recallBudgetFields = []string{"recall_budget_function", "recall_budget_fixed_low", "recall_budget_fixed_mid",
	"recall_budget_fixed_high", "recall_budget_adaptive_low", "recall_budget_adaptive_mid", "recall_budget_adaptive_high",
	"recall_budget_min", "recall_budget_max"}

func updates(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func mustPass(t *testing.T, m *pyjson.OrderedMap) {
	t.Helper()
	if err := validateRecallBudgetUpdates(m); err != nil {
		t.Errorf("%v: %v", m.Keys(), err)
	}
}

func mustFail(t *testing.T, key string, v any) {
	t.Helper()
	err := validateRecallBudgetUpdates(updates(key, v))
	if err == nil || !strings.Contains(err.Error(), key) {
		t.Errorf("%s=%v: got %v, want a ValueError naming the key", key, v, err)
	}
}

func parseEnv(t *testing.T, env ...string) *config.Config {
	t.Helper()
	c, err := config.Parse(env)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestPortedRecallBudgetConfig ports the config and validation classes of
// test_recall_budget_config.py (the resolver classes are in internal/recall/budget).
func TestPortedRecallBudgetConfig(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"fields_exist_on_dataclass", func(t *testing.T) {
			have := map[string]bool{}
			bt := reflect.TypeOf(config.BankConfig{})
			for i := range bt.NumField() {
				have[bt.Field(i).Tag.Get("py")] = true
			}
			for _, f := range recallBudgetFields {
				if !have[f] {
					t.Errorf("missing config field %s", f)
				}
			}
		}},
		{"fields_are_configurable", func(t *testing.T) {
			for _, f := range recallBudgetFields {
				if !configurable[f] {
					t.Errorf("%s is not configurable", f)
				}
			}
		}},
		{"default_function_is_fixed_for_backwards_compat", func(t *testing.T) {
			if got := parseEnv(t).Bank.RecallBudgetFunction; got != "fixed" {
				t.Error(got)
			}
			for _, f := range []string{"fixed", "adaptive"} {
				if c := parseEnv(t, "HINDSIGHT_API_RECALL_BUDGET_FUNCTION="+f); c.Bank.RecallBudgetFunction != f {
					t.Errorf("%s not accepted", f)
				}
			}
		}},
		{"default_fixed_values_match_legacy_hardcoded_mapping", func(t *testing.T) {
			b := parseEnv(t).Bank
			if b.RecallBudgetFixedLow != 100 || b.RecallBudgetFixedMid != 300 || b.RecallBudgetFixedHigh != 1000 {
				t.Error(b.RecallBudgetFixedLow, b.RecallBudgetFixedMid, b.RecallBudgetFixedHigh)
			}
		}},
		{"default_adaptive_clamps_are_sane", func(t *testing.T) {
			b := parseEnv(t).Bank
			if b.RecallBudgetMin < 1 || b.RecallBudgetMax <= b.RecallBudgetMin {
				t.Error(b.RecallBudgetMin, b.RecallBudgetMax)
			}
		}},
		{"env_var_constants", func(t *testing.T) {
			b := parseEnv(t, "HINDSIGHT_API_RECALL_BUDGET_FIXED_LOW=11", "HINDSIGHT_API_RECALL_BUDGET_FIXED_MID=12",
				"HINDSIGHT_API_RECALL_BUDGET_FIXED_HIGH=13", "HINDSIGHT_API_RECALL_BUDGET_ADAPTIVE_LOW=0.5",
				"HINDSIGHT_API_RECALL_BUDGET_ADAPTIVE_MID=0.6", "HINDSIGHT_API_RECALL_BUDGET_MIN=7",
				"HINDSIGHT_API_RECALL_BUDGET_MAX=70").Bank
			if b.RecallBudgetFixedLow != 11 || b.RecallBudgetFixedMid != 12 || b.RecallBudgetFixedHigh != 13 ||
				b.RecallBudgetAdaptiveLow != 0.5 || b.RecallBudgetAdaptiveMid != 0.6 || b.RecallBudgetMin != 7 ||
				b.RecallBudgetMax != 70 {
				t.Errorf("%+v", b)
			}
		}},
		{"from_env_reads_overrides", func(t *testing.T) {
			b := parseEnv(t, "HINDSIGHT_API_RECALL_BUDGET_FUNCTION=adaptive", "HINDSIGHT_API_RECALL_BUDGET_FIXED_MID=777",
				"HINDSIGHT_API_RECALL_BUDGET_ADAPTIVE_MID=0.5", "HINDSIGHT_API_RECALL_BUDGET_MIN=5",
				"HINDSIGHT_API_RECALL_BUDGET_MAX=9999").Bank
			if b.RecallBudgetFunction != "adaptive" || b.RecallBudgetFixedMid != 777 || b.RecallBudgetAdaptiveMid != 0.5 ||
				b.RecallBudgetMin != 5 || b.RecallBudgetMax != 9999 {
				t.Errorf("%+v", b)
			}
		}},
		{"from_env_invalid_function_falls_back_to_default", func(t *testing.T) {
			if got := parseEnv(t, "HINDSIGHT_API_RECALL_BUDGET_FUNCTION=garbage").Bank.RecallBudgetFunction; got != "fixed" {
				t.Error(got)
			}
		}},
		{"no_op_passes", func(t *testing.T) {
			mustPass(t, updates())
			mustPass(t, updates("unrelated_field", int64(123)))
		}},
		{"valid_function_values", func(t *testing.T) {
			mustPass(t, updates("recall_budget_function", "fixed"))
			mustPass(t, updates("recall_budget_function", "adaptive"))
		}},
		{"invalid_function_raises", func(t *testing.T) {
			mustFail(t, "recall_budget_function", "wrong")
			mustFail(t, "recall_budget_function", int64(123))
		}},
		{"fixed_must_be_positive_integer", func(t *testing.T) {
			for _, k := range recallBudgetFixedKeys {
				mustPass(t, updates(k, int64(1)))
				mustPass(t, updates(k, int64(100_000)))
				for _, v := range []any{int64(0), int64(-5), 1.5, true} {
					mustFail(t, k, v)
				}
			}
		}},
		{"adaptive_must_be_positive_number", func(t *testing.T) {
			for _, k := range recallBudgetAdaptiveKeys {
				mustPass(t, updates(k, 0.001))
				mustPass(t, updates(k, 1.0))
				mustPass(t, updates(k, int64(5)))
				for _, v := range []any{int64(0), -0.1, true, "0.5"} {
					mustFail(t, k, v)
				}
			}
		}},
		{"min_must_be_le_max_when_both_set", func(t *testing.T) {
			mustPass(t, updates("recall_budget_min", int64(10), "recall_budget_max", int64(1000)))
			mustPass(t, updates("recall_budget_min", int64(100), "recall_budget_max", int64(100)))
			err := validateRecallBudgetUpdates(updates("recall_budget_min", int64(5000), "recall_budget_max", int64(100)))
			if err == nil || !strings.Contains(err.Error(), "recall_budget_min") {
				t.Error(err)
			}
		}},
		{"min_max_must_be_positive_integers", func(t *testing.T) {
			for _, k := range []string{"recall_budget_min", "recall_budget_max"} {
				for _, v := range []any{int64(0), int64(-1), 1.5} {
					mustFail(t, k, v)
				}
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, c.run)
	}
	if len(cases) < 15 {
		t.Errorf("%d ported cases, want 15", len(cases))
	}
}
