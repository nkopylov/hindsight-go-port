package jsonschema

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// model is a response model class: what the generator needs of a pydantic BaseModel.
type model struct {
	name   string
	module string
	doc    string
	fields []*field
	// required replaces the derived "required" list (json_schema_extra) when non-nil.
	required []string
}

// field is one model field. A field with neither hasDefault nor a default factory is required.
type field struct {
	name        string
	typ         any
	description *string
	hasDefault  bool
	defaultVal  any
	factory     bool
}

type (
	strType struct{ pattern string }
	intType struct{}
	// literalType values are distinct; one value renders as "const".
	literalType struct{ values []string }
	listType    struct{ item any }
	optType     struct{ inner any }
	refType     struct{ m *model }
)

func str(s string) *string { return &s }

func (m *model) clone(name string) *model {
	return &model{name: name, module: m.module, fields: slices.Clone(m.fields), required: m.required}
}

func (m *model) lookup(name string) *field {
	for _, f := range m.fields {
		if f.name == name {
			return f
		}
	}
	return nil
}

// set adds a field, or replaces a field of the same name in its place.
func (m *model) set(f *field) {
	for i, g := range m.fields {
		if g.name == f.name {
			m.fields[i] = f
			return
		}
	}
	m.fields = append(m.fields, f)
}

var reservedFieldNames = map[string]bool{
	"model_dump": true, "model_dump_json": true, "model_validate": true, "model_validate_json": true,
	"model_validate_strings": true,
}

// checkFieldNames is create_model's refusal of a model: a "model_config" field first, then a
// field with a leading underscore, a NUL in the model name, a field shadowing a protected member.
func checkFieldNames(m *model) error {
	for _, f := range m.fields {
		if f.name == "model_config" {
			return fmt.Errorf("TypeError: 'FieldInfo' object is not iterable")
		}
	}
	for _, f := range m.fields {
		if strings.HasPrefix(f.name, "_") {
			return fmt.Errorf("PydanticUserError: Fields must not use names with leading underscores; e.g., use %q instead of %q",
				strings.TrimLeft(f.name, "_"), f.name)
		}
	}
	if strings.Contains(m.name, "\x00") {
		return fmt.Errorf("ValueError: type name must not contain null characters")
	}
	for _, f := range m.fields {
		if reservedFieldNames[f.name] {
			return fmt.Errorf("ValueError: Field %q conflicts with member of protected namespace", f.name)
		}
	}
	return nil
}

// generator renders one model as pydantic's GenerateJsonSchema (validation mode) does, with
// OpenAIStrictSchemaGenerator's changes when strict.
type generator struct {
	strict bool
	defs   map[*model]string
	order  []*model
	raw    map[string]*pyjson.OrderedMap
	// choices are the prioritized definition names of each raw key, most preferred first.
	choices    map[string][]string
	collisions map[string]int
}

const refPrefix = "#/$defs/"

func generate(top *model, strict bool) *pyjson.OrderedMap {
	g := &generator{strict: strict, defs: map[*model]string{}, raw: map[string]*pyjson.OrderedMap{},
		choices: map[string][]string{}, collisions: map[string]int{}}
	topKey := g.ref(top)
	schema := deepCopy(g.raw[topKey]).(*pyjson.OrderedMap)

	reachable := map[string]bool{}
	var visit func(v any)
	visit = func(v any) {
		for _, r := range jsonRefs(v) {
			k := strings.TrimPrefix(r, refPrefix)
			if !reachable[k] {
				reachable[k] = true
				visit(g.raw[k])
			}
		}
	}
	visit(schema)
	var keys []string
	for _, m := range g.order {
		if k := g.defs[m]; reachable[k] {
			keys = append(keys, k)
		}
	}
	if len(keys) > 0 {
		defs := pyjson.NewOrderedMap()
		for _, k := range keys {
			defs.Set(k, g.raw[k])
		}
		schema.Set("$defs", defs)
		rm := g.remapping(keys)
		schema = rm.apply(schema).(*pyjson.OrderedMap)
	}
	return sortSchema(schema, "").(*pyjson.OrderedMap)
}

// ref registers m's definition and returns its raw key. A definition is named after the models
// it references, as pydantic names definitions in the order their core schemas were completed.
func (g *generator) ref(m *model) string {
	if k, ok := g.defs[m]; ok {
		return k
	}
	schema := g.modelSchema(m)
	k := g.defsRef(m)
	g.defs[m] = k
	g.order = append(g.order, m)
	g.raw[k] = schema
	return k
}

