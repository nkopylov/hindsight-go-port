package tools

import (
	"fmt"
	"math"
	"math/big"
	"reflect"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Values the encoders take: nil, bool, string, Go integers, *big.Int, float64, time.Time (aware),
// uuid.UUID, []any or any other slice, *pyjson.OrderedMap.

// TextJSON is json.dumps(v, indent=2 or None, default=str): the result text of a bank-id tool.
func TextJSON(v any, indent bool) (string, error) {
	o := pyjson.Options{EnsureASCII: true, DefaultStr: true}
	if indent {
		o.Indent = pyjson.Spaces(2)
	}
	return pyjson.Dumps(v, o)
}

// ModelJSON is pydantic-core's compact JSON of v (model_dump_json, to_json): raw UTF-8, ISO
// datetimes, floats in pydantic's notation, NaN and infinities as null.
func ModelJSON(v any) ([]byte, error) {
	x, err := pydanticValue(v)
	if err != nil {
		return nil, err
	}
	return apiresp.Any{V: x}.AppendJSON(nil)
}

// StructuredJSON is what a dict-returning tool sends, as text and as structuredContent: ModelJSON,
// except that a non-finite float fails the call.
func StructuredJSON(v any) ([]byte, error) {
	if path, f, ok := nonFinite(v, "$"); ok {
		return nil, &encodeError{fmt.Sprintf("Tool result contains a non-finite float (%s) at %s; JSON cannot represent NaN or Infinity",
			pyFloatRepr(f), path)}
	}
	return ModelJSON(v)
}

// ReflectText is json.dumps(json.loads(model_dump_json(indent=2)), indent=2) of a dumped reflect
// result after drop removes keys from the reloaded object; extra keys are then set in order.
func ReflectText(v any, drop []string, extra ...any) (string, error) {
	raw, err := ModelJSON(v)
	if err != nil {
		return "", err
	}
	loaded, err := pyjson.Loads(raw)
	if err != nil {
		return "", err
	}
	if m, ok := loaded.(*pyjson.OrderedMap); ok {
		m = without(m, drop...)
		for i := 0; i+1 < len(extra); i += 2 {
			m.Set(extra[i].(string), extra[i+1])
		}
		loaded = m
	}
	return pyjson.Dumps(loaded, pyjson.Options{EnsureASCII: true, Indent: pyjson.Spaces(2)})
}

// encodeError is a value the result encoders refuse, with the reference's text.
type encodeError struct{ msg string }

func (e *encodeError) Error() string { return e.msg }

// without is a copy of m minus keys (dict.pop of each).
func without(m *pyjson.OrderedMap, keys ...string) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range m.All() {
		if !slices.Contains(keys, k) {
			out.Set(k, v)
		}
	}
	return out
}

func pyFloatRepr(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case f > 0:
		return "inf"
	}
	return "-inf"
}

func nonFinite(v any, path string) (string, float64, bool) {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return path, x, true
		}
	case *pyjson.OrderedMap:
		if x == nil {
			return "", 0, false
		}
		for k, e := range x.All() {
			if p, f, ok := nonFinite(e, path+"."+k); ok {
				return p, f, true
			}
		}
	case []any:
		for i, e := range x {
			if p, f, ok := nonFinite(e, fmt.Sprintf("%s[%d]", path, i)); ok {
				return p, f, true
			}
		}
	}
	return "", 0, false
}

// pydanticValue maps the leaves apiresp.Any does not know onto the ones it does.
func pydanticValue(v any) (any, error) {
	switch x := v.(type) {
	case nil, bool, string, int, int64, float64, *big.Int:
		return x, nil
	case time.Time:
		return apiresp.PydanticTime{Time: x}, nil
	case uuid.UUID:
		return x.String(), nil
	case *pyjson.OrderedMap:
		if x == nil {
			return nil, nil
		}
		out := pyjson.NewOrderedMap()
		for k, e := range x.All() {
			y, err := pydanticValue(e)
			if err != nil {
				return nil, err
			}
			out.Set(k, y)
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			y, err := pydanticValue(e)
			if err != nil {
				return nil, err
			}
			out[i] = y
		}
		return out, nil
	case apiresp.Appender:
		return x, nil
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer:
		if rv.IsNil() {
			return nil, nil
		}
		return pydanticValue(rv.Elem().Interface())
	case reflect.Slice:
		out := make([]any, rv.Len())
		for i := range out {
			y, err := pydanticValue(rv.Index(i).Interface())
			if err != nil {
				return nil, err
			}
			out[i] = y
		}
		return out, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32:
		return rv.Int(), nil
	case reflect.String:
		return rv.String(), nil
	}
	return nil, &encodeError{fmt.Sprintf("Unable to serialize unknown type: %T", v)}
}
