// Package jsonschema builds the JSON schemas of the LLM response models: the strict schema a
// strict-mode call sends as response_format, and the provider schema the soft path pastes into
// the system prompt. Both are ordered values rendered byte for byte like the reference server.
package jsonschema

import (
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Schema is one response model's pair of schemas. It is an llm.ResponseFormat.
type Schema struct {
	name     string
	strict   *pyjson.OrderedMap
	provider *pyjson.OrderedMap
	// native is the model's own schema, nil when no provider accepts it.
	native *pyjson.OrderedMap
	// defaults lists the field names of a model whose fields all default to None.
	defaults []string
}

// FormatName is the response model's class name.
func (s *Schema) FormatName() string { return s.name }

// Strict is the strict-subset schema (response_format.json_schema.schema). Callers must not
// modify it.
func (s *Schema) Strict() *pyjson.OrderedMap { return s.strict }

// Provider is the schema for a provider not using the strict subset. Callers must not modify it.
func (s *Schema) Provider() *pyjson.OrderedMap { return s.provider }

// Native is the model's own schema with its numeric bounds, for a provider that converts models
// itself; nil for a model with a tagged union and for a schema given as a plain value. Callers
// must not modify it.
func (s *Schema) Native() *pyjson.OrderedMap { return s.native }

// StrictText is Strict as json.dumps(indent=2, ensure_ascii=False).
func (s *Schema) StrictText() string { return Pretty(s.strict) }

// ProviderText is Provider as json.dumps(indent=2, ensure_ascii=False): the text the soft path
// appends to the system prompt.
func (s *Schema) ProviderText() string { return Pretty(s.provider) }

// DefaultInstance is the model built without arguments, every field null, when every field has a
// null default (only for StructuredResponse; nil otherwise).
func (s *Schema) DefaultInstance() *pyjson.OrderedMap {
	if s.defaults == nil {
		return nil
	}
	out := pyjson.NewOrderedMap()
	for _, n := range s.defaults {
		out.Set(n, nil)
	}
	return out
}

// Pretty is json.dumps(v, indent=2, ensure_ascii=False).
func Pretty(v any) string {
	out, err := pyjson.Dumps(v, pyjson.Options{Indent: pyjson.Spaces(2)})
	if err != nil {
		panic(err)
	}
	return out
}

func fromModel(m *model) *Schema {
	native := generate(m, false)
	return &Schema{
		name:     m.name,
		strict:   StripNumericBounds(StripRefSiblings(generate(m, true))).(*pyjson.OrderedMap),
		provider: StripNumericBounds(native).(*pyjson.OrderedMap),
		native:   native,
	}
}

// FromRaw is a schema given as a plain value (a SchemaFormat): both generators return it as is,
// so the strict schema only loses "$ref" siblings and both lose numeric bounds.
func FromRaw(name string, raw *pyjson.OrderedMap) *Schema {
	return &Schema{
		name:     name,
		strict:   StripNumericBounds(StripRefSiblings(raw)).(*pyjson.OrderedMap),
		provider: StripNumericBounds(raw).(*pyjson.OrderedMap),
	}
}
