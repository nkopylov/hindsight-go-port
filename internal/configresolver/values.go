package configresolver

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// pyValue converts a rendered config field to its JSON-decoded Python value.
func pyValue(v config.Value) any {
	if v.T == "float" && strings.HasPrefix(string(v.V), `{"$f64"`) {
		var bits struct {
			F string `json:"$f64"`
		}
		_ = json.Unmarshal(v.V, &bits)
		u, _ := strconv.ParseUint(bits.F, 16, 64)
		return math.Float64frombits(u)
	}
	x, err := pyjson.Loads(v.V)
	if err != nil {
		panic("configresolver: rendered config value does not parse: " + err.Error())
	}
	if v.T == "float" {
		switch n := x.(type) {
		case int64:
			return float64(n)
		case float64:
			return n
		}
		f, _ := strconv.ParseFloat(string(v.V), 64)
		return f
	}
	return x
}

// valueMatchesType is whether value satisfies a field's declared types (bool is not an int, an
// int is a valid float).
func valueMatchesType(value any, types []string) bool {
	t := pyval.TypeName(value)
	for _, a := range types {
		if a == t || (t == "int" && a == "float") {
			return true
		}
	}
	return false
}

var typeDescriptions = map[string]string{"bool": "a boolean", "int": "an integer", "float": "a number", "str": "a string", "list": "a list", "dict": "an object"}

func describeTypes(types []string) string {
	d := make([]string, len(types))
	for i, t := range types {
		d[i] = typeDescriptions[t]
	}
	return strings.Join(d, " or ")
}

// normalizeKey turns an env-style key (HINDSIGHT_API_LLM_MODEL) or a field name into the field name.
func normalizeKey(k string) string {
	k = strings.TrimPrefix(k, "HINDSIGHT_API_")
	k = pyfmt.Lower(k)
	if r, ok := renamedKeys[k]; ok {
		return r
	}
	return k
}

// normalizeDict is normalize_config_dict: keys normalized, a later duplicate replaces the value
// in the position of the first.
func normalizeDict(m *pyjson.OrderedMap) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range m.All() {
		out.Set(normalizeKey(k), v)
	}
	return out
}

func copyMap(m *pyjson.OrderedMap) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	if m != nil {
		for k, v := range m.All() {
			out.Set(k, v)
		}
	}
	return out
}

// without returns m without key, order kept.
func without(m *pyjson.OrderedMap, keys ...string) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range m.All() {
		drop := false
		for _, d := range keys {
			drop = drop || k == d
		}
		if !drop {
			out.Set(k, v)
		}
	}
	return out
}

// deepCopy copies the containers of a JSON-decoded value.
func deepCopy(v any) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = deepCopy(e)
		}
		return out
	case *pyjson.OrderedMap:
		out := pyjson.NewOrderedMap()
		for k, e := range x.All() {
			out.Set(k, deepCopy(e))
		}
		return out
	}
	return v
}
