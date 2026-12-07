package jsonschema

import (
	"slices"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func deepCopy(v any) any {
	switch v := v.(type) {
	case *pyjson.OrderedMap:
		out := pyjson.NewOrderedMap()
		for k, x := range v.All() {
			out.Set(k, deepCopy(x))
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = deepCopy(x)
		}
		return out
	}
	return v
}

// jsonRefs lists the "$ref" strings of a schema tree, skipping "examples" lists.
func jsonRefs(v any) []string {
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case *pyjson.OrderedMap:
			for k, x := range v.All() {
				if _, isList := x.([]any); k == "examples" && isList {
					continue
				}
				if s, ok := x.(string); ok && k == "$ref" {
					out = append(out, s)
				} else {
					walk(x)
				}
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(v)
	return out
}

// canonical is a value's identity with object keys sorted, as pydantic compares definitions.
func canonical(v any) string {
	var b strings.Builder
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case *pyjson.OrderedMap:
			keys := v.Keys()
			slices.Sort(keys)
			b.WriteByte('{')
			for _, k := range keys {
				b.WriteString(strconv.Quote(k))
				b.WriteByte(':')
				x, _ := v.Get(k)
				walk(x)
				b.WriteByte(',')
			}
			b.WriteByte('}')
		case []any:
			b.WriteByte('[')
			for _, x := range v {
				walk(x)
				b.WriteByte(',')
			}
			b.WriteByte(']')
		case string:
			b.WriteString(strconv.Quote(v))
		case bool:
			if v {
				b.WriteString("1")
			} else {
				b.WriteString("0")
			}
		case nil:
			b.WriteString("null")
		default:
			b.WriteString(strconv.Quote(canonicalScalar(v)))
		}
	}
	walk(v)
	return b.String()
}

func canonicalScalar(v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		panic(err)
	}
	return s
}

type remapping struct {
	defs map[string]string
	json map[string]string
}

func (r remapping) apply(v any) any {
	switch v := v.(type) {
	case string:
		if to, ok := r.json[v]; ok {
			return to
		}
		return v
	case []any:
		for i, x := range v {
			v[i] = r.apply(x)
		}
		return v
	case *pyjson.OrderedMap:
		for _, k := range v.Keys() {
			x, _ := v.Get(k)
			if defs, ok := x.(*pyjson.OrderedMap); ok && k == "$defs" {
				out := pyjson.NewOrderedMap()
				for dk, dv := range defs.All() {
					to, ok := r.defs[dk]
					if !ok {
						to = dk
					}
					out.Set(to, r.apply(dv))
				}
				v.Set(k, out)
				continue
			}
			v.Set(k, r.apply(x))
		}
		return v
	}
	return v
}

// remapping picks each definition's shortest name that no other distinct definition also
// claims, iterating until the names stop changing.
func (g *generator) remapping(keys []string) remapping {
	copied := pyjson.NewOrderedMap()
	for _, k := range keys {
		copied.Set(k, deepCopy(g.raw[k]))
	}
	prev := slices.Clone(keys)
	for range 100 {
		claims := map[string]map[string]bool{}
		for k, v := range copied.All() {
			c := canonical(v)
			for _, alt := range g.choices[k] {
				if claims[alt] == nil {
					claims[alt] = map[string]bool{}
				}
				claims[alt][c] = true
			}
		}
		rm := remapping{defs: map[string]string{}, json: map[string]string{}}
		for _, k := range keys {
			alts := g.choices[k]
			i := slices.IndexFunc(alts, func(a string) bool { return len(claims[a]) == 1 })
			rm.defs[k] = alts[i]
			for _, a := range alts[i:] {
				rm.json[refPrefix+a] = refPrefix + alts[i]
			}
		}
		for k, v := range copied.All() {
			copied.Set(k, rm.apply(v))
		}
		var next []string
		for _, k := range copied.Keys() {
			if n := rm.defs[k]; !slices.Contains(next, n) {
				next = append(next, n)
			}
		}
		if sameSet(prev, next) {
			return rm
		}
		prev = next
	}
	panic("jsonschema: definition names do not converge")
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	return true
}

// sortSchema orders object keys the way pydantic's GenerateJsonSchema.sort does: sorted, except
// directly under a "properties" or "default" key.
func sortSchema(v any, parent string) any {
	switch v := v.(type) {
	case *pyjson.OrderedMap:
		keys := v.Keys()
		if parent != "properties" && parent != "default" {
			slices.Sort(keys)
		}
		out := pyjson.NewOrderedMap()
		for _, k := range keys {
			x, _ := v.Get(k)
			out.Set(k, sortSchema(x, k))
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = sortSchema(x, parent)
		}
		return out
	}
	return v
}

var subschemaNameMaps = map[string]bool{"$defs": true, "definitions": true, "properties": true, "patternProperties": true}

// StripRefSiblings drops every sibling keyword of a "$ref".
func StripRefSiblings(v any) any {
	switch v := v.(type) {
	case *pyjson.OrderedMap:
		if r, ok := v.Get("$ref"); ok {
			out := pyjson.NewOrderedMap()
			out.Set("$ref", r)
			return out
		}
		out := pyjson.NewOrderedMap()
		for k, x := range v.All() {
			if names, ok := x.(*pyjson.OrderedMap); ok && subschemaNameMaps[k] {
				m := pyjson.NewOrderedMap()
				for n, sub := range names.All() {
					m.Set(n, StripRefSiblings(sub))
				}
				out.Set(k, m)
			} else {
				out.Set(k, StripRefSiblings(x))
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = StripRefSiblings(x)
		}
		return out
	}
	return v
}

var numericBounds = map[string]bool{"minimum": true, "maximum": true, "exclusiveMinimum": true, "exclusiveMaximum": true, "multipleOf": true}

// StripNumericBounds drops the numeric bound keywords of every subschema.
func StripNumericBounds(v any) any {
	switch v := v.(type) {
	case *pyjson.OrderedMap:
		out := pyjson.NewOrderedMap()
		for k, x := range v.All() {
			if numericBounds[k] {
				continue
			}
			if names, ok := x.(*pyjson.OrderedMap); ok && subschemaNameMaps[k] {
				m := pyjson.NewOrderedMap()
				for n, sub := range names.All() {
					m.Set(n, StripNumericBounds(sub))
				}
				out.Set(k, m)
			} else {
				out.Set(k, StripNumericBounds(x))
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = StripNumericBounds(x)
		}
		return out
	}
	return v
}
