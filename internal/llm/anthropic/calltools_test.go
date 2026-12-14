package anthropic_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/anthropic"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

type traced struct{ messages [][]any }

func (r *traced) RecordLLMCall(_ context.Context, c llm.CallRecord) {
	var ms []any
	for _, m := range c.Messages {
		ms = append(ms, object("role", m.Role, "content", m.ContentValue()))
	}
	r.messages = append(r.messages, ms)
}

func object(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

type toolDef struct {
	Function struct {
		Name, Description string
		Parameters        json.RawMessage
	}
}

type wireMessage struct {
	Role, Content string
	ToolCallID    string `json:"tool_call_id"`
	ToolCalls     []struct {
		ID       string
		Function struct{ Name, Arguments string }
	} `json:"tool_calls"`
}

type toolInput struct {
	Messages            []wireMessage
	Tools               []toolDef
	DeclaredTools       []toolDef `json:"declared_tools"`
	MaxCompletionTokens *int      `json:"max_completion_tokens"`
	Scope               string
	ToolChoice          struct {
		Mode         string
		FunctionName string `json:"function_name"`
	} `json:"tool_choice"`
}

func ordered(t *testing.T, raw []byte) *pyjson.OrderedMap {
	t.Helper()
	v, err := pyjson.Loads(raw)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := v.(*pyjson.OrderedMap)
	return m
}

func tools(t *testing.T, defs []toolDef) []llm.Tool {
	var out []llm.Tool
	for _, d := range defs {
		out = append(out, llm.Tool{Name: d.Function.Name, Description: d.Function.Description, Parameters: ordered(t, d.Function.Parameters)})
	}
	return out
}

func (in toolInput) params(t *testing.T, strict bool) llm.ToolCallParams {
	retries := 0
	p := llm.ToolCallParams{Tools: tools(t, in.Tools), DeclaredTools: tools(t, in.DeclaredTools), MaxCompletionTokens: in.MaxCompletionTokens,
		Scope: in.Scope, ToolChoice: llm.ToolChoice{Mode: llm.ToolChoiceMode(in.ToolChoice.Mode), FunctionName: in.ToolChoice.FunctionName},
		MaxRetries: &retries, StrictSchema: &strict}
	for _, m := range in.Messages {
		out := llm.Message{Role: m.Role, Content: m.Content, ToolCallID: m.ToolCallID}
		for _, c := range m.ToolCalls {
			out.ToolCalls = append(out.ToolCalls, llm.ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: ordered(t, []byte(c.Function.Arguments))})
		}
		p.Messages = append(p.Messages, out)
	}
	return p
}

func canonical(t *testing.T, v any) string {
	t.Helper()
	raw, ok := v.(json.RawMessage)
	if !ok {
		s, err := pyjson.Dumps(v, pyjson.Options{})
		if err != nil {
			t.Fatal(err)
		}
		raw = json.RawMessage(s)
	}
	b, err := jcs.Canonicalize(raw)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func resultValue(r *llm.ToolCallResult) *pyjson.OrderedMap {
	calls := []any{}
	for _, c := range r.ToolCalls {
		calls = append(calls, object("id", c.ID[:len(c.ID)-12]+strings.Repeat("0", 12), "name", c.Name, "arguments", c.Arguments))
	}
	var content any
	if r.Content != nil {
		content = *r.Content
	}
	return object("content", content, "tool_calls", calls, "finish_reason", r.FinishReason, "input_tokens", r.InputTokens,
		"output_tokens", r.OutputTokens, "cached_tokens", r.CachedTokens, "thoughts_tokens", r.ThoughtsTokens)
}

// The reflect tool turns rebuilt from the cassettes (tools/goldens/anthropic_tools.py): one reply
// schema for the whole conversation, the cache marker before this turn's request, the correction of
// a forced turn that called another function, the traced messages and the summed usage.
func TestToolTurnGolden(t *testing.T) {
	root := filepath.Join("..", "..", "..", "testdata", "llm")
	files, err := filepath.Glob(filepath.Join(root, "callwithtools-anthropic", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no goldens (%v); run tools/goldens/anthropic_tools.py", err)
	}
	read := func(path string, v any) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err == nil {
			err = json.Unmarshal(data, v)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	type run struct {
		Requests       []json.RawMessage
		TracedMessages []json.RawMessage `json:"traced_messages"`
		Result         json.RawMessage
	}
	for _, f := range files {
		var g struct {
			Replies      []string
			Strict, Soft run
		}
		var src struct{ Input toolInput }
		read(f, &g)
		read(filepath.Join(root, "callwithtools", filepath.Base(f)), &src)
		for name, want := range map[string]run{"strict": g.Strict, "soft": g.Soft} {
			t.Run(strings.TrimSuffix(filepath.Base(f), ".json")+"/"+name, func(t *testing.T) {
				var bodies [][]byte
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					b, _ := io.ReadAll(r.Body)
					bodies = append(bodies, b)
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"type": "message", "stop_reason": "end_turn",
						"content": []any{map[string]any{"type": "text", "text": g.Replies[min(len(bodies), len(g.Replies))-1]}},
						"usage":   map[string]any{"input_tokens": 11, "output_tokens": 5, "cache_read_input_tokens": 3, "cache_creation_input_tokens": 2}})
				}))
				defer srv.Close()
				l := anthropic.New(anthropic.Options{APIKey: "k", BaseURL: srv.URL, Model: "claude-haiku-5-5"})
				rec := &traced{}
				l.Recorder = rec
				p := &llm.Provider{Name: "anthropic", Model: "claude-haiku-5-5", Impl: l, Recorder: rec}
				res, err := p.CallWithTools(context.Background(), src.Input.params(t, name == "strict"))
				if err != nil {
					t.Fatal(err)
				}
				if len(bodies) != len(want.Requests) || len(rec.messages) != len(want.TracedMessages) {
					t.Fatalf("%d requests, %d traced; Python %d, %d", len(bodies), len(rec.messages), len(want.Requests), len(want.TracedMessages))
				}
				for i, b := range bodies {
					if g, w := canonical(t, json.RawMessage(b)), canonical(t, want.Requests[i]); g != w {
						t.Errorf("request %d differs\n go %.3000s\n py %.3000s", i, g, w)
					}
					if g, w := canonical(t, rec.messages[i]), canonical(t, want.TracedMessages[i]); g != w {
						t.Errorf("traced messages %d differ\n go %.3000s\n py %.3000s", i, g, w)
					}
				}
				if g, w := canonical(t, resultValue(res)), canonical(t, want.Result); g != w {
					t.Errorf("result differs\n go %s\n py %s", g, w)
				}
			})
		}
	}
}
