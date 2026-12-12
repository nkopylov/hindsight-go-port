package llm_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/mock"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// The goldens come from tools/goldens/call_with_tools.py: Python's call_with_tools on inputs
// rebuilt from the reflect cassettes R01 and R08.
const goldenDir = "../../testdata/llm/callwithtools"

var cassetteDirs = map[string]string{
	"R01-low-observations": "../../testdata/cassettes/p5/R01-low-observations",
	"R08-format-reask":     "../../testdata/cassettes/p5/R08-format-reask",
}

func field(t *testing.T, v any, path ...string) any {
	t.Helper()
	for _, k := range path {
		m, ok := v.(*pyjson.OrderedMap)
		if !ok {
			t.Fatalf("%v: not an object at %q", path, k)
		}
		v, _ = m.Get(k)
	}
	return v
}

func str(v any) string { s, _ := v.(string); return s }

func intPtr(v any) *int {
	n, ok := v.(int64)
	if !ok {
		return nil
	}
	i := int(n)
	return &i
}

func floatOf(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int64:
		return float64(x)
	}
	return 0
}

func dumps(t *testing.T, v any) string {
	t.Helper()
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func toolsOf(t *testing.T, v any) []llm.Tool {
	t.Helper()
	var out []llm.Tool
	for _, d := range v.([]any) {
		fn := field(t, d, "function")
		params, _ := field(t, fn, "parameters").(*pyjson.OrderedMap)
		tool := llm.Tool{Name: str(field(t, fn, "name")), Description: str(field(t, fn, "description")), Parameters: params}
		if got, want := dumps(t, tool.Definition()), dumps(t, d); got != want {
			t.Fatalf("tool %s does not round-trip:\n%s\n%s", tool.Name, got, want)
		}
		out = append(out, tool)
	}
	return out
}

func messagesOf(t *testing.T, v any) []llm.Message {
	t.Helper()
	var out []llm.Message
	for _, d := range v.([]any) {
		m := llm.Message{Role: str(field(t, d, "role")), Content: str(field(t, d, "content")), ToolCallID: str(field(t, d, "tool_call_id"))}
		if calls, ok := field(t, d, "tool_calls").([]any); ok {
			for _, c := range calls {
				args, err := pyjson.LoadsString(str(field(t, c, "function", "arguments")))
				if err != nil {
					t.Fatal(err)
				}
				m.ToolCalls = append(m.ToolCalls, llm.ToolCall{ID: str(field(t, c, "id")), Name: str(field(t, c, "function", "name")),
					Arguments: args.(*pyjson.OrderedMap)})
			}
		}
		out = append(out, m)
	}
	return out
}

func paramsOf(t *testing.T, in any, strict bool) llm.ToolCallParams {
	t.Helper()
	maxRetries := intPtr(field(t, in, "max_retries"))
	ib, mb := floatOf(field(t, in, "initial_backoff")), floatOf(field(t, in, "max_backoff"))
	p := llm.ToolCallParams{
		Messages:            messagesOf(t, field(t, in, "messages")),
		Tools:               toolsOf(t, field(t, in, "tools")),
		MaxCompletionTokens: intPtr(field(t, in, "max_completion_tokens")),
		Scope:               str(field(t, in, "scope")),
		ToolChoice: llm.ToolChoice{Mode: llm.ToolChoiceMode(str(field(t, in, "tool_choice", "mode"))),
			FunctionName: str(field(t, in, "tool_choice", "function_name"))},
		MaxRetries: maxRetries, InitialBackoff: &ib, MaxBackoff: &mb, StrictSchema: &strict,
	}
	if d := field(t, in, "declared_tools"); d != nil {
		p.DeclaredTools = toolsOf(t, d)
	}
	return p
}

func resultValue(r *llm.ToolCallResult) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	if r.Content != nil {
		m.Set("content", *r.Content)
	} else {
		m.Set("content", nil)
	}
	calls := []any{}
	for _, c := range r.ToolCalls {
		id := c.ID
		if strings.HasPrefix(id, "call_") {
			id = id[:len(id)-12] + strings.Repeat("0", 12)
		}
		cm := pyjson.NewOrderedMap()
		cm.Set("id", id)
		cm.Set("name", c.Name)
		cm.Set("arguments", c.Arguments)
		calls = append(calls, cm)
	}
	m.Set("tool_calls", calls)
	m.Set("finish_reason", r.FinishReason)
	m.Set("input_tokens", r.InputTokens)
	m.Set("output_tokens", r.OutputTokens)
	m.Set("cached_tokens", r.CachedTokens)
	m.Set("thoughts_tokens", r.ThoughtsTokens)
	return m
}

