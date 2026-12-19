package anthropic

import (
	"context"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// test_anthropic_structured_output.py::test_non_strict_keeps_text_injection_fallback: the schema
// block of a soft structured call is compact JSON.
func TestPromptSchemaCompact(t *testing.T) {
	schema, err := jsonschema.Retain(jsonschema.RetainConfig{Mode: "concise", CausalLinks: true, EntitiesAllowFreeForm: true})
	if err != nil {
		t.Fatal(err)
	}
	req := New(Options{APIKey: "k", Model: "claude-x"}).buildRequest(context.Background(), llm.CallParams{
		Messages: []llm.Message{{Role: "system", Content: "S"}, {Role: "user", Content: "U"}}, ResponseFormat: schema})
	system, _ := req.body.Get("system")
	blocks := system.([]any)
	text, _ := blocks[len(blocks)-1].(*pyjson.OrderedMap).Get("text")
	_, got, ok := strings.Cut(text.(string), "valid JSON matching this schema:\n")
	want, _ := pyjson.Dumps(schema.Provider(), pyjson.Options{Separators: &[2]string{",", ":"}})
	if !ok || got != want {
		t.Errorf("schema block %.300s, want the compact schema", text)
	}
}

// test_opencode_host.py: a configured OpenCode gateway gets the x-opencode-session header.
func TestConfiguredGatewayGetsTheSessionHeader(t *testing.T) {
	for base, want := range map[string]bool{"https://gw.internal": true, "https://evil-gw.internal": false} {
		req := New(Options{APIKey: "k", Model: "claude-x", BaseURL: base, OpencodeDomains: []string{"gw.internal"}}).buildRequest(
			context.Background(), llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "hi"}}})
		got := len(req.headers) == 1 && req.headers[0][0] == "x-opencode-session"
		if got != want {
			t.Errorf("%s: headers %v", base, req.headers)
		}
	}
}
