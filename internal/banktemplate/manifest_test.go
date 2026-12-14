package banktemplate

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// The template schemas name definitions of the binding spec; both are dumps of the same classes.
func TestDefinitionsMatchBindingSpec(t *testing.T) {
	f, err := loadSchemas()
	if err != nil {
		t.Fatal(err)
	}
	for ref, raw := range f.Definitions {
		d := binding.Definition(ref)
		if d == nil {
			t.Fatalf("binding spec has no definition %s", ref)
		}
		var mine binding.Schema
		if err := json.Unmarshal(raw, &mine); err != nil {
			t.Fatal(err)
		}
		a, _ := json.Marshal(&mine)
		b, _ := json.Marshal(d)
		if string(a) != string(b) {
			t.Errorf("definition %s differs from the binding spec", ref)
		}
	}
}

func detail(t *testing.T, body string) string {
	t.Helper()
	_, err := ParseBody([]byte(body))
	var ve *engine.ErrValue
	if !errors.As(err, &ve) {
		t.Fatalf("%s: want a 400, got %v", body, err)
	}
	return ve.Msg
}

func TestParseBodyRefusals(t *testing.T) {
	for _, c := range []struct{ body, want string }{
		{``, "Expecting value: line 1 column 1 (char 0)"},
		{`[]`, "Template schema validation failed: : Input should be a valid dictionary or instance of BankTemplateManifest"},
		{`{"version": "2"}`, "Template schema validation failed: version: Value error, version '2' is not supported by this server (max supported: 1). Please upgrade Hindsight."},
		{`{"version": "x"}`, "Template schema validation failed: version: Value error, version must be a numeric string, got 'x'"},
		{`{"version": "0"}`, "Template schema validation failed: version: Value error, version must be >= 1"},
		{`{"version": "1", "mental_models": [{"id": "a", "name": "n", "source_query": "q"}, {"id": "a", "name": "n", "source_query": "q"}]}`,
			"Template schema validation failed: mental_models: Value error, Duplicate mental model ids: ['a']"},
		{`{"version": "1", "bank": {"retain_extraction_mode": "bogus", "retain_custom_instructions": "x"}}`,
			"Template validation failed: bank.retain_extraction_mode: must be one of ('concise', 'verbose', 'custom', 'verbatim', 'chunks'), got 'bogus'; bank.retain_custom_instructions: requires retain_extraction_mode='custom'"},
		{`{"version": "1", "directives": [{"name": " ", "content": ""}]}`,
			"Template validation failed: directives[0].name: must not be empty; directives[0].content: must not be empty"},
	} {
		if got := detail(t, c.body); got != c.want {
			t.Errorf("%s\n got %q\nwant %q", c.body, got, c.want)
		}
	}
}

func TestConfigUpdatesSyncDeprecatedTrigger(t *testing.T) {
	m, err := ParseBody([]byte(`{"version": "1", "bank": {"knowledge_page_default_trigger": {"refresh_cron": "0 * * * *"}, "disposition_empathy": 4}}`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := pyjson.Dumps(m.ConfigUpdates(), pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"disposition_empathy": 4, "page_default_trigger": {"refresh_cron": "0 * * * *"}}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	if bank := m.Bank.Dump(); !strings.Contains(mustDump(t, bank), `"knowledge_page_default_trigger": {"refresh_cron": "0 * * * *"}`) {
		t.Errorf("deprecated key not kept in the dump: %s", mustDump(t, bank))
	}
}

func mustDump(t *testing.T, v any) string {
	t.Helper()
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPyEqual(t *testing.T) {
	a := pyjson.NewOrderedMap()
	a.Set("x", int64(1))
	a.Set("y", []any{true, "s"})
	b := pyjson.NewOrderedMap()
	b.Set("y", []any{int64(1), "s"})
	b.Set("x", 1.0)
	if !pyEqual(a, b) {
		t.Error("1 == 1.0 == True and key order must not matter")
	}
	b.Set("x", "1")
	if pyEqual(a, b) {
		t.Error(`1 != "1"`)
	}
}
