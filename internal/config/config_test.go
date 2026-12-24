package config

import (
	"bytes"
	"errors"
	"log/slog"
	"math"
	"slices"
	"strings"
	"testing"
)

func TestLegacyMaxSlotsWarning(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}})))
	defer slog.SetDefault(prev)
	c, err := Parse([]string{"HINDSIGHT_API_WORKER_CONSOLIDATION_MAX_SLOTS=1"})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Static.WorkerSlotReservations["consolidation"]; got != 1 {
		t.Errorf("reservation = %d, want 1", got)
	}
	want := `level=WARN msg="HINDSIGHT_API_WORKER_CONSOLIDATION_MAX_SLOTS is deprecated and will be removed in a future release. ` +
		`Despite its name it reserves a *minimum* (floor), not a maximum. Rename it to HINDSIGHT_API_WORKER_CONSOLIDATION_RESERVED_SLOTS."` + "\n"
	if buf.String() != want {
		t.Errorf("log:\n%s\nwant:\n%s", buf.String(), want)
	}
	buf.Reset()
	if _, err := Parse([]string{"HINDSIGHT_API_WORKER_CONSOLIDATION_RESERVED_SLOTS=1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse([]string{"HINDSIGHT_API_WORKER_CONSOLIDATION_RESERVED_SLOTS=1", "HINDSIGHT_API_WORKER_CONSOLIDATION_MAX_SLOTS=1"}); err == nil {
		t.Error("both set: no error")
	}
	if buf.Len() != 0 {
		t.Errorf("unexpected log: %s", buf.String())
	}
}

func TestParsePyInt(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int
		ok   bool
	}{
		{"5", 5, true}, {" 7 ", 7, true}, {"+3", 3, true}, {"-0", 0, true}, {"1_000", 1000, true},
		{"010", 10, true}, {"１２", 12, true}, {"٣", 3, true}, {" 5 ", 5, true}, {"5\u0085", 5, true},
		{"", 0, false}, {"1__0", 0, false}, {"_1", 0, false}, {"1_", 0, false}, {"1.0", 0, false},
		{"0x10", 0, false}, {"\x1c5", 0, false}, {"- 1", 0, false}, {"+", 0, false}, {"1 2", 0, false},
	} {
		got, err := parsePyInt(c.in)
		if (err == nil) != c.ok || (c.ok && got != c.want) {
			t.Errorf("parsePyInt(%q) = %d, %v", c.in, got, err)
		}
	}
	if _, err := parsePyInt("x"); err == nil || err.Error() != "invalid literal for int() with base 10: 'x'" {
		t.Errorf("error text: %v", err)
	}
}

func TestParsePyFloat(t *testing.T) {
	for _, c := range []struct {
		in   string
		want float64
		ok   bool
	}{
		{"0.5", 0.5, true}, {"1e3", 1000, true}, {".5", 0.5, true}, {"5.", 5, true}, {"1_0.5", 10.5, true},
		{" -2 ", -2, true}, {"1e500", math.Inf(1), true}, {"-Infinity", math.Inf(-1), true},
		{"", 0, false}, {"0x10", 0, false}, {"1e", 0, false}, {".", 0, false}, {"e5", 0, false}, {"1_e5", 0, false},
	} {
		got, err := parsePyFloat(c.in)
		if (err == nil) != c.ok || (c.ok && got != c.want) {
			t.Errorf("parsePyFloat(%q) = %v, %v", c.in, got, err)
		}
	}
	if f, _ := parsePyFloat("nan"); math.Float64bits(f) != 0x7ff8000000000000 {
		t.Errorf("nan bits %x", math.Float64bits(f))
	}
}

