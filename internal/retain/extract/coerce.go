package extract

import (
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// CoerceFactResponse accepts the {"facts": [...]} envelope, or a bare list of objects wrapped in
// one; anything else is nil (no envelope).
func CoerceFactResponse(response any) *pyjson.OrderedMap {
	switch x := response.(type) {
	case *pyjson.OrderedMap:
		if f, _ := x.Get("facts"); isList(f) {
			return x
		}
		return nil
	case []any:
		for _, it := range x {
			if _, ok := it.(*pyjson.OrderedMap); !ok {
				return nil
			}
		}
		m := pyjson.NewOrderedMap()
		m.Set("facts", x)
		return m
	}
	return nil
}

// HasFactEnvelope reports whether a reply carries a usable facts envelope.
func HasFactEnvelope(response any) bool { return CoerceFactResponse(response) != nil }

// CoerceEntityStrings normalizes an entities value: None is an empty list; in a list, objects
// give their string "text", strings stay, numbers (not bools) become their str(), the rest drop.
// A non-list value comes back untouched.
func CoerceEntityStrings(v any) any {
	if v == nil {
		return []any{}
	}
	list, ok := v.([]any)
	if !ok {
		return v
	}
	out := []any{}
	for _, it := range list {
		switch x := it.(type) {
		case *pyjson.OrderedMap:
			if t, _ := x.Get("text"); isStr(t) {
				out = append(out, t)
			}
		case string:
			out = append(out, x)
		case bool:
		default:
			if pyval.IsInt(x) || isFloat(x) {
				out = append(out, pyval.Repr(x))
			}
		}
	}
	return out
}

func isList(v any) bool {
	_, ok := v.([]any)
	return ok
}

func isStr(v any) bool {
	_, ok := v.(string)
	return ok
}

func isFloat(v any) bool {
	_, ok := v.(float64)
	return ok
}

// pyStr is str(v) of a JSON value.
func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyval.Repr(v)
}
