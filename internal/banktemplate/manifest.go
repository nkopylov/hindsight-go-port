// Package banktemplate is the bank template manifest (version "1"): parsing and validation with the
// reference's error texts, applying a manifest to a bank (import and the server default template),
// and exporting a bank as a manifest.
package banktemplate

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// CurrentVersion is the manifest schema version this server writes and accepts at most.
const CurrentVersion = "1"

// RetainExtractionModes are the accepted retain_extraction_mode values.
var RetainExtractionModes = []string{"concise", "verbose", "custom", "verbatim", "chunks"}

// RetainChunkingModes are the accepted retain_chunking values.
var RetainChunkingModes = []string{"fixed", "scan"}

//go:generate sh -c "cd ../.. && PYTHONHASHSEED=0 .venv-ref/bin/python -P -s internal/banktemplate/gen_schema.py > internal/banktemplate/schema.json"
//go:embed schema.json
var schemaJSON []byte

type schemaFile struct {
	Models      map[string]*binding.Schema `json:"models"`
	Definitions map[string]json.RawMessage `json:"definitions"`
}

var (
	schemasOnce sync.Once
	schemas     *schemaFile
	schemasErr  error
)

func loadSchemas() (*schemaFile, error) {
	schemasOnce.Do(func() {
		var f schemaFile
		if schemasErr = json.Unmarshal(schemaJSON, &f); schemasErr == nil {
			schemas = &f
		}
	})
	return schemas, schemasErr
}

func modelSchema(name string) (*binding.Schema, error) {
	f, err := loadSchemas()
	if err != nil {
		return nil, err
	}
	s, ok := f.Models[name]
	if !ok {
		return nil, fmt.Errorf("banktemplate: no schema for %s", name)
	}
	return s, nil
}

// fieldSchema is the type of a model field, past its default and nullable wrappers.
func fieldSchema(s *binding.Schema, name string) *binding.Schema {
	for s != nil && s.Type != "model-fields" {
		s = s.Schema
	}
	if s == nil {
		return nil
	}
	for _, f := range s.Fields {
		if f.Name == name {
			t := f.Schema
			for t != nil && (t.Type == "default" || t.Type == "nullable") {
				t = t.Schema
			}
			return t
		}
	}
	return nil
}

// MentalModel is one mental model of a manifest.
type MentalModel struct {
	ID          string
	Name        string
	SourceQuery string
	Tags        []string
	MaxTokens   int64
	// Trigger is the validated MentalModelTrigger; TriggerDump its model_dump.
	Trigger     *binding.Model
	TriggerDump *pyjson.OrderedMap
}

// Directive is one directive of a manifest.
type Directive struct {
	Name     string
	Content  string
	Priority int64
	IsActive bool
	Tags     []string
}

// Manifest is a validated manifest. Bank is nil when the manifest has no bank key; MentalModels
// and Directives are nil when omitted and empty (non-nil) when given as [].
type Manifest struct {
	Version      string
	Bank         *binding.Model
	MentalModels []MentalModel
	Directives   []Directive
}

// ConfigUpdates is the bank config the manifest sets: every bank field that is not None, without
// the deprecated knowledge_page_default_trigger; nil without a bank.
func (m *Manifest) ConfigUpdates() *pyjson.OrderedMap {
	if m.Bank == nil {
		return nil
	}
	return configUpdates(m.Bank)
}

func configUpdates(bank *binding.Model) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range bank.Dump().All() {
		if k == "knowledge_page_default_trigger" || v == nil {
			continue
		}
		out.Set(k, v)
	}
	return out
}

// SchemaError is a manifest pydantic refused: each error as "<loc>: <msg>".
type SchemaError struct{ Errors []string }

func (e *SchemaError) Error() string {
	return "Template schema validation failed: " + strings.Join(e.Errors, "; ")
}

// Parse validates raw (decoded JSON) as BankTemplateManifest.model_validate does.
func Parse(raw any) (*Manifest, error) {
	s, err := modelSchema("BankTemplateManifest")
	if err != nil {
		return nil, err
	}
	out, err := binding.Validate(s, raw)
	var ve *binding.ValidationError
	if errors.As(err, &ve) {
		return nil, &SchemaError{Errors: ve.Messages()}
	}
	if err != nil {
		return nil, err
	}
	return fromModel(out.(*binding.Model)), nil
}

func get(m *binding.Model, name string) any {
	v, _ := m.Fields.Get(name)
	return v
}

func str(m *binding.Model, name string) string {
	s, _ := get(m, name).(string)
	return s
}

func intOf(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case *big.Int:
		return x.Int64()
	}
	return 0
}

func strList(v any) []string {
	l, _ := v.([]any)
	out := make([]string, 0, len(l))
	for _, e := range l {
		s, _ := e.(string)
		out = append(out, s)
	}
	return out
}

func fromModel(mm *binding.Model) *Manifest {
	m := &Manifest{Version: str(mm, "version")}
	if b, ok := get(mm, "bank").(*binding.Model); ok {
		m.Bank = b
	}
	if l, ok := get(mm, "mental_models").([]any); ok {
		m.MentalModels = make([]MentalModel, 0, len(l))
		for _, e := range l {
			x := e.(*binding.Model)
			t, _ := get(x, "trigger").(*binding.Model)
			m.MentalModels = append(m.MentalModels, MentalModel{
				ID: str(x, "id"), Name: str(x, "name"), SourceQuery: str(x, "source_query"),
				Tags: strList(get(x, "tags")), MaxTokens: intOf(get(x, "max_tokens")),
				Trigger: t, TriggerDump: t.Dump(),
			})
		}
	}
	if l, ok := get(mm, "directives").([]any); ok {
		m.Directives = make([]Directive, 0, len(l))
		for _, e := range l {
			x := e.(*binding.Model)
			active, _ := get(x, "is_active").(bool)
			m.Directives = append(m.Directives, Directive{
				Name: str(x, "name"), Content: str(x, "content"), Priority: intOf(get(x, "priority")),
				IsActive: active, Tags: strList(get(x, "tags")),
			})
		}
	}
	return m
}