func TestPyFloatStr(t *testing.T) {
	for in, want := range map[float64]string{0.1: "0.1", 2: "2.0", 1e16: "1e+16", 1e-5: "1e-05", 123456.5: "123456.5", -0.0001: "-0.0001"} {
		if got := pyFloatStr(in); got != want {
			t.Errorf("pyFloatStr(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestFieldTables(t *testing.T) {
	conf := 0
	for _, f := range Fields {
		if f.Configurable {
			conf++
			if f.Credential {
				t.Errorf("%s is configurable and a credential", f.Name)
			}
		}
		if _, ok := (&Config{}).Lookup(f.Name); !ok {
			t.Errorf("%s has no struct field", f.Name)
		}
	}
	if conf != 70 {
		t.Errorf("%d configurable fields, want 70", conf)
	}
}

func TestLoadFlags(t *testing.T) {
	c, err := Load([]string{"HINDSIGHT_API_ENABLE_KB=true", "HINDSIGHT_API_BASE_PATH=/hs"})
	if err != nil {
		t.Fatal(err)
	}
	s := c.Static
	if !s.EnableKB {
		t.Error("knowledge banks are off")
	}
	if !s.EnableFileUploadAPI || !s.EnableDocumentExportAPI || !s.EnableDocumentImportAPI {
		t.Error("file upload, document export or import is off by default")
	}
	if s.BasePath != "/hs" {
		t.Errorf("BasePath = %q", s.BasePath)
	}
	if c, err = Load([]string{"HINDSIGHT_API_ENABLE_KB=false"}); err != nil || c.Static.EnableKB {
		t.Errorf("knowledge banks turned off: %v %v", err, c)
	}
}

func TestLoadRefusals(t *testing.T) {
	accepted := [][]string{
		nil,
		{"HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS=0"},
		{"HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS=1000000000"},
		{"HINDSIGHT_API_TENANT_EXTENSION=" + apiKeyTenantExtension},
		{"HINDSIGHT_API_RERANKER_PROVIDER=flashrank", "HINDSIGHT_API_ENABLE_RERANKING=false"},
		{"HINDSIGHT_API_KB_STORE_EXTENSION=a.b:C", "HINDSIGHT_API_ENABLE_KB=false"},
		{"HINDSIGHT_API_KB_INGEST_STRATEGIES={}"},
		{"HINDSIGHT_API_FILE_STORAGE_EXTENSION=x.y:Z"},
		{"HINDSIGHT_API_OPERATION_VALIDATOR_EXTENSION="},
		{"HINDSIGHT_API_EXTERNALLY_OWNED_ROUTINES= , "},
		{"HINDSIGHT_API_DATABASE_BACKEND=PostgreSQL", "HINDSIGHT_API_RETAIN_BATCH_ENABLED=true", "HINDSIGHT_API_RETAIN_ENTITY_LOOKUP=trigram"},
	}
	for _, env := range accepted {
		if _, err := Load(env); err != nil {
			t.Errorf("Load(%v) = %v", env, err)
		}
	}
	refused := [][]string{
		{"HINDSIGHT_API_VECTOR_EXTENSION=vchord"},
		{"HINDSIGHT_API_TEXT_SEARCH_EXTENSION=pgroonga"},
		{"HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS=500"},
		{"HINDSIGHT_API_MCP_EXTENSION=a.b:C"},
		{"HINDSIGHT_API_EXTERNALLY_OWNED_ROUTINES=banks_needing_consolidation"},
		{"HINDSIGHT_API_KB_STORE_EXTENSION=a.b:C"},
		{`HINDSIGHT_API_KB_INGEST_STRATEGIES={"split": {".zip": "a.b:C"}}`},
		{`HINDSIGHT_API_LLM_EXTRA_BODY={"t": Infinity}`},
		{"HINDSIGHT_API_LLM_PROVIDER=anthropic", "ANTHROPIC_FEDERATION_RULE_ID=fdrl_1"},
		{"HINDSIGHT_API_DATABASE_BACKEND=Oracle"},
		{"HINDSIGHT_API_RETAIN_ENTITY_LOOKUP=full"},
		{"HINDSIGHT_API_RETAIN_MAX_CONCURRENT=0"},
		{"HINDSIGHT_API_DATABASE_CONNECT_HOOK=a.b:connect"},
	}
	for _, env := range refused {
		var ue *UnsupportedError
		if _, err := Load(env); !errors.As(err, &ue) {
			t.Errorf("Load(%v) = %v, want UnsupportedError", env, err)
		}
	}
}

func TestValuesRendering(t *testing.T) {
	c, err := Parse([]string{"HINDSIGHT_API_LLM_EXTRA_BODY= {\"a\": [1, 2.5]} ", "HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES=EN, ru,,"})
	if err != nil {
		t.Fatal(err)
	}
	v := c.Values()
	for name, want := range map[string]Value{
		"llm_extra_body":           {T: "dict", V: []byte(`{"a":[1,2.5]}`)},
		"query_analyzer_languages": {T: "list", V: []byte(`["en","ru"]`)},
		"llm_api_key":              {T: "NoneType", V: []byte("null")},
		"llm_timeout":              {T: "float", V: []byte("120")},
		"worker_slot_reservations": {T: "dict", V: []byte(`{"consolidation":2}`)},
	} {
		if got := v[name]; got.T != want.T || string(got.V) != string(want.V) {
			t.Errorf("%s = %s %s, want %s %s", name, got.T, got.V, want.T, want.V)
		}
	}
	if !slices.Contains(CustomFields, "llm_provider") {
		t.Errorf("CustomFields lacks llm_provider: %v", CustomFields)
	}
}

func TestKnowledgeSettings(t *testing.T) {
	c, err := Load([]string{"HINDSIGHT_API_LLM_API_KEY=k", "HINDSIGHT_API_KB_DISABLED_MEDIA_TYPES=video, IMAGE,", "HINDSIGHT_API_KB_EMBEDDINGS_DIMENSIONS=512",
		"HINDSIGHT_API_KB_TEXT_EMBEDDINGS_PROVIDER=tei", "HINDSIGHT_API_KB_TEXT_EMBEDDINGS_TEI_URL=http://unused"})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Static.KBDisabledMediaTypes; !slices.Equal(got, []string{"image", "video"}) || *c.Static.KBEmbeddingsDimensions != 512 {
		t.Errorf("media types %v, dimensions %v", got, c.Static.KBEmbeddingsDimensions)
	}
	for env, want := range map[string]string{
		"HINDSIGHT_API_KB_DISABLED_MEDIA_TYPES=pictures":   "unknown media types pictures",
		"HINDSIGHT_API_KB_TEXT_EMBEDDINGS_NOT_A_SETTING=x": "Unknown kb_text embeddings variable",
	} {
		if _, err := Load([]string{"HINDSIGHT_API_LLM_API_KEY=k", env}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", env, err)
		}
	}
}

func TestDatabasePasswordCommand(t *testing.T) {
	c, err := Load([]string{EnvDatabasePasswordCommand + `= ["db-password", "--host", "{host}"] `})
	if err != nil || !slices.Equal(c.DatabasePasswordCommand, []string{"db-password", "--host", "{host}"}) {
		t.Errorf("%q %v", c.DatabasePasswordCommand, err)
	}
	for _, bad := range []string{"db-password --host h", "[]", `[""]`, `["a", 1]`, `{"a": 1}`} {
		if _, err := Load([]string{EnvDatabasePasswordCommand + "=" + bad}); err == nil || !strings.Contains(err.Error(), "JSON list") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	_, err = Load([]string{"HINDSIGHT_API_DATABASE_CONNECT_HOOK=a.b:connect"})
	if err == nil || !strings.Contains(err.Error(), EnvDatabasePasswordCommand) {
		t.Errorf("the original's hook: %v", err)
	}
}
