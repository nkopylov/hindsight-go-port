package openaicompat

import (
	"context"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// test_prompt_schema_compact.py: a schema pasted into the prompt is compact JSON.
func TestPromptSchemaCompact(t *testing.T) {
	schema := retainSchema(t)
	l, err := New(Options{Provider: "openrouter", APIKey: "k", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	req := l.buildRequest(context.Background(), llm.CallParams{
		Messages: []llm.Message{{Role: "system", Content: "S"}, {Role: "user", Content: "U"}}, ResponseFormat: schema})
	first, _ := req.body.Get("messages")
	content, _ := first.([]any)[0].(*pyjson.OrderedMap).Get("content")
	want, _ := pyjson.Dumps(schema.Provider(), pyjson.Options{Separators: &[2]string{",", ":"}})
	if !strings.HasSuffix(content.(string), schemaInstruction+"\n"+want) {
		t.Errorf("system prompt does not end with the compact schema:\n%.400s", content)
	}
}

// test_openai_compatible_response_hardening.py::test_json_object_call_adds_json_hint_to_user_message:
// the json hint ends the last user message (#6422).
func TestJSONHintEndsTheUserMessage(t *testing.T) {
	l, err := New(Options{Provider: "openrouter", APIKey: "k", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	req := l.buildRequest(context.Background(), llm.CallParams{
		Messages: []llm.Message{{Role: "user", Content: "Return whether this worked."}}, ResponseFormat: fmtOnly{}})
	msgs, _ := req.body.Get("messages")
	content, _ := msgs.([]any)[0].(*pyjson.OrderedMap).Get("content")
	if !strings.HasSuffix(content.(string), "Return whether this worked.\n\nReturn valid json only.") {
		t.Errorf("content %q", content)
	}
}