// Validate is validate_bank_template: the checks beyond the schema, as error strings.
func Validate(m *Manifest) []string {
	var errs []string
	if m.Bank != nil {
		mode, hasMode := get(m.Bank, "retain_extraction_mode").(string)
		if hasMode && !contains(RetainExtractionModes, mode) {
			errs = append(errs, fmt.Sprintf("bank.retain_extraction_mode: must be one of %s, got '%s'", tupleRepr(RetainExtractionModes), mode))
		}
		if c, ok := get(m.Bank, "retain_chunking").(string); ok && !contains(RetainChunkingModes, c) {
			errs = append(errs, fmt.Sprintf("bank.retain_chunking: must be one of %s, got '%s'", tupleRepr(RetainChunkingModes), c))
		}
		if ci, _ := get(m.Bank, "retain_custom_instructions").(string); ci != "" && (!hasMode || mode != "custom") {
			errs = append(errs, "bank.retain_custom_instructions: requires retain_extraction_mode='custom'")
		}
	}
	seenIDs := map[string]bool{}
	for i, mm := range m.MentalModels {
		if pyfmt.Strip(mm.Name) == "" {
			errs = append(errs, fmt.Sprintf("mental_models[%d].name: must not be empty", i))
		}
		if pyfmt.Strip(mm.SourceQuery) == "" {
			errs = append(errs, fmt.Sprintf("mental_models[%d].source_query: must not be empty", i))
		}
		if seenIDs[mm.ID] {
			errs = append(errs, fmt.Sprintf("mental_models[%d].id: duplicate id '%s'", i, mm.ID))
		}
		seenIDs[mm.ID] = true
	}
	seenNames := map[string]bool{}
	for i, d := range m.Directives {
		if pyfmt.Strip(d.Name) == "" {
			errs = append(errs, fmt.Sprintf("directives[%d].name: must not be empty", i))
		}
		if pyfmt.Strip(d.Content) == "" {
			errs = append(errs, fmt.Sprintf("directives[%d].content: must not be empty", i))
		}
		if seenNames[d.Name] {
			errs = append(errs, fmt.Sprintf("directives[%d].name: duplicate name '%s'", i, d.Name))
		}
		seenNames[d.Name] = true
	}
	return errs
}

func contains(l []string, s string) bool {
	for _, e := range l {
		if e == s {
			return true
		}
	}
	return false
}

func tupleRepr(l []string) string {
	r := pyval.ReprStrings(l)
	return "(" + r[1:len(r)-1] + ")"
}

// ParseBody is the import route's parse step on a request body: json.loads, the schema, then
// Validate. Every refusal is a 400 (*engine.ErrValue) with the reference's detail.
func ParseBody(body []byte) (*Manifest, error) {
	raw, err := pyjson.Loads(body)
	if err != nil {
		msg := err.Error()
		var pe *pyjson.Error
		if errors.As(err, &pe) {
			msg = pe.Msg
		}
		return nil, &engine.ErrValue{Msg: msg}
	}
	m, err := Parse(raw)
	var se *SchemaError
	if errors.As(err, &se) {
		return nil, &engine.ErrValue{Msg: se.Error()}
	}
	if err != nil {
		return nil, err
	}
	if errs := Validate(m); len(errs) > 0 {
		return nil, &engine.ErrValue{Msg: "Template validation failed: " + strings.Join(errs, "; ")}
	}
	return m, nil
}

// DryRun is the import response of a dry run: nothing applied, every resource listed as created.
func DryRun(bankID string, m *Manifest) *ImportResult {
	r := &ImportResult{BankID: bankID, ConfigApplied: m.Bank != nil, DryRun: true}
	for _, mm := range m.MentalModels {
		r.MentalModelsCreated = append(r.MentalModelsCreated, mm.ID)
	}
	for _, d := range m.Directives {
		r.DirectivesCreated = append(r.DirectivesCreated, d.Name)
	}
	return r
}

// ImportResult is BankTemplateImportResponse.
type ImportResult struct {
	BankID              string
	ConfigApplied       bool
	MentalModelsCreated []string
	MentalModelsUpdated []string
	DirectivesCreated   []string
	DirectivesUpdated   []string
	OperationIDs        []string
	DryRun              bool
}

func anyList(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}

// JSON is the response body in field order.
func (r *ImportResult) JSON() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("bank_id", r.BankID)
	m.Set("config_applied", r.ConfigApplied)
	m.Set("mental_models_created", anyList(r.MentalModelsCreated))
	m.Set("mental_models_updated", anyList(r.MentalModelsUpdated))
	m.Set("directives_created", anyList(r.DirectivesCreated))
	m.Set("directives_updated", anyList(r.DirectivesUpdated))
	m.Set("operation_ids", anyList(r.OperationIDs))
	m.Set("dry_run", r.DryRun)
	return m
}
