package openaicompat

import (
	"context"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func toolTurnFormat(t *testing.T) *toolschema.Format {
	t.Helper()
	tool, err := pyjson.LoadsString(`{"type": "function", "function": {"name": "search_mental_models", "description": "Search.",
		"parameters": {"type": "object", "properties": {"query": {"type": "string"}}, "required": ["query"]}}}`)
	if err != nil {
		t.Fatal(err)
	}
	held, err := toolschema.ResponseSchema([]toolschema.Tool{tool.(*pyjson.OrderedMap)},
		toolschema.ToolChoice{Mode: toolschema.ToolChoiceNamed, FunctionName: "search_mental_models"})
	if err != nil {
		t.Fatal(err)
	}
	return toolschema.SchemaFormat(held)
}

// Groq's 400 when gpt-oss makes a native call on a turn that declared no tools, as the HTTP
// body carries it (the SDK unwraps "error").
const groqToolUseFailed = `{"error": {"message": "Tool choice is none, but model called a tool", "type": "invalid_request_error",
	"code": "tool_use_failed", "failed_generation": "{\"name\": \"search_mental_models\", \"arguments\": {\"query\": \"q\"}}"}}`

// test_tool_turn_native_call_reply.py (Groq): on a tool turn the rejected call is read from the
// error, not retried; outside a tool turn the 400 is retried and raised as BadRequestError.
func TestGroqToolUseFailed(t *testing.T) {
	l, s, _, tr := newScripted(t, reply{status: 400, body: groqToolUseFailed})
	p := params(toolTurnFormat(t))
	p.MaxRetries = 2
	res, err := l.Call(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := pyjson.Dumps(res.Content, pyjson.Options{})
	if want := `{"call": {"name": "search_mental_models", "arguments": {"query": "q"}}}`; got != want {
		t.Errorf("content %s, want %s", got, want)
	}
	if s.n != 1 {
		t.Errorf("%d requests, want 1", s.n)
	}
	if len(tr.records) != 1 || tr.records[0].Err != nil || tr.records[0].Usage != (llm.TokenUsage{}) {
		t.Errorf("records %+v", tr.records)
	}

	l, s, _, _ = newScripted(t, reply{status: 400, body: groqToolUseFailed})
	p = params(fmtOnly{})
	p.MaxRetries = 0
	if _, err := l.Call(context.Background(), p); llm.PyClassOf(err) != "BadRequestError" || s.n != 1 {
		t.Errorf("outside a tool turn: %v after %d requests", err, s.n)
	}
}
