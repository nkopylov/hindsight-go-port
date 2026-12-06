package configresolver

import (
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Configurable reports whether a bank may override the field through the bank config API.
func Configurable(name string) bool { return configurable[name] }

// ApplyStrategy is apply_strategy: the named retain strategy's configurable overrides on top of
// res. An unknown name, a non-object strategy or one without configurable keys leaves res as it
// is; the result is re-checked against the chunking and completion-budget constraints.
func (r *Resolver) ApplyStrategy(res *Resolved, name string) (*Resolved, error) {
	strategies, _ := res.values["retain_strategies"].(*pyjson.OrderedMap)
	if strategies == nil {
		return res, nil
	}
	raw, ok := strategies.Get(name)
	if !ok {
		return res, nil
	}
	overrides, ok := raw.(*pyjson.OrderedMap)
	if !ok {
		return res, nil
	}
	filtered := pyjson.NewOrderedMap()
	for k, v := range overrides.All() {
		if configurable[k] {
			filtered.Set(k, v)
		}
	}
	if filtered.Len() == 0 {
		return res, nil
	}
	values := withOverrides(res.values, filtered)
	if err := r.validateChunking(values); err != nil {
		return nil, err
	}
	if err := r.validateCompletionBudget(values["retain_chunk_size"]); err != nil {
		return nil, err
	}
	return &Resolved{Static: res.Static, values: values}, nil
}
