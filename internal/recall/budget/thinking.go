// Package budget is recall's budget arithmetic: the thinking budget and reranker candidate cap of a
// Budget level, and the token budgets of facts, source facts and chunks.
package budget

import (
	"fmt"
	"math"
	"math/big"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// Budget levels; "" stands for None and means Mid.
const (
	Low  = "low"
	Mid  = "mid"
	High = "high"
)

func level(b string) string {
	if b == "" {
		return Mid
	}
	return b
}

func get(cfg *pyjson.OrderedMap, key string, def any) any {
	if v, ok := cfg.Get(key); ok {
		return v
	}
	return def
}

// pyInt is int(v) for the value kinds a resolved bank config holds.
func pyInt(v any) (*big.Int, error) {
	switch x := v.(type) {
	case bool:
		if x {
			return big.NewInt(1), nil
		}
		return big.NewInt(0), nil
	case int64:
		return big.NewInt(x), nil
	case *big.Int:
		return x, nil
	case float64:
		switch {
		case math.IsInf(x, 0):
			return nil, &pyval.Exception{Class: "OverflowError", Msg: "cannot convert float infinity to integer"}
		case math.IsNaN(x):
			return nil, pyval.ValueError("cannot convert float NaN to integer")
		}
		i, _ := big.NewFloat(math.Trunc(x)).Int(nil)
		return i, nil
	}
	return nil, &pyval.Exception{Class: "TypeError", Msg: fmt.Sprintf(
		"int() argument must be a string, a bytes-like object or a real number, not '%s'", pyval.TypeName(v))}
}

// pyFloat is float(v) for the value kinds a resolved bank config holds.
func pyFloat(v any) (float64, error) {
	switch x := v.(type) {
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case int64:
		return float64(x), nil
	case *big.Int:
		f, acc := new(big.Float).SetInt(x).Float64()
		if math.IsInf(f, 0) && acc != big.Exact {
			return 0, &pyval.Exception{Class: "OverflowError", Msg: "int too large to convert to float"}
		}
		return f, nil
	case float64:
		return x, nil
	}
	return 0, &pyval.Exception{Class: "TypeError", Msg: fmt.Sprintf(
		"float() argument must be a string or a real number, not '%s'", pyval.TypeName(v))}
}

func toInt(b *big.Int) (int, error) {
	if !b.IsInt64() || b.Int64() != int64(int(b.Int64())) {
		return 0, &pyval.Exception{Class: "OverflowError", Msg: "thinking budget out of range: " + b.String()}
	}
	return int(b.Int64()), nil
}

// ResolveThinkingBudget maps a Budget level to the thinking budget, reading the bank-resolved
// config as a Python dict (missing keys take the legacy defaults): "adaptive" is
// round(max_tokens * ratio) clamped to [recall_budget_min, recall_budget_max]; anything else is the
// level's recall_budget_fixed_* value. Errors are the Python exceptions int()/float()/round() raise.
func ResolveThinkingBudget(cfg *pyjson.OrderedMap, budget string, maxTokens int) (int, error) {
	lvl := level(budget)
	if get(cfg, "recall_budget_function", "fixed") == "adaptive" {
		ratios := map[string]any{
			Low:  get(cfg, "recall_budget_adaptive_low", 0.025),
			Mid:  get(cfg, "recall_budget_adaptive_mid", 0.075),
			High: get(cfg, "recall_budget_adaptive_high", 0.25),
		}
		ratio, err := pyFloat(ratios[lvl])
		if err != nil {
			return 0, err
		}
		r, err := pyfmt.RoundHalfEven(float64(maxTokens) * ratio)
		if err != nil {
			return 0, err
		}
		raw, _ := big.NewFloat(r).Int(nil)
		floor, err := pyInt(get(cfg, "recall_budget_min", int64(20)))
		if err != nil {
			return 0, err
		}
		ceiling, err := pyInt(get(cfg, "recall_budget_max", int64(2000)))
		if err != nil {
			return 0, err
		}
		v := ceiling
		if raw.Cmp(ceiling) < 0 {
			v = raw
		}
		if floor.Cmp(v) > 0 {
			v = floor
		}
		return toInt(v)
	}
	fixed := map[string]any{
		Low:  get(cfg, "recall_budget_fixed_low", int64(100)),
		Mid:  get(cfg, "recall_budget_fixed_mid", int64(300)),
		High: get(cfg, "recall_budget_fixed_high", int64(1000)),
	}
	v, err := pyInt(fixed[lvl])
	if err != nil {
		return 0, err
	}
	return toInt(v)
}

// ResolveRerankerMaxCandidates is the cross-encoder candidate cap of a Budget level: the level's
// reranker_max_candidates_* when positive, else the flat reranker_max_candidates.
func ResolveRerankerMaxCandidates(cfg *config.StaticConfig, budget string) int {
	override := map[string]int{
		Low:  cfg.RerankerMaxCandidatesLow,
		Mid:  cfg.RerankerMaxCandidatesMid,
		High: cfg.RerankerMaxCandidatesHigh,
	}[level(budget)]
	if override > 0 {
		return override
	}
	return cfg.RerankerMaxCandidates
}
