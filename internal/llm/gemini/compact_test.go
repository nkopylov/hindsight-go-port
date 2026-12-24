package gemini

import (
	"context"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// test_prompt_schema_compact.py: the schema the system instruction carries, once the API refused
// the response schema, is compact JSON.
func TestPromptSchemaCompact(t *testing.T) {
	schema, err := jsonschema.Retain(jsonschema.RetainConfig{Mode: "concise", CausalLinks: true, EntitiesAllowFreeForm: true})
	if err != nil {
		t.Fatal(err)
	}
	l, err := New(Options{APIKey: "k", Model: "gemini-x"})
	if err != nil {
		t.Fatal(err)
	}
	body, err := l.buildBody(context.Background(), llm.CallParams{
		Messages: []llm.Message{{Role: "system", Content: "S"}, {Role: "user", Content: "U"}}, ResponseFormat: schema}, true, "")
	if err != nil {
		t.Fatal(err)
	}
	si, _ := body.Get("systemInstruction")
	text := get(get(si, "parts").([]any)[0], "text").(string)
	_, got, ok := strings.Cut(text, "valid JSON matching this schema:\n")
	want, _ := pyjson.Dumps(schema.Provider(), pyjson.Options{Separators: &[2]string{",", ":"}})
	if !ok || got != want {
		t.Errorf("system instruction %.300s, want the compact schema", text)
	}
}
