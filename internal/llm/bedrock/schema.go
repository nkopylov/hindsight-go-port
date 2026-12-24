package bedrock

import (
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

type schema = *pyjson.OrderedMap

// The keywords whose value is a schema, a list of schemas or an object of named schemas.
var (
	schemaKeywords = []string{"additionalItems", "additionalProperties", "contains", "else", "if", "items", "not", "propertyNames",
		"then", "unevaluatedItems", "unevaluatedProperties"}
	schemaListKeywords = []string{"allOf", "anyOf", "items", "oneOf", "prefixItems"}
	schemaMapKeywords  = []string{"$defs", "definitions", "dependentSchemas", "patternProperties", "properties"}
)

func get(v any, key string) any {
	if m, ok := v.(schema); ok && m != nil {
		x, _ := m.Get(key)
		return x
	}
	return nil
}

func has(m schema, key string) bool {
	_, ok := m.Get(key)
	return ok
}

func isObject(node schema) bool {
	if t, ok := get(node, "type").([]any); ok {
		return slices.Contains(t, any("object"))
	}
	return get(node, "type") == "object"
}

// walk calls visit for node and each schema below it.
func walk(node schema, visit func(schema)) {
	visit(node)
	for k, v := range node.All() {
		switch v := v.(type) {
		case schema:
			if slices.Contains(schemaKeywords, k) {
				walk(v, visit)
			} else if slices.Contains(schemaMapKeywords, k) {
				for _, sub := range v.All() {
					if m, ok := sub.(schema); ok {
						walk(m, visit)
					}
				}
			}
		case []any:
			if slices.Contains(schemaListKeywords, k) {
				for _, sub := range v {
					if m, ok := sub.(schema); ok {
						walk(m, visit)
					}
				}
			}
		}
	}
}

// Limits of Claude's native structured output.
const (
	maxUnions     = 16
	maxOptional   = 24
	maxBranches   = 2048
	maxProperties = 64
)

// fitsNative reports whether Claude takes the schema as native output: closed objects only and within its limits.
func fitsNative(s schema, small bool) bool {
	open, unions, optional, branches, properties := false, 0, 0, 0, 0
	walk(s, func(n schema) {
		extra := get(n, "additionalProperties")
		_, extraSchema := extra.(schema)
		props, hasProps := get(n, "properties").(schema)
		open = open || extra == true || extraSchema || has(n, "patternProperties") || (isObject(n) && !has(n, "properties") && extra != false)
		if !hasProps {
			return
		}
		required, _ := get(n, "required").([]any)
		missing := 0
		for name, p := range props.All() {
			if !slices.Contains(required, any(name)) {
				missing++
			}
			_, anyOf := get(p, "anyOf").([]any)
			_, oneOf := get(p, "oneOf").([]any)
			types, _ := get(p, "type").([]any)
			if anyOf || oneOf || len(types) > 1 {
				unions++
			}
		}
		properties += props.Len()
		optional += missing
		branches += (1 << min(missing, maxOptional+1)) * (props.Len() - missing + 1)
	})
	return !open && unions <= maxUnions && optional <= maxOptional && branches <= maxBranches && (!small || properties <= maxProperties)
}

// rebuilt is s with each schema that rewrite reaches replaced: under properties, $defs, items, anyOf, allOf and oneOf.
func rebuilt(s schema, rewrite func(schema) schema) schema {
	out := pyjson.NewOrderedMap()
	one := func(v any) any {
		if m, ok := v.(schema); ok {
			return rewrite(m)
		}
		return v
	}
	for k, v := range s.All() {
		switch k {
		case "properties", "$defs", "definitions":
			if m, ok := v.(schema); ok {
				named := pyjson.NewOrderedMap()
				for name, sub := range m.All() {
					named.Set(name, one(sub))
				}
				v = named
			}
		case "items":
			v = one(v)
		case "anyOf", "allOf", "oneOf":
			if list, ok := v.([]any); ok {
				subs := make([]any, len(list))
				for i, sub := range list {
					subs[i] = one(sub)
				}
				v = subs
			}
		}
		out.Set(k, v)
	}
	return out
}

// closed is s with additionalProperties: false on each object that does not say.
func closed(s schema) schema {
	out := rebuilt(s, closed)
	if isObject(out) && !has(out, "additionalProperties") {
		out.Set("additionalProperties", false)
	}
	return out
}

// constraintNotes are the keywords Claude's native output refuses, with the words that go to the description.
var constraintNotes = [][2]string{
	{"minItems", "minimum number of items: "},
	{"maxItems", "maximum number of items: "},
	{"uniqueItems", ""},
	{"contains", "array must contain an item matching: "},
	{"minContains", "minimum number of matching items: "},
	{"maxContains", "maximum number of matching items: "},
	{"prefixItems", "leading items must match, in order: "},
	{"minimum", "minimum value: "},
	{"maximum", "maximum value: "},
	{"exclusiveMinimum", "exclusive minimum value: "},
	{"exclusiveMaximum", "exclusive maximum value: "},
	{"multipleOf", "must be a multiple of "},
	{"minLength", "minimum length: "},
	{"maxLength", "maximum length: "},
	{"minProperties", "minimum number of properties: "},
	{"maxProperties", "maximum number of properties: "},
	{"patternProperties", "properties whose names match each pattern must satisfy: "},
	{"propertyNames", "property names must satisfy: "},
	{"dependentRequired", "dependent required properties: "},
	{"dependentSchemas", "dependent schemas: "},
	{"unevaluatedProperties", "unevaluated properties must satisfy: "},
	{"if", "conditional (if): "},
	{"then", "conditional (then): "},
	{"else", "conditional (else): "},
	{"not", "must not match: "},
}

// claudeOutput is s as Claude's native output takes it: constraints it cannot enforce move to the description,
// oneOf becomes anyOf and objects are closed.
func claudeOutput(s schema) schema {
	var notes, dropped []string
	for _, c := range constraintNotes {
		v, ok := s.Get(c[0])
		if !ok || (c[0] == "minItems" && (v == int64(0) || v == int64(1))) {
			continue
		}
		dropped = append(dropped, c[0])
		switch v := v.(type) {
		case bool:
			if v && c[0] == "uniqueItems" {
				notes = append(notes, "all array items must be unique")
			} else if v {
				notes = append(notes, c[1]+"True")
			}
		case schema, []any:
			notes = append(notes, c[1]+pyval.Dumps(v, true))
		default:
			notes = append(notes, c[1]+openaicompat.PyStr(v))
		}
	}
	in := rebuilt(s, claudeOutput)
	out := pyjson.NewOrderedMap()
	if len(notes) > 0 {
		note := "Note: " + strings.Join(notes, ", ") + "."
		if d, _ := get(s, "description").(string); d != "" {
			note = d + " " + note
		}
		out.Set("description", note)
	}
	for k, v := range in.All() {
		switch {
		case slices.Contains(dropped, k), k == "type" && enumConflicts(s), k == "description" && has(out, k):
			continue
		case k == "anyOf" || k == "oneOf":
			if before, ok := get(out, "anyOf").([]any); ok {
				v = append(slices.Clone(before), v.([]any)...)
			}
			k = "anyOf"
		}
		out.Set(k, v)
	}
	if isObject(out) {
		out.Set("additionalProperties", false)
	}
	return out
}

// enumConflicts reports whether the values of an enum do not all have the declared type.
func enumConflicts(s schema) bool {
	enum, ok := get(s, "enum").([]any)
	if !ok {
		return false
	}
	switch t := get(s, "type").(type) {
	case []any:
		return true
	case string:
		names := map[string][]string{"null": {"NoneType"}, "boolean": {"bool"}, "integer": {"int"}, "number": {"int", "float"},
			"string": {"str"}, "array": {"list"}, "object": {"dict"}}[t]
		return names != nil && slices.ContainsFunc(enum, func(v any) bool { return !slices.Contains(names, pyval.TypeName(v)) })
	}
	return false
}

// inlined is s with each $ref to one of defs replaced by a copy of the definition.
func inlined(v any, defs schema) any {
	switch v := v.(type) {
	case schema:
		if ref, ok := get(v, "$ref").(string); ok {
			if d, ok := get(defs, ref[strings.LastIndex(ref, "/")+1:]).(schema); ok {
				return inlined(d, defs)
			}
		}
		out := pyjson.NewOrderedMap()
		for k, sub := range v.All() {
			out.Set(k, inlined(sub, defs))
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, sub := range v {
			out[i] = inlined(sub, defs)
		}
		return out
	}
	return v
}

// withoutNull is a tool schema without null keywords: a null const, default, enum value or example stays only
// where the schema's type admits null.
func withoutNull(v any) any {
	switch v := v.(type) {
	case schema:
		types, _ := get(v, "type").([]any)
		t := get(v, "type")
		admits := t == nil || t == "null" || slices.Contains(types, any("null"))
		out := pyjson.NewOrderedMap()
		for k, sub := range v.All() {
			value := k == "const" || k == "default"
			list, isList := sub.([]any)
			named, isMap := sub.(schema)
			switch {
			case sub == nil && (!value || !admits):
				continue
			case value:
			case isList && (k == "enum" || k == "examples"):
				sub = slices.DeleteFunc(slices.Clone(list), func(item any) bool { return item == nil && !admits })
			case isMap && slices.Contains(schemaMapKeywords, k):
				subs := pyjson.NewOrderedMap()
				for name, s := range named.All() {
					subs.Set(name, withoutNull(s))
				}
				sub = subs
			default:
				sub = withoutNull(sub)
			}
			out.Set(k, sub)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, sub := range v {
			out[i] = withoutNull(sub)
		}
		return out
	}
	return v
}

// answerTool is the tool whose input is the answer, for a model without native output.
func answerTool(s schema, c class, asked bool) schema {
	defs, _ := get(s, "$defs").(schema)
	if defs != nil && !c.Defs {
		s = inlined(s, defs).(schema)
	}
	in := object("type", "object", "properties", object(), "required", []any{})
	for _, k := range []string{"properties", "required"} {
		if v, ok := s.Get(k); ok {
			in.Set(k, v)
		}
	}
	if v := get(s, "additionalProperties"); v != nil && c.Closed {
		in.Set("additionalProperties", v)
	}
	if defs != nil && c.Defs {
		in.Set("$defs", defs)
	}
	description := answerToolName
	if asked {
		description = "When you are ready to answer, call this tool with your final answer as its input. Do not reply in plain text."
	}
	return object("toolSpec", object("inputSchema", object("json", withoutNull(in)), "name", answerToolName, "description", description))
}

func object(kv ...any) schema {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}
