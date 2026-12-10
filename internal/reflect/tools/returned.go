package tools

import (
	"fmt"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// Memory is a memory a recall or expand call handed back, as reflect cites it.
type Memory struct {
	ID, Text, FactType                  string
	Context, OccurredStart, OccurredEnd *string
}

func getOr(m *pyjson.OrderedMap, key string, def any) any {
	if v, ok := m.Get(key); ok {
		return v
	}
	return def
}

func strField(m *pyjson.OrderedMap, key string, def any) (*string, error) {
	switch v := getOr(m, key, def).(type) {
	case nil:
		return nil, nil
	case string:
		return &v, nil
	default:
		return nil, fmt.Errorf("MemoryFact %s: %s is not a string", key, pyval.TypeName(v))
	}
}

// ReturnedMemories are the memories a recall or expand output carries: recall's memories, and
// expand's results that found their memory (its type as the fact type). Items without a truthy
// id are skipped; any other tool returns none.
func ReturnedMemories(tool string, output *pyjson.OrderedMap) ([]Memory, error) {
	var raw []*pyjson.OrderedMap
	switch tool {
	case "recall":
		list, _ := getOr(output, "memories", nil).([]any)
		for _, v := range list {
			if m, ok := v.(*pyjson.OrderedMap); ok {
				raw = append(raw, m)
			}
		}
	case "expand":
		list, _ := getOr(output, "results", nil).([]any)
		for _, v := range list {
			r, ok := v.(*pyjson.OrderedMap)
			if !ok {
				continue
			}
			mem, ok := getOr(r, "memory", nil).(*pyjson.OrderedMap)
			if !ok {
				continue
			}
			m := pyjson.NewOrderedMap()
			for k, x := range mem.All() {
				m.Set(k, x)
			}
			m.Set("fact_type", getOr(mem, "type", nil))
			raw = append(raw, m)
		}
	default:
		return nil, nil
	}
	var out []Memory
	for _, m := range raw {
		if !pyval.Truthy(getOr(m, "id", nil)) {
			continue
		}
		var mem Memory
		fields := []struct {
			key string
			def any
			dst **string
		}{{"context", nil, &mem.Context}, {"occurred_start", nil, &mem.OccurredStart}, {"occurred_end", nil, &mem.OccurredEnd}}
		for _, f := range fields {
			v, err := strField(m, f.key, f.def)
			if err != nil {
				return nil, err
			}
			*f.dst = v
		}
		for _, f := range []struct {
			key string
			def any
			dst *string
		}{{"id", nil, &mem.ID}, {"text", "", &mem.Text}, {"fact_type", "world", &mem.FactType}} {
			v, err := strField(m, f.key, f.def)
			if err != nil {
				return nil, err
			}
			if v == nil {
				return nil, fmt.Errorf("MemoryFact %s: None is not a string", f.key)
			}
			*f.dst = *v
		}
		out = append(out, mem)
	}
	return out, nil
}
