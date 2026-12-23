//go:build oracle

package args

import (
	"fmt"
	"math"
	"math/big"
	"reflect"

	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func om(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

// canon is the decoded struct in the oracle's normal form: the bound keyword arguments in schema
// order, the trigger model as {"$model", "set", "data"}, non-finite floats as {"$f64": bits}.
func canon(mode catalog.Mode, tool string, v any) *pyjson.OrderedMap {
	d := decoders()[key{mode, tool}]
	return canonParams(d.params, reflect.ValueOf(v).Elem())
}

func canonParams(params []param, s reflect.Value) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for _, p := range params {
		out.Set(p.name, canonField(p, s.Field(p.field)))
	}
	return out
}

func canonField(p param, f reflect.Value) any {
	if f.Kind() == reflect.Pointer || f.Kind() == reflect.Slice || f.Kind() == reflect.Interface {
		if f.IsNil() {
			return nil
		}
	}
	if f.Kind() == reflect.Interface {
		f = f.Elem()
	}
	if p.kind == kModel {
		e := f.Elem()
		set := []any{}
		if p.model.setField >= 0 {
			for _, s := range e.Field(p.model.setField).Interface().([]string) {
				set = append(set, s)
			}
		}
		return om("$model", "MentalModelTriggerInput", "set", set, "data", canonParams(p.model.params, e))
	}
	if f.Kind() == reflect.Pointer && f.Type().Elem().Kind() != reflect.Struct {
		f = f.Elem()
	}
	switch x := f.Interface().(type) {
	case string, bool:
		return x
	case int:
		return int64(x)
	case []string:
		l := make([]any, len(x))
		for i, s := range x {
			l[i] = s
		}
		return l
	case [][]string:
		l := make([]any, len(x))
		for i, g := range x {
			inner := make([]any, len(g))
			for j, s := range g {
				inner[j] = s
			}
			l[i] = inner
		}
		return l
	case *pyjson.OrderedMap:
		return canonJSON(x)
	case []*pyjson.OrderedMap:
		l := make([]any, len(x))
		for i, m := range x {
			l[i] = canonJSON(m)
		}
		return l
	}
	panic(fmt.Sprintf("canon: %s: %T", p.name, f.Interface()))
}

func canonJSON(v any) any {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return om("$f64", fmt.Sprintf("%016x", math.Float64bits(x)))
		}
	case []any:
		l := make([]any, len(x))
		for i, e := range x {
			l[i] = canonJSON(e)
		}
		return l
	case *pyjson.OrderedMap:
		m := pyjson.NewOrderedMap()
		for k, e := range x.All() {
			m.Set(k, canonJSON(e))
		}
		return m
	}
	return v
}

// hasWideInt reports an integer outside int64 anywhere in v.
func hasWideInt(v any) bool {
	switch x := v.(type) {
	case *big.Int:
		return !x.IsInt64()
	case []any:
		for _, e := range x {
			if hasWideInt(e) {
				return true
			}
		}
	case *pyjson.OrderedMap:
		for _, e := range x.All() {
			if hasWideInt(e) {
				return true
			}
		}
	}
	return false
}
