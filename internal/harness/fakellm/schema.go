package fakellm

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// schemaInstruction precedes the soft-path schema text in a prompt (the golden provider.json bytes).
const schemaInstruction = "Respond with one JSON object holding your answer, shaped as this JSON Schema describes. " +
	"The schema is a description, not the answer: never repeat it.\n"

type obj = *pyjson.OrderedMap

// schema is a JSON schema with its root, for $ref resolution.
type schema struct {
	root obj
	node obj
}

func (s schema) at(n obj) schema { return schema{root: s.root, node: n} }

func get(m obj, k string) any {
	if m == nil {
		return nil
	}
	v, _ := m.Get(k)
	return v
}

func has(m obj, k string) bool {
	if m == nil {
		return false
	}
	_, ok := m.Get(k)
	return ok
}

func getObj(m obj, k string) obj {
	o, _ := get(m, k).(obj)
	return o
}

func getStr(m obj, k string) string {
	s, _ := get(m, k).(string)
	return s
}

// resolve follows a local $ref ("#/$defs/X").
func (s schema) resolve() schema {
	for i := 0; i < 32 && s.node != nil; i++ {
		ref := getStr(s.node, "$ref")
		if ref == "" {
			return s
		}
		n := s.root
		for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			n = getObj(n, part)
		}
		s.node = n
	}
	return s
}

func (s schema) prop(name string) schema {
	return s.at(getObj(getObj(s.resolve().node, "properties"), name)).resolve()
}

func (s schema) items() schema { return s.at(getObj(s.resolve().node, "items")).resolve() }

func (s schema) propNames() []string {
	p := getObj(s.resolve().node, "properties")
	if p == nil {
		return nil
	}
	return p.Keys()
}

// extractSchema finds the response schema: the strict response_format first, else the soft text
// after a schema instruction in any message.
func extractSchema(req *chatRequest) (schema, bool) {
	if req.ResponseFormat != nil && req.ResponseFormat.Type == "json_schema" && len(req.ResponseFormat.JSONSchema.Schema) > 0 {
		if v, err := pyjson.Loads(req.ResponseFormat.JSONSchema.Schema); err == nil {
			if o, ok := v.(obj); ok {
				return schema{root: o, node: o}, true
			}
		}
	}
	for _, m := range req.Messages {
		text := m.text()
		_, rest, ok := strings.Cut(text, schemaInstruction)
		if !ok {
			_, rest, ok = strings.Cut(text, geminiSchemaInstruction)
		}
		if !ok {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(rest))
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			continue
		}
		if v, err := pyjson.Loads(raw); err == nil {
			if o, ok := v.(obj); ok {
				return schema{root: o, node: o}, true
			}
		}
	}
	return schema{}, false
}

func typeNames(n obj) []string {
	switch t := get(n, "type").(type) {
	case string:
		return []string{t}
	case []any:
		var out []string
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// fits reports whether v satisfies s (the subset of JSON Schema the response models use).
func (s schema) fits(v any) bool {
	s = s.resolve()
	n := s.node
	if n == nil {
		return true
	}
	if c, ok := n.Get("const"); ok {
		return jsonEqual(c, v)
	}
	if e, ok := get(n, "enum").([]any); ok {
		found := false
		for _, x := range e {
			if jsonEqual(x, v) {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	if alts, ok := get(n, "anyOf").([]any); ok {
		for _, a := range alts {
			if ao, ok := a.(obj); ok && s.at(ao).fits(v) {
				return true
			}
		}
		return false
	}
	types := typeNames(n)
	if len(types) == 0 {
		return true
	}
	for _, t := range types {
		if s.fitsType(t, v) {
			return true
		}
	}
	return false
}

func (s schema) fitsType(t string, v any) bool {
	n := s.node
	switch t {
	case "null":
		return v == nil
	case "string":
		str, ok := v.(string)
		if !ok {
			return false
		}
		if p := getStr(n, "pattern"); p != "" {
			re, err := regexp.Compile(p)
			return err == nil && re.MatchString(str)
		}
		return true
	case "integer":
		_, ok := v.(int64)
		return ok
	case "number":
		switch v.(type) {
		case int64, float64:
			return true
		}
		return false
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "array":
		arr, ok := v.([]any)
		if !ok {
			return false
		}
		it := s.items()
		for _, x := range arr {
			if !it.fits(x) {
				return false
			}
		}
		return true
	case "object":
		o, ok := v.(obj)
		if !ok {
			return false
		}
		for _, k := range o.Keys() {
			p := getObj(getObj(n, "properties"), k)
			if p == nil {
				if b, isBool := get(n, "additionalProperties").(bool); isBool && !b {
					return false
				}
				continue
			}
			pv, _ := o.Get(k)
			if !s.at(p).fits(pv) {
				return false
			}
		}
		if req, ok := get(n, "required").([]any); ok {
			for _, r := range req {
				if rs, ok := r.(string); ok && !has(o, rs) {
					return false
				}
			}
		}
		return true
	}
	return false
}

func jsonEqual(a, b any) bool {
	x, err1 := pyjson.Dumps(a, pyjson.Options{SortKeys: false})
	y, err2 := pyjson.Dumps(b, pyjson.Options{SortKeys: false})
	return err1 == nil && err2 == nil && x == y
}

// minimal is the documented minimal instance of s: const, else a fitting default, else the first
// enum value, else the first anyOf branch; strings "", numbers 0, false, [] and objects with
// every declared property in schema order.
func (s schema) minimal(depth int) any {
	s = s.resolve()
	n := s.node
	if n == nil || depth > 16 {
		return nil
	}
	if c, ok := n.Get("const"); ok {
		return c
	}
	if d, ok := n.Get("default"); ok && s.fits(d) {
		return d
	}
	if e, ok := get(n, "enum").([]any); ok && len(e) > 0 {
		return e[0]
	}
	if alts, ok := get(n, "anyOf").([]any); ok && len(alts) > 0 {
		if ao, ok := alts[0].(obj); ok {
			return s.at(ao).minimal(depth + 1)
		}
	}
	types := typeNames(n)
	if len(types) == 0 {
		if has(n, "properties") {
			types = []string{"object"}
		} else {
			return nil
		}
	}
	switch types[0] {
	case "string":
		if p := getStr(n, "pattern"); p != "" {
			for _, c := range []string{"", "1970-01-01", "x", "0"} {
				if s.fitsType("string", c) {
					return c
				}
			}
		}
		return ""
	case "integer":
		return int64(0)
	case "number":
		return float64(0)
	case "boolean":
		return false
	case "array":
		out := []any{}
		if m, ok := get(n, "minItems").(int64); ok {
			for range m {
				out = append(out, s.items().minimal(depth+1))
			}
		}
		return out
	case "object":
		o := pyjson.NewOrderedMap()
		for _, k := range s.propNames() {
			o.Set(k, s.prop(k).minimal(depth+1))
		}
		return o
	}
	return nil
}

// build fills an object for s: each declared property takes semantic[k] when it fits the property's
// schema, else its minimal instance. Properties absent from s are dropped.
func (s schema) build(semantic map[string]any) obj {
	o := pyjson.NewOrderedMap()
	for _, k := range s.propNames() {
		p := s.prop(k)
		if v, ok := semantic[k]; ok && p.fits(v) {
			o.Set(k, v)
			continue
		}
		o.Set(k, p.minimal(0))
	}
	return o
}
