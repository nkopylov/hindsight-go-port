// Package transfer moves documents and whole banks between banks as ZIP archives without
// embeddings or database ids, in Hindsight's archive format.
package transfer

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// SchemaVersion is the archive layout this package writes and reads.
const SchemaVersion = 1

var historyTables = []string{"audit_log", "llm_requests"}

// Scope is which slices of a bank an archive carries: its memories with everything derived from
// them, its configuration (the bank row, directives and webhooks), and its operational history.
type Scope struct {
	Data, BankConfig, History bool
}

func (s Scope) check() error {
	if s == (Scope{}) {
		return &engine.ErrValue{Msg: "A transfer must include at least one of data, bank_config or history"}
	}
	return nil
}

type manifest struct {
	SchemaVersion   int64
	SourceBankID    string
	ArchiveType     string
	IncludesHistory bool
	Scope           *Scope
	// Decoded: JSON columns of the row files hold values, not JSON text.
	Decoded bool
}

func (m *manifest) scope() Scope {
	if m.Scope == nil {
		return Scope{Data: true, BankConfig: true, History: m.IncludesHistory}
	}
	return *m.Scope
}

type fact struct {
	Text              string
	SourceID          *string
	FactType          string
	Context           *string
	EventDate         *pyiso.Zoned
	OccurredStart     *pyiso.Zoned
	OccurredEnd       *pyiso.Zoned
	MentionedAt       *pyiso.Zoned
	Metadata          *pyjson.OrderedMap
	Tags              []string
	ObservationScopes any
	ChunkIndex        *int64
	Entities          []string
	CausalRelations   []extract.CausalRelation
	CreatedAt         *time.Time
	ConsolidatedAt    *time.Time
	FailedAt          *time.Time
}

type chunk struct {
	Index int64
	Text  string
}

type document struct {
	ID           string
	OriginalText *string
	RetainParams *pyjson.OrderedMap
	Tags         []string
	CreatedAt    *time.Time
	Chunks       []chunk
	Facts        []*fact
}

type factRef struct {
	DocumentID string
	Index      int64
}

type observation struct {
	SourceID          *string
	Text              string
	CreatedAt         *time.Time
	Tags              []string
	EventDate         *pyiso.Zoned
	OccurredStart     *pyiso.Zoned
	OccurredEnd       *pyiso.Zoned
	MentionedAt       *pyiso.Zoned
	ObservationScopes any
	ProofCount        int64
	Sources           []factRef
}

type page struct {
	ID            string
	ParentID      *string
	Kind          string
	Name          string
	MentalModelID *string
	SortOrder     int64
	Managed       bool
	CreatedAt     *time.Time
	UpdatedAt     *time.Time
}

type attachment struct {
	DocumentID string
	Hash       string
	ShortID    string
	MediaType  string
	ByteSize   int64
	Kind       string
	Filename   *string
	CreatedAt  *time.Time
	Entry      string
}

//go:generate sh -c "cd ../.. && PYTHONHASHSEED=0 .venv-ref/bin/python -P -s internal/transfer/gen_schema.py > internal/transfer/schema.json"
//go:embed schema.json
var schemaJSON []byte

var loadModels = sync.OnceValues(func() (map[string]*binding.Schema, error) {
	var f struct {
		Models map[string]*binding.Schema `json:"models"`
	}
	err := json.Unmarshal(schemaJSON, &f)
	return f.Models, err
})

// jsonMessages are the pydantic messages that differ for JSON input.
var jsonMessages = map[string]string{"model_type": "Input should be an object", "dict_type": "Input should be an object",
	"list_type": "Input should be a valid array"}

// validate is Model.model_validate(v); jsonInput gives the messages of model_validate_json.
func validate(model string, v any, jsonInput bool) (fields, error) {
	models, err := loadModels()
	if err != nil {
		return fields{}, err
	}
	out, err := binding.Validate(models[model], v)
	var ve *binding.ValidationError
	if errors.As(err, &ve) {
		pe := &pyerrors.ValidationError{Title: model}
		for _, d := range ve.Errors {
			if msg := jsonMessages[d.Type]; jsonInput && msg != "" {
				d.Msg = msg
			}
			pe.Errors = append(pe.Errors, pyerrors.LineError{Loc: d.Loc, Type: d.Type, Msg: d.Msg, Input: pyval.ToFmt(d.Input)})
		}
		return fields{}, pe
	}
	if err != nil {
		return fields{}, err
	}
	return fields{out.(*binding.Model).Fields}, nil
}