func canonical(t *testing.T, v any) string {
	t.Helper()
	b, err := jcs.Canonicalize([]byte(dumps(t, v)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// upstream answers the i-th request with replies[i] and keeps the request bodies.
type upstream struct {
	mu      sync.Mutex
	replies []any
	bodies  [][]byte
}

func (u *upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	i := len(u.bodies)
	u.bodies = append(u.bodies, body)
	u.mu.Unlock()
	if i >= len(u.replies) {
		http.Error(w, `{"error": "no scripted reply"}`, http.StatusTeapot)
		return
	}
	reply, err := pyjson.Dumps(u.replies[i], pyjson.Options{})
	if err != nil {
		panic(err)
	}
	w.Header().Set("content-type", "application/json")
	_, _ = w.Write([]byte(reply))
}

func runOpenRouter(t *testing.T, g any, strict bool) {
	t.Helper()
	mode := "openrouter_soft"
	if strict {
		mode = "openrouter_strict"
	}
	up := &upstream{replies: field(t, g, "replies").([]any)}
	srv := httptest.NewServer(up)
	defer srv.Close()
	impl, err := openaicompat.New(openaicompat.Options{Provider: "openrouter", APIKey: "k", BaseURL: srv.URL, Model: "openai/gpt-6-luna", Timeout: 30})
	if err != nil {
		t.Fatal(err)
	}
	p := &llm.Provider{Name: "openrouter", Model: "openai/gpt-6-luna", Impl: impl}
	res, err := p.CallWithTools(context.Background(), paramsOf(t, field(t, g, "input"), strict))
	if err != nil {
		t.Fatalf("%s: %v", mode, err)
	}
	want := field(t, g, mode, "requests").([]any)
	if len(up.bodies) != len(want) {
		t.Fatalf("%s: %d requests, Python sent %d", mode, len(up.bodies), len(want))
	}
	for i, body := range up.bodies {
		got, err := pyjson.Loads(body)
		if err != nil {
			t.Fatal(err)
		}
		if c, w := canonical(t, got), canonical(t, want[i]); c != w {
			t.Errorf("%s: request %d differs\n go %.3000s\n py %.3000s", mode, i, c, w)
		}
		if strict {
			key, err := replay.CanonicalChat(body)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(cassetteDirs[str(field(t, g, "cassette"))], "chat", key.Key+".json")
			if _, err := os.Stat(path); err != nil {
				t.Errorf("%s: request %d is not in the cassette: %v", mode, i, err)
			}
		}
	}
	if got, w := dumps(t, resultValue(res)), dumps(t, field(t, g, mode, "result")); got != w {
		t.Errorf("%s: result differs\n go %s\n py %s", mode, got, w)
	}
}

func mockMessage(m llm.Message) *pyjson.OrderedMap {
	d := pyjson.NewOrderedMap()
	d.Set("role", m.Role)
	switch {
	case len(m.ToolCalls) > 0:
		var calls []any
		for _, c := range m.ToolCalls {
			args, _ := pyjson.Dumps(c.Arguments, pyjson.Options{})
			fn := pyjson.NewOrderedMap()
			fn.Set("name", c.Name)
			fn.Set("arguments", args)
			cm := pyjson.NewOrderedMap()
			cm.Set("id", c.ID)
			cm.Set("type", "function")
			cm.Set("function", fn)
			calls = append(calls, cm)
		}
		d.Set("tool_calls", calls)
	case m.Role == "tool":
		d.Set("tool_call_id", m.ToolCallID)
		d.Set("content", m.Content)
	default:
		d.Set("content", m.Content)
	}
	return d
}

func runMock(t *testing.T, g any) {
	t.Helper()
	m := mock.New("mock", "mock-model")
	p := &llm.Provider{Name: "mock", Model: "mock-model", Impl: m}
	res, err := p.CallWithTools(context.Background(), paramsOf(t, field(t, g, "input"), true))
	if err != nil {
		t.Fatal(err)
	}
	if got, w := dumps(t, resultValue(res)), dumps(t, field(t, g, "mock", "result")); got != w {
		t.Errorf("mock: result differs\n go %s\n py %s", got, w)
	}
	var calls []any
	for _, c := range m.MockCalls() {
		cm := pyjson.NewOrderedMap()
		cm.Set("provider", c.Provider)
		cm.Set("model", c.Model)
		var msgs []any
		for _, msg := range c.Messages {
			msgs = append(msgs, mockMessage(msg))
		}
		cm.Set("messages", msgs)
		var tools []any
		for _, n := range c.Tools {
			tools = append(tools, n)
		}
		cm.Set("tools", tools)
		cm.Set("scope", c.Scope)
		if c.Temperature != nil {
			cm.Set("temperature", *c.Temperature)
		} else {
			cm.Set("temperature", nil)
		}
		calls = append(calls, cm)
	}
	if got, w := dumps(t, calls), dumps(t, field(t, g, "mock", "calls")); got != w {
		t.Errorf("mock: call log differs\n go %.2000s\n py %.2000s", got, w)
	}
}

func TestCallWithToolsGolden(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(goldenDir, "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no goldens in %s (%v); run tools/goldens/call_with_tools.py", goldenDir, err)
	}
	for _, f := range files {
		t.Run(strings.TrimSuffix(filepath.Base(f), ".json"), func(t *testing.T) {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			g, err := pyjson.Loads(bytes.TrimSpace(data))
			if err != nil {
				t.Fatal(err)
			}
			t.Run("openrouter_strict", func(t *testing.T) { runOpenRouter(t, g, true) })
			t.Run("openrouter_soft", func(t *testing.T) { runOpenRouter(t, g, false) })
			t.Run("mock", func(t *testing.T) { runMock(t, g) })
		})
	}
}