var (
	refSplit    = regexp.MustCompile(`[\]\[,]`)
	refPrefixRE = regexp.MustCompile(`(?:[^.\[\]]+\.)+([^.\[\]]+)`)
)

func normalizeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return strings.ReplaceAll(b.String(), ".", "__")
}

// splitKeep is re.split with a capturing group: the separators stay as components.
func splitKeep(s string) []string {
	var out []string
	last := 0
	for _, loc := range refSplit.FindAllStringIndex(s, -1) {
		out = append(out, s[last:loc[0]], s[loc[0]:loc[1]])
		last = loc[1]
	}
	return append(out, s[last:])
}

func (g *generator) defsRef(m *model) string {
	id := strconv.Itoa(len(g.order) + 1)
	coreRef := m.module + "." + m.name + ":" + id
	comps := splitKeep(coreRef)
	for i, c := range comps {
		if j := strings.LastIndex(c, ":"); j >= 0 {
			comps[i] = c[:j]
		}
	}
	noID := strings.Join(comps, "")
	for i, c := range comps {
		comps[i] = refPrefixRE.ReplaceAllString(c, "$1")
	}
	short := normalizeName(strings.Join(comps, ""))
	mq := normalizeName(noID)
	g.collisions[mq]++
	occ := strconv.Itoa(g.collisions[mq])
	key := mq + "-Input__" + occ
	g.choices[key] = []string{short, short + "-Input", mq, mq + "-Input", mq + "__" + occ, key}
	return key
}

func (g *generator) modelSchema(m *model) *pyjson.OrderedMap {
	props := pyjson.NewOrderedMap()
	var required []any
	for _, f := range m.fields {
		props.Set(f.name, g.fieldSchema(f))
		if !f.hasDefault && !f.factory {
			required = append(required, f.name)
		}
	}
	s := pyjson.NewOrderedMap()
	s.Set("type", "object")
	s.Set("properties", props)
	if len(required) > 0 {
		s.Set("required", required)
	}
	s.Set("title", m.name)
	if m.doc != "" {
		s.Set("description", m.doc)
	}
	if m.required != nil {
		s.Set("required", toAny(m.required))
	}
	if g.strict {
		all := make([]any, 0, len(m.fields))
		for _, f := range m.fields {
			all = append(all, f.name)
		}
		s.Set("required", all)
		s.Set("additionalProperties", false)
	}
	return s
}

func toAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

func (g *generator) typeSchema(t any) *pyjson.OrderedMap {
	s := pyjson.NewOrderedMap()
	switch t := t.(type) {
	case strType:
		s.Set("type", "string")
		if t.pattern != "" {
			s.Set("pattern", t.pattern)
		}
	case intType:
		s.Set("type", "integer")
	case floatType:
		s.Set("type", "number")
	case boolType:
		s.Set("type", "boolean")
	case dictType:
		s.Set("additionalProperties", true)
		s.Set("type", "object")
	case anyListType:
		s.Set("items", pyjson.NewOrderedMap())
		s.Set("type", "array")
	case literalType:
		if len(t.values) == 1 {
			s.Set("const", t.values[0])
		} else {
			s.Set("enum", toAny(t.values))
		}
		s.Set("type", "string")
	case listType:
		s.Set("type", "array")
		s.Set("items", g.typeSchema(t.item))
	case optType:
		null := pyjson.NewOrderedMap()
		null.Set("type", "null")
		s.Set("anyOf", []any{g.typeSchema(t.inner), null})
	case refType:
		s.Set("$ref", refPrefix+g.ref(t.m))
	default:
		panic(fmt.Sprintf("jsonschema: unknown type %T", t))
	}
	return s
}

func (g *generator) fieldSchema(f *field) *pyjson.OrderedMap {
	s := g.typeSchema(f.typ)
	if f.hasDefault && !(g.strict && f.defaultVal == nil) {
		s.Set("default", f.defaultVal)
	}
	if f.description != nil {
		s.Set("description", *f.description)
	}
	if titled(f.typ) {
		s.Set("title", pyfmt.Strip(strings.ReplaceAll(pyfmt.Title(f.name), "_", " ")))
	}
	return s
}

func titled(t any) bool {
	switch t := t.(type) {
	case refType:
		return false
	case optType:
		return titled(t.inner)
	}
	return true
}

// literal is typing.Literal over values: duplicates collapse to their first occurrence.
func literal(values []string) literalType {
	var out []string
	for _, v := range values {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return literalType{values: out}
}