// validateJSON is Model.model_validate_json(data).
func validateJSON(model string, data []byte) (fields, error) {
	if msg := pyjson.JiterError(string(data)); msg != "" {
		return fields{}, &pyerrors.ValidationError{Title: model,
			Errors: []pyerrors.LineError{{Type: "json_invalid", Msg: "Invalid JSON: " + msg, Input: data}}}
	}
	v, err := pyjson.Loads(data)
	if err != nil {
		return fields{}, err
	}
	return validate(model, v, true)
}

// fields reads a validated model.
type fields struct{ m *pyjson.OrderedMap }

func (f fields) get(k string) any { v, _ := f.m.Get(k); return v }

func (f fields) str(k string) string { s, _ := f.get(k).(string); return s }

func (f fields) strPtr(k string) *string {
	if s, ok := f.get(k).(string); ok {
		return &s
	}
	return nil
}

// integer clamps a number no column or index can hold to one that is refused there.
func (f fields) integer(k string) int64 {
	switch n := f.get(k).(type) {
	case int64:
		return n
	case *big.Int:
		return int64(n.Sign()) << 62
	}
	return 0
}

func (f fields) boolean(k string) bool { b, _ := f.get(k).(bool); return b }

func (f fields) strs(k string) []string {
	l, _ := f.get(k).([]any)
	out := make([]string, len(l))
	for i, v := range l {
		out[i], _ = v.(string)
	}
	return out
}

func (f fields) models(k string) []fields {
	l, _ := f.get(k).([]any)
	out := make([]fields, len(l))
	for i, v := range l {
		out[i] = fields{v.(*binding.Model).Fields}
	}
	return out
}

func (f fields) zoned(k string) *pyiso.Zoned {
	d, ok := f.get(k).(binding.DateTime)
	if !ok {
		return nil
	}
	p, err := pyiso.FromISOFormat(d.JSON())
	if err != nil {
		return nil
	}
	return &pyiso.Zoned{DateTime: p}
}

// finite is finite_utc: a placeholder date is unknown and a naive one is in UTC.
func (f fields) finite(k string) *pyiso.Zoned {
	z := f.zoned(k)
	if z == nil || pyiso.IsPlaceholderDate(z.DateTime) {
		return nil
	}
	z.Aware = true
	return z
}

func (f fields) time(k string) *time.Time {
	z := f.zoned(k)
	if z == nil {
		return nil
	}
	z.Aware = true
	t := z.Time()
	return &t
}

func decodeManifest(data []byte) (*manifest, error) {
	f, err := validateJSON("TransferManifest", data)
	if err != nil {
		return nil, err
	}
	m := &manifest{SchemaVersion: f.integer("schema_version"), SourceBankID: f.str("source_bank_id"), ArchiveType: f.str("archive_type"),
		IncludesHistory: f.boolean("includes_history"), Decoded: f.str("bank_rows_json_encoding") != "serialized"}
	if s, ok := f.get("scope").(*binding.Model); ok {
		sf := fields{s.Fields}
		m.Scope = &Scope{Data: sf.boolean("data"), BankConfig: sf.boolean("bank_config"), History: sf.boolean("history")}
	}
	if m.SchemaVersion != SchemaVersion {
		return nil, &engine.ErrValue{Msg: fmt.Sprintf("Unsupported transfer archive schema version %v (this build supports %d)",
			f.get("schema_version"), SchemaVersion)}
	}
	return m, nil
}

