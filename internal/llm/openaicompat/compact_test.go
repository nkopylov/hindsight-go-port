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
