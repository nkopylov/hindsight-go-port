package gemini

import (
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// valueError is a request the SDK refuses to build.
type valueError struct{ msg string }

func (e *valueError) Error() string   { return e.msg }
func (e *valueError) PyClass() string { return "ValueError" }

const errAdditionalProperties = "additionalProperties is only supported in Gemini Enterprise Agent Platform mode, , not in Gemini Developer API mode."

// schemaFields are the fields of the API's schema message in wire order, with the JSON Schema
// spelling each is read from.
var schemaFields = [][2]string{
	{"additionalProperties", "additional_properties"}, {"anyOf", "any_of"}, {"default", "default"},
	{"description", "description"}, {"enum", "enum"}, {"example", "example"}, {"format", "format"}, {"items", "items"},
	{"maxItems", "max_items"}, {"maxLength", "max_length"}, {"maxProperties", "max_properties"}, {"maximum", "maximum"},
	{"minItems", "min_items"}, {"minLength", "min_length"}, {"minProperties", "min_properties"}, {"minimum", "minimum"},
	{"nullable", "nullable"}, {"pattern", "pattern"}, {"properties", "properties"},
	{"propertyOrdering", "property_ordering"}, {"required", "required"}, {"title", "title"}, {"type", "type"},
}

// apiSchema is the schema message for a JSON schema: references inlined, null alternatives turned
// into nullable, the order of several properties pinned and types upper-cased. Only Vertex AI takes open objects.
func apiSchema(schema *pyjson.OrderedMap, vertex bool) (*pyjson.OrderedMap, error) {
	defs, _ := get(schema, "$defs").(*pyjson.OrderedMap)
	c := &schemaConverter{defs: defs, vertex: vertex}
	s, err := c.process(without(schema, "$defs"))
	if err != nil {
		return nil, err
	}
	return c.message(s)
}

// schemaConverter holds the definitions and the references being inlined, outermost first.
type schemaConverter struct {
	defs   *pyjson.OrderedMap
	open   []string
	vertex bool
}

func (c *schemaConverter) process(in *pyjson.OrderedMap) (*pyjson.OrderedMap, error) {
	if !c.vertex && pyval.Truthy(get(in, "additionalProperties")) {
		return nil, &valueError{errAdditionalProperties}
	}
	s := nullable(in)
	if ref, ok := get(s, "$ref").(string); ok {
		s = without(s, "$ref")
		resolved, err := c.resolve(ref)
		if err != nil {
			return nil, err
		}
		for k, v := range resolved.All() {
			s.Set(k, v)
		}
		return s, nil
	}
	if anyOf, ok := get(s, "anyOf").([]any); ok {
		out, err := c.list(anyOf)
		if err != nil {
			return nil, err
		}
		s.Set("anyOf", out)
		return s, nil
	}
	kind, _ := get(s, "type").(string)
	kind = strings.ToUpper(kind)
	if v := get(s, "const"); v != nil {
		if kind != "STRING" {
			return nil, &valueError{"Literal values must be strings."}
		}
		s = without(s, "const")
		s.Set("enum", []any{v})
	}
	switch kind {
	case "OBJECT":
		props, ok := get(s, "properties").(*pyjson.OrderedMap)
		if !ok {
			break
		}
		out := pyjson.NewOrderedMap()
		for name, sub := range props.All() {
			v, err := c.sub(sub)
			if err != nil {
				return nil, err
			}
			out.Set(name, v)
		}
		s.Set("properties", out)
		if _, set := s.Get("propertyOrdering"); out.Len() > 1 && !set {
			order := make([]any, 0, out.Len())
			for _, name := range out.Keys() {
				order = append(order, name)
			}
			s.Set("propertyOrdering", order)
		}
	case "ARRAY":
		if items := get(s, "items"); items != nil {
			v, err := c.sub(items)
			if err != nil {
				return nil, err
			}
			s.Set("items", v)
		}
	}
	return s, nil
}

func (c *schemaConverter) list(subs []any) ([]any, error) {
	out := make([]any, len(subs))
	for i, sub := range subs {
		v, err := c.sub(sub)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (c *schemaConverter) sub(v any) (*pyjson.OrderedMap, error) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, &valueError{"schema node is not an object"}
	}
	if ref, ok := get(m, "$ref").(string); ok {
		return c.resolve(ref)
	}
	return c.process(m)
}

// resolve inlines a definition; a reference to a definition being inlined is an empty schema.
func (c *schemaConverter) resolve(ref string) (*pyjson.OrderedMap, error) {
	name := ref[strings.LastIndex(ref, "defs/")+len("defs/"):]
	if slices.Contains(c.open, name) {
		return pyjson.NewOrderedMap(), nil
	}
	def, ok := get(c.defs, name).(*pyjson.OrderedMap)
	if !ok {
		return nil, &valueError{"unknown schema reference " + ref}
	}
	c.open = append(c.open, name)
	defer func() { c.open = c.open[:len(c.open)-1] }()
	return c.process(def)
}

// nullable replaces the null type, or the null alternative of a union, by "nullable"; a union left
// with one member becomes that member.
func nullable(in *pyjson.OrderedMap) *pyjson.OrderedMap {
	if get(in, "type") == "null" {
		s := without(in, "type")
		s.Set("nullable", true)
		return s
	}
	s := without(in)
	anyOf, ok := get(in, "anyOf").([]any)
	if !ok {
		return s
	}
	rest := slices.DeleteFunc(slices.Clone(anyOf), func(v any) bool { return get(v, "type") == "null" })
	if len(rest) == len(anyOf) {
		return s
	}
	s.Set("nullable", true)
	if len(rest) != 1 {
		s.Set("anyOf", rest)
		return s
	}
	for k, v := range rest[0].(*pyjson.OrderedMap).All() {
		s.Set(k, v)
	}
	return without(s, "anyOf")
}

// message is a processed schema in the API's field names, unset fields left out.
func (c *schemaConverter) message(s *pyjson.OrderedMap) (*pyjson.OrderedMap, error) {
	for _, k := range s.Keys() {
		if !slices.ContainsFunc(schemaFields, func(f [2]string) bool { return f[0] == k }) {
			return nil, &valueError{"schema keyword " + k + " has no Gemini schema field"}
		}
	}
	out := pyjson.NewOrderedMap()
	for _, f := range schemaFields {
		v := get(s, f[0])
		if v == nil {
			continue
		}
		var err error
		switch f[0] {
		case "type":
			kind, ok := v.(string)
			if !ok {
				return nil, &valueError{"schema type must be one name"}
			}
			v = strings.ToUpper(kind)
		case "items":
			v, err = c.message(v.(*pyjson.OrderedMap))
		case "properties":
			props := pyjson.NewOrderedMap()
			for name, sub := range v.(*pyjson.OrderedMap).All() {
				m, err := c.message(sub.(*pyjson.OrderedMap))
				if err != nil {
					return nil, err
				}
				props.Set(name, m)
			}
			v = props
		case "anyOf":
			alts := v.([]any)
			list := make([]any, len(alts))
			for i, a := range alts {
				if list[i], err = c.message(a.(*pyjson.OrderedMap)); err != nil {
					return nil, err
				}
			}
			v = list
		}
		if err != nil {
			return nil, err
		}
		out.Set(f[1], v)
	}
	return out, nil
}

// withoutAdditionalProperties drops every "additionalProperties" key of the tree.
func withoutAdditionalProperties(v any) any {
	switch x := v.(type) {
	case *pyjson.OrderedMap:
		out := pyjson.NewOrderedMap()
		for k, e := range x.All() {
			if k != "additionalProperties" {
				out.Set(k, withoutAdditionalProperties(e))
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = withoutAdditionalProperties(e)
		}
		return out
	}
	return v
}

func get(v any, key string) any {
	if m, ok := v.(*pyjson.OrderedMap); ok && m != nil {
		x, _ := m.Get(key)
		return x
	}
	return nil
}

// without is a shallow copy of m less the given keys.
func without(m *pyjson.OrderedMap, keys ...string) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range m.All() {
		if !slices.Contains(keys, k) {
			out.Set(k, v)
		}
	}
	return out
}