func decodeDocument(data []byte) (*document, error) {
	f, err := validateJSON("TransferDocument", data)
	if err != nil {
		return nil, err
	}
	d := &document{ID: f.str("id"), OriginalText: f.strPtr("original_text"), Tags: f.strs("tags"), CreatedAt: f.time("created_at")}
	d.RetainParams, _ = f.get("retain_params").(*pyjson.OrderedMap)
	for _, c := range f.models("chunks") {
		d.Chunks = append(d.Chunks, chunk{Index: c.integer("chunk_index"), Text: c.str("chunk_text")})
	}
	for _, x := range f.models("facts") {
		o := &fact{Text: x.str("text"), SourceID: x.strPtr("source_id"), FactType: x.str("fact_type"), Context: x.strPtr("context"),
			EventDate: x.finite("event_date"), OccurredStart: x.finite("occurred_start"), OccurredEnd: x.finite("occurred_end"),
			MentionedAt: x.finite("mentioned_at"), Tags: x.strs("tags"), ObservationScopes: x.get("observation_scopes"),
			Entities: x.strs("entities"), CreatedAt: x.time("created_at"), ConsolidatedAt: x.time("consolidated_at"),
			FailedAt: x.time("consolidation_failed_at")}
		o.Metadata, _ = x.get("metadata").(*pyjson.OrderedMap)
		if x.get("chunk_index") != nil {
			n := x.integer("chunk_index")
			o.ChunkIndex = &n
		}
		for _, r := range x.models("causal_relations") {
			o.CausalRelations = append(o.CausalRelations,
				extract.CausalRelation{RelationType: r.str("relation_type"), TargetFactIndex: int(r.integer("target_fact_index"))})
		}
		d.Facts = append(d.Facts, o)
	}
	return d, nil
}

func decodeObservation(v any) (*observation, error) {
	f, err := validate("TransferObservation", v, false)
	if err != nil {
		return nil, err
	}
	o := &observation{SourceID: f.strPtr("source_id"), Text: f.str("text"), CreatedAt: f.time("created_at"), Tags: f.strs("tags"),
		EventDate: f.finite("event_date"), OccurredStart: f.finite("occurred_start"), OccurredEnd: f.finite("occurred_end"),
		MentionedAt: f.finite("mentioned_at"), ObservationScopes: f.get("observation_scopes"), ProofCount: f.integer("proof_count")}
	for _, s := range f.models("sources") {
		o.Sources = append(o.Sources, factRef{DocumentID: s.str("document_id"), Index: s.integer("fact_index")})
	}
	return o, nil
}

func decodePage(v any) (*page, error) {
	f, err := validate("TransferPage", v, false)
	if err != nil {
		return nil, err
	}
	return &page{ID: f.str("id"), ParentID: f.strPtr("parent_id"), Kind: f.str("kind"), Name: f.str("name"),
		MentalModelID: f.strPtr("mental_model_id"), SortOrder: f.integer("sort_order"), Managed: f.boolean("managed"),
		CreatedAt: f.time("created_at"), UpdatedAt: f.time("updated_at")}, nil
}

func decodeAttachment(v any) (*attachment, error) {
	f, err := validate("TransferAttachment", v, false)
	if err != nil {
		return nil, err
	}
	return &attachment{DocumentID: f.str("document_id"), Hash: f.str("attachment_hash"), ShortID: f.str("short_id"),
		MediaType: f.str("media_type"), ByteSize: f.integer("byte_size"), Kind: f.str("kind"), Filename: f.strPtr("filename"),
		CreatedAt: f.time("created_at"), Entry: f.str("entry")}, nil
}

// object builds an ordered JSON object from alternating keys and values.
func object(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func dateJSON(v any) any {
	if t, ok := v.(time.Time); ok {
		return pg.PydanticDatetime(t)
	}
	return nil
}

// finiteJSON is dateJSON after finite_utc.
func finiteJSON(v any) any {
	if t, ok := v.(time.Time); ok && t.Year() != 1 && t.Year() != 9999 {
		return dateJSON(v)
	}
	return nil
}

// standaloneModels are the mental model rows no page is backed by.
func standaloneModels(rows []*pyjson.OrderedMap, backing map[string]bool) ([]*pyjson.OrderedMap, error) {
	var out []*pyjson.OrderedMap
	for _, r := range rows {
		id, ok := r.Get("id")
		if !ok {
			return nil, errors.New("'id'")
		}
		if !backing[pyStr(id)] {
			out = append(out, r)
		}
	}
	return out, nil
}

// pyStr is str(v) of a JSON value.
func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyval.Repr(v)
}
