// Package binding turns a routed request into the values a handler runs with, the way FastAPI 0.165
// and pydantic 2.14 do it: unknown-parameter detection, body reading and JSON parsing, the
// dependency order, query/path/header/body extraction, lax validation against each parameter's
// pydantic core schema (bindspec.json, written by tools/bindgen) and the 422 document.
package binding

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"
)

//go:embed bindspec.json
var specJSON []byte

// Schema is one node of a pydantic core schema as tools/bindgen dumps it.
type Schema struct {
	Type            string          `json:"type"`
	Schema          *Schema         `json:"schema"`
	Default         json.RawMessage `json:"default"`
	DefaultFactory  string          `json:"default_factory"`
	ValidateDefault bool            `json:"validate_default"`
	Cls             string          `json:"cls"`
	Ref             string          `json:"ref"`
	SchemaRef       string          `json:"schema_ref"`
	Config          map[string]any  `json:"config"`
	Fields          []*Field        `json:"fields"`
	ModelName       string          `json:"model_name"`
	ExtraBehavior   string          `json:"extra_behavior"`
	ItemsSchema     *Schema         `json:"items_schema"`
	KeysSchema      *Schema         `json:"keys_schema"`
	ValuesSchema    *Schema         `json:"values_schema"`
	MinLength       *int            `json:"min_length"`
	MaxLength       *int            `json:"max_length"`
	Ge              json.RawMessage `json:"ge"`
	Gt              json.RawMessage `json:"gt"`
	Le              json.RawMessage `json:"le"`
	Lt              json.RawMessage `json:"lt"`
	Strict          bool            `json:"strict"`
	StripWhitespace bool            `json:"strip_whitespace"`
	ToLower         bool            `json:"to_lower"`
	ToUpper         bool            `json:"to_upper"`
	Expected        []any           `json:"expected"`
	Members         []any           `json:"members"`
	SubType         string          `json:"sub_type"`
	Choices         []Choice        `json:"choices"`
	Discriminator   any             `json:"discriminator"`
	Mode            string          `json:"mode"`
	Function        *Function       `json:"function"`
}

// Field is a model-field node with its name.
type Field struct {
	Name            string  `json:"name"`
	Type            string  `json:"type"`
	Schema          *Schema `json:"schema"`
	ValidationAlias any     `json:"validation_alias"`
	// SerializationAlias is the dump key when the model's config serializes by alias.
	SerializationAlias string `json:"serialization_alias"`
}

// Choice is a union member and its optional label; Tag is a tagged-union member's tag.
type Choice struct {
	Label  string  `json:"label"`
	Schema *Schema `json:"schema"`
	Tag    any     `json:"tag"`
}

// Function names a validator function; Cap is trim_to's cap.
type Function struct {
	Type string `json:"type"`
	Name string `json:"name"`
	Cap  *int64 `json:"cap"`
	// FieldName is the model field a with-info validator runs on (ValidationInfo.field_name).
	FieldName string `json:"-"`
}

// Param is one FastAPI parameter: location, the (validation alias, request key) pairs in
// preference order, and its schema.
type Param struct {
	In              string          `json:"in"`
	Name            string          `json:"name"`
	Aliases         [][2]string     `json:"aliases"`
	Required        bool            `json:"required"`
	Default         json.RawMessage `json:"default"`
	ValidateDefault bool            `json:"validate_default"`
	Sequence        bool            `json:"sequence"`
	Form            bool            `json:"form"`
	File            bool            `json:"file"`
	Embed           bool            `json:"embed"`
	ParamModel      bool            `json:"param_model"`
	Schema          *Schema         `json:"schema"`
}

// Dependant is a FastAPI dependant: its sub-dependencies (solved first), own parameters and body.
type Dependant struct {
	Call       string       `json:"call"`
	Params     []*Param     `json:"params"`
	Deps       []*Dependant `json:"deps"`
	Body       []*Param     `json:"body"`
	SingleBody bool         `json:"single_body"`
}

// RouteSpec is what FastAPI binds for one route (Index as in httpapi.Routes).
type RouteSpec struct {
	Index          int        `json:"index"`
	Name           string     `json:"name"`
	Path           string     `json:"path"`
	Methods        []string   `json:"methods"`
	ReportsUnknown bool       `json:"reports_unknown"`
	KnownQuery     []string   `json:"known_query"`
	PathParams     []string   `json:"path_params"`
	KnownBody      []string   `json:"known_body"`
	BodyForm       bool       `json:"body_form"`
	HasBody        bool       `json:"has_body"`
	EmbedBody      bool       `json:"embed_body"`
	Dependant      *Dependant `json:"dependant"`

	knownQuery, pathParams, knownBody map[string]bool
}

type specFile struct {
	Routes      []*RouteSpec       `json:"routes"`
	Definitions map[string]*Schema `json:"definitions"`
}

var (
	loadOnce sync.Once
	spec     *specFile
	byIndex  map[int]*RouteSpec
	loadErr  error
)

func load() {
	var f specFile
	if loadErr = json.Unmarshal(specJSON, &f); loadErr != nil {
		return
	}
	byIndex = make(map[int]*RouteSpec, len(f.Routes))
	for _, r := range f.Routes {
		r.knownQuery, r.pathParams = set(r.KnownQuery), set(r.PathParams)
		if r.KnownBody != nil {
			r.knownBody = set(r.KnownBody)
		}
		byIndex[r.Index] = r
	}
	spec = &f
}

func set(names []string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// Route returns the binding of the route with this index in httpapi.Routes.
func Route(index int) (*RouteSpec, error) {
	loadOnce.Do(load)
	if loadErr != nil {
		return nil, loadErr
	}
	r, ok := byIndex[index]
	if !ok {
		return nil, fmt.Errorf("binding: route %d has no binding spec", index)
	}
	return r, nil
}

func definition(ref string) *Schema {
	return spec.Definitions[ref]
}
