package llm_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func TestCallWithToolsNativeReply(t *testing.T) {
	reply, err := pyjson.LoadsString(`{"choices": [{"index": 0, "finish_reason": "tool_calls", "message": {"role": "assistant", "content": null,
		"tool_calls": [{"id": "x", "type": "function", "function": {"name": "recall", "arguments": "{\"query\": \"ü\"}"}}]}}],
		"usage": {"prompt_tokens": 7, "completion_tokens": 3, "total_tokens": 10}}`)
	if err != nil {
		t.Fatal(err)
	}
	up := &upstream{replies: []any{reply}}
	srv := httptest.NewServer(up)
	defer srv.Close()
	impl, err := openaicompat.New(openaicompat.Options{Provider: "openrouter", APIKey: "k", BaseURL: srv.URL, Model: "m", Timeout: 30})
	if err != nil {
		t.Fatal(err)
	}
	params, _ := pyjson.LoadsString(`{"type": "object", "properties": {"query": {"type": "string"}}, "required": ["query"]}`)
	p := &llm.Provider{Name: "openrouter", Model: "m", Impl: impl}
	res, err := p.CallWithTools(context.Background(), llm.ToolCallParams{
		Messages:   []llm.Message{{Role: "user", Content: "q"}},
		Tools:      []llm.Tool{{Name: "recall", Description: "Search.", Parameters: params.(*pyjson.OrderedMap)}},
		ToolChoice: llm.ToolChoice{Mode: llm.ToolChoiceNamed, FunctionName: "recall"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.ToolCalls) != 1 || dumps(t, res.ToolCalls[0].Arguments) != `{"query": "ü"}` {
		t.Fatalf("%+v", res)
	}
}
