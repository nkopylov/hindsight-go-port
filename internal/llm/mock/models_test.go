package mock

import (
	"fmt"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// The response models the goldens use, reduced to what their validation does to the values the
// mock builds. The real ones belong to the consolidation and mental-model packages.

type modelValue struct {
	name string
	dump *pyjson.OrderedMap
}

type testModel struct {
	name     string
	validate func(*pyjson.OrderedMap) (*pyjson.OrderedMap, error)
}

func (m testModel) FormatName() string { return m.name }

func (m testModel) Validate(v any) (any, error) {
	in, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, fmt.Errorf("%s: input should be a dict", m.name)
	}
	d, err := m.validate(in)
	if err != nil {
		return nil, err
	}
	return modelValue{m.name, d}, nil
}

type plainFormat string

func (f plainFormat) FormatName() string { return string(f) }

func str(m *pyjson.OrderedMap, k, def string) string {
	if v, ok := m.Get(k); ok {
		return v.(string)
	}
	return def
}

func om(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func validateFactBatch(in *pyjson.OrderedMap) (*pyjson.OrderedMap, error) {
	facts := []any{}
	if v, ok := in.Get("facts"); ok {
		for _, e := range v.([]any) {
			f := e.(*pyjson.OrderedMap)
			news := []any{}
			if nv, ok := f.Get("new"); ok {
				for _, x := range nv.([]any) {
					if t := llm.SanitizeText(x.(string)); pyfmt.Strip(t) != "" {
						news = append(news, t)
					}
				}
			}
			facts = append(facts, om(
				"fact_id", str(f, "fact_id", ""), "about", str(f, "about", ""), "kind", str(f, "kind", ""),
				"existing", []any{}, "adds", str(f, "adds", ""), "new", news, "same_as_fact", nil))
		}
	}
	return om("facts", facts, "deletes", []any{}), nil
}

func validateDedup(in *pyjson.OrderedMap) (*pyjson.OrderedMap, error) {
	action := "keep"
	if a, ok := in.Get("action"); ok {
		if s, ok := a.(string); ok {
			if n := pyfmt.Lower(pyfmt.Strip(s)); n == "merge" || n == "keep" {
				action = n
			}
		}
	}
	return om("action", action, "reason", str(in, "reason", ""), "text", str(in, "text", "")), nil
}

func testFormat(spec string) llm.ResponseFormat {
	switch {
	case spec == "retain":
		return plainFormat("FactExtractionResponse")
	case strings.HasPrefix(spec, "consolidation:"):
		return testModel{"_Constrained", validateFactBatch}
	case spec == "dedup":
		return testModel{"_DedupDecision", validateDedup}
	case spec == "delta":
		return testModel{"DeltaOperationList", func(*pyjson.OrderedMap) (*pyjson.OrderedMap, error) {
			return om("operations", []any{}), nil
		}}
	case spec == "token_usage":
		return testModel{"TokenUsage", func(*pyjson.OrderedMap) (*pyjson.OrderedMap, error) {
			return om("input_tokens", int64(0), "output_tokens", int64(0), "total_tokens", int64(0),
				"cached_tokens", int64(0), "thoughts_tokens", int64(0)), nil
		}}
	}
	panic("unknown response_format " + spec)
}
