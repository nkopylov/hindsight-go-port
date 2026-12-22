// Package pyval works with JSON-decoded Python values (internal/pyjson types: nil, bool, string,
// int64, *big.Int, float64, []any, *pyjson.OrderedMap): type names, truthiness, repr, and the
// exception a Python operation on them raises.
package pyval

import (
	"math/big"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Exception is a Python exception: Class is type(e).__name__, Msg is str(e).
type Exception struct {
	Class string
	Msg   string
}

func (e *Exception) Error() string { return e.Msg }

// ValueError is a Python ValueError with message msg.
func ValueError(msg string) *Exception { return &Exception{Class: "ValueError", Msg: msg} }

// TypeName is type(v).__name__.
func TypeName(v any) string {
	switch v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case string:
		return "str"
	case int, int64, *big.Int:
		return "int"
	case float64:
		return "float"
	case []any:
		return "list"
	case *pyjson.OrderedMap:
		return "dict"
	}
	panic("pyval: unsupported value type")
}

// IsInt reports whether v is a Python int (bool excluded).
func IsInt(v any) bool {
	switch v.(type) {
	case int, int64, *big.Int:
		return true
	}
	return false
}

// BigInt is v as an integer for a Python int or bool.
func BigInt(v any) (*big.Int, bool) {
	switch x := v.(type) {
	case int:
		return big.NewInt(int64(x)), true
	case int64:
		return big.NewInt(x), true
	case *big.Int:
		return x, true
	case bool:
		if x {
			return big.NewInt(1), true
		}
		return big.NewInt(0), true
	}
	return nil, false
}

// Truthy is bool(v).
func Truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case int:
		return x != 0
	case int64:
		return x != 0
	case *big.Int:
		return x.Sign() != 0
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case *pyjson.OrderedMap:
		return x.Len() > 0
	}
	panic("pyval: unsupported value type")
}

// Repr is repr(v).
func Repr(v any) string {
	s, err := pyfmt.Repr(ToFmt(v))
	if err != nil {
		panic(err)
	}
	return s
}

// ToFmt is v as pyfmt.Repr takes it.
func ToFmt(v any) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = ToFmt(e)
		}
		return out
	case *pyjson.OrderedMap:
		d := make(pyfmt.Dict, 0, x.Len())
		for k, e := range x.All() {
			d = append(d, pyfmt.Item{Key: k, Value: ToFmt(e)})
		}
		return d
	}
	return v
}

// ReprStrings is repr(list_of_str).
func ReprStrings(l []string) string {
	a := make([]any, len(l))
	for i, s := range l {
		a[i] = s
	}
	return Repr(a)
}

// Iter is iter(v) for the iterable JSON types: list items, dict keys, string characters. Any
// other value raises TypeError "'<type>' object is not iterable".
func Iter(v any) ([]any, error) {
	switch x := v.(type) {
	case []any:
		return x, nil
	case *pyjson.OrderedMap:
		keys := x.Keys()
		out := make([]any, len(keys))
		for i, k := range keys {
			out[i] = k
		}
		return out, nil
	case string:
		out := []any{}
		for _, r := range x {
			out = append(out, string(r))
		}
		return out, nil
	}
	return nil, &Exception{Class: "TypeError", Msg: "'" + TypeName(v) + "' object is not iterable"}
}

// Get is v.get(key, def) for a dict; any other value raises AttributeError.
func Get(v any, key string, def any) (any, error) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, &Exception{Class: "AttributeError", Msg: "'" + TypeName(v) + "' object has no attribute 'get'"}
	}
	if x, ok := m.Get(key); ok {
		return x, nil
	}
	return def, nil
}

// Hashable reports whether v can be a set member or dict key; if not, the error is Python's
// TypeError "unhashable type: '<type>'".
func Hashable(v any) error {
	switch v.(type) {
	case []any, *pyjson.OrderedMap:
		return &Exception{Class: "TypeError", Msg: "unhashable type: '" + TypeName(v) + "'"}
	}
	return nil
}

// Dumps is json.dumps(v) with the given ensure_ascii.
func Dumps(v any, ensureASCII bool) string {
	s, err := pyjson.Dumps(v, pyjson.Options{EnsureASCII: ensureASCII})
	if err != nil {
		panic(err)
	}
	return s
}
