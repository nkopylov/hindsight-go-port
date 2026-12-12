package jsonschema

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

const moduleReflectAgent = "hindsight_api.engine.reflect.agent"

type (
	boolType  struct{}
	floatType struct{}
	// dictType is a free-form object: a bare dict annotation.
	dictType struct{}
	// anyListType is a bare list annotation.
	anyListType struct{}
)

// StructuredResponseError is a caller schema the response model cannot be built from: Error() is
// "<exception class>: <message>".
type StructuredResponseError struct{ Class, Msg string }

func (e *StructuredResponseError) Error() string { return e.Class + ": " + e.Msg }

// memberRepr stands for repr() of the BaseModel member a protected field name conflicts with.
// The model_dump functions print a memory address there; the port prints 0x0 (P5-DV-5).
var memberRepr = map[string]string{
	"model_dump":             "<function BaseModel.model_dump at 0x0>",
	"model_dump_json":        "<function BaseModel.model_dump_json at 0x0>",
	"model_validate":         "<bound method BaseModel.model_validate of <class 'pydantic.main.BaseModel'>>",
	"model_validate_json":    "<bound method BaseModel.model_validate_json of <class 'pydantic.main.BaseModel'>>",
	"model_validate_strings": "<bound method BaseModel.model_validate_strings of <class 'pydantic.main.BaseModel'>>",
}

// StructuredResponse is reflect's response model for a caller's response_schema: one model per
// object with declared properties (named StructuredResponse, nested ones after their path),
// required properties without a default and the others defaulting to None.
func StructuredResponse(schema *pyjson.OrderedMap) (*Schema, error) {
	m, err := structuredModel(schema, "StructuredResponse")
	if err != nil {
		return nil, err
	}
	s := fromModel(m)
	defaults := []string{}
	for _, f := range m.fields {
		if !f.hasDefault {
			return s, nil
		}
		defaults = append(defaults, f.name)
	}
	s.defaults = defaults
	return s, nil
}

func fromPyval(err error) error {
	if e, ok := err.(*pyval.Exception); ok {
		return &StructuredResponseError{Class: e.Class, Msg: e.Msg}
	}
	return err
}

func structuredType(fs *pyjson.OrderedMap, name string) (any, error) {
	jsonType, ok := fs.Get("type")
	if !ok {
		jsonType = "string"
	}
	switch jsonType {
	case "object":
		props, _ := fs.Get("properties")
		if pm, ok := props.(*pyjson.OrderedMap); ok && pm.Len() > 0 {
			m, err := structuredModel(fs, name)
			if err != nil {
				return nil, err
			}
			return refType{m}, nil
		}
		return dictType{}, nil
	case "array":
		items, _ := fs.Get("items")
		if im, ok := items.(*pyjson.OrderedMap); ok {
			it, err := structuredType(im, name+"Item")
			if err != nil {
				return nil, err
			}
			return listType{it}, nil
		}
		return anyListType{}, nil
	case "integer":
		return intType{}, nil
	case "number":
		return floatType{}, nil
	case "boolean":
		return boolType{}, nil
	}
	return strType{}, nil
}

func structuredModel(schema *pyjson.OrderedMap, name string) (*model, error) {
	props, ok := schema.Get("properties")
	if !ok {
		props = pyjson.NewOrderedMap()
	}
	req, ok := schema.Get("required")
	if !ok {
		req = []any{}
	}
	items, err := pyval.Iter(req)
	if err != nil {
		return nil, fromPyval(err)
	}
	required := map[string]bool{}
	for _, it := range items {
		if err := pyval.Hashable(it); err != nil {
			return nil, fromPyval(err)
		}
		if s, ok := it.(string); ok {
			required[s] = true
		}
	}
	pm, ok := props.(*pyjson.OrderedMap)
	if !ok {
		return nil, &StructuredResponseError{Class: "AttributeError",
			Msg: "'" + pyval.TypeName(props) + "' object has no attribute 'items'"}
	}
	m := &model{name: name, module: moduleReflectAgent}
	var names []string
	for fname, fv := range pm.All() {
		fs, ok := fv.(*pyjson.OrderedMap)
		if !ok {
			fs = pyjson.NewOrderedMap()
		}
		typ, err := structuredType(fs, name+"_"+fname)
		if err != nil {
			return nil, err
		}
		names = append(names, fname)
		if strings.HasPrefix(fname, "_") {
			continue
		}
		f := &field{name: fname, typ: typ}
		if !required[fname] {
			f.hasDefault = true
		}
		m.fields = append(m.fields, f)
	}
	if required["model_config"] && slices.Contains(names, "model_config") {
		return nil, &StructuredResponseError{Class: "TypeError", Msg: "'ellipsis' object is not iterable"}
	}
	if err := checkStructuredNames(name, names); err != nil {
		return nil, err
	}
	return m, nil
}

// checkStructuredNames is create_model's refusal of a model, in pydantic's order.
func checkStructuredNames(name string, fields []string) error {
	for _, f := range fields {
		if f == "__root__" {
			return &StructuredResponseError{Class: "PydanticUserError",
				Msg: "To define root models, use `pydantic.RootModel` rather than a field called '__root__'"}
		}
	}
	if strings.Contains(name, "\x00") {
		return &StructuredResponseError{Class: "ValueError", Msg: "type name must not contain null characters"}
	}
	for _, f := range fields {
		if f == "model_config" {
			return &StructuredResponseError{Class: "PydanticUserError",
				Msg: "`model_config` cannot be used as a model field name. Use `model_config` for model configuration.\n\n" +
					"For further information visit https://errors.pydantic.dev/2.14/u/model-config-invalid-field-name"}
		}
	}
	for _, f := range fields {
		if r, ok := memberRepr[f]; ok {
			ns := "model_dump"
			if strings.HasPrefix(f, "model_validate") {
				ns = "model_validate"
			}
			return &StructuredResponseError{Class: "ValueError",
				Msg: fmt.Sprintf("Field '%s' conflicts with member %s of protected namespace '%s'.", f, r, ns)}
		}
	}
	return nil
}
