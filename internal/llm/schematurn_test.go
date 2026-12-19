package llm_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

type sentMessage struct{ Role, Content string }

// deepseek is a DeepSeek provider (schema in the prompt) on a server that answers each request
// with the next reply and keeps the messages it was sent.
func deepseek(t *testing.T, replies ...string) (*llm.Provider, *[][]sentMessage) {
	t.Helper()
	var sent [][]sentMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct{ Messages []sentMessage }
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Error(err)
		}
		sent = append(sent, body.Messages)
		content, _ := json.Marshal(replies[len(sent)-1])
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices": [{"index": 0, "finish_reason": "stop", "message": {"role": "assistant", "content": ` + string(content) + `}}]}`))
	}))
	t.Cleanup(srv.Close)
	impl, err := openaicompat.New(openaicompat.Options{Provider: "deepseek", APIKey: "k", BaseURL: srv.URL, Model: "deepseek-chat", Timeout: 30})
	if err != nil {
		t.Fatal(err)
	}
	return &llm.Provider{Name: "deepseek", Model: "deepseek-chat", Impl: impl}, &sent
}

func schemaTools(t *testing.T) []llm.Tool {
	t.Helper()
	recall, _ := pyjson.LoadsString(`{"type": "object", "properties": {"reason": {"type": "string"}, "query": {"type": "string"}}, "required": ["query"]}`)
	ready, _ := pyjson.LoadsString(`{"type": "object", "properties": {"answer_found": {"type": "boolean"}}}`)
	return []llm.Tool{{Name: "recall", Description: "Search raw facts. Use it for details", Parameters: recall.(*pyjson.OrderedMap)},
		{Name: "answer_ready", Description: "Stop retrieving", Parameters: ready.(*pyjson.OrderedMap)}}
}

// test_tools_via_schema.py (#6422): each tool turn resends the previous turn's prompt unchanged
// but for its closing request; the schema rides at the end of the turn's own request.
func TestEachToolTurnResendsThePreviousPrompt(t *testing.T) {
	p, sent := deepseek(t, `{"query": "a"}`, `{"call": {"name": "recall", "arguments": {"query": "b"}}}`, `{"query": "c"}`)
	messages := []llm.Message{{Role: "system", Content: "Answer from the bank."}, {Role: "user", Content: "What changed?"}}
	strict, retries := false, 0
	for i, choice := range []llm.ToolChoice{{Mode: llm.ToolChoiceNamed, FunctionName: "recall"}, {Mode: llm.ToolChoiceRequired},
		{Mode: llm.ToolChoiceNamed, FunctionName: "recall"}} {
		res, err := p.CallWithTools(context.Background(), llm.ToolCallParams{Messages: messages, Tools: schemaTools(t), ToolChoice: choice,
			Scope: "reflect", MaxRetries: &retries, StrictSchema: &strict})
		if err != nil || len(res.ToolCalls) == 0 {
			t.Fatalf("turn %d: %+v %v", i, res, err)
		}
		id := "c" + string(rune('0'+i))
		messages = append(messages, llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: id, Name: res.ToolCalls[0].Name,
			Arguments: pyjson.NewOrderedMap()}}}, llm.Message{Role: "tool", ToolCallID: id, Content: "result " + string(rune('0'+i))})
	}
	if len(*sent) != 3 {
		t.Fatalf("%d requests", len(*sent))
	}
	for i := range 2 {
		before, after := (*sent)[i], (*sent)[i+1]
		kept := len(before) - 1
		for j := range kept {
			if before[j] != after[j] {
				t.Errorf("turn %d changed message %d:\n%.300q\n%.300q", i+1, j, before[j].Content, after[j].Content)
			}
		}
		if !strings.HasPrefix(before[kept].Content, after[kept].Content) {
			t.Errorf("turn %d: the last turn of the previous request is not a prefix of its resent form", i+1)
		}
		if !strings.Contains(before[kept].Content, "JSON Schema") {
			t.Errorf("turn %d: the schema is not on the last turn", i)
		}
	}
	last := (*sent)[2]
	for _, m := range last[:len(last)-1] {
		if strings.Contains(m.Content, "JSON Schema") {
			t.Errorf("schema outside the closing request: %.200q", m.Content)
		}
	}
}

type okFormat struct{}

func (okFormat) FormatName() string { return "Reply" }
func (okFormat) Strict() *pyjson.OrderedMap {
	v, _ := pyjson.LoadsString(`{"type": "object", "properties": {"ok": {"type": "boolean"}}, "required": ["ok"]}`)
	return v.(*pyjson.OrderedMap)
}
func (f okFormat) Provider() *pyjson.OrderedMap { return f.Strict() }

// Outside a tool turn the schema stays in the system prompt, where it is the same on every call.
func TestSingleCallKeepsItsSchemaInTheSystemPrompt(t *testing.T) {
	p, sent := deepseek(t, `{"ok": true}`)
	retries := 0
	if _, err := p.Call(context.Background(), llm.Request{Messages: []llm.Message{{Role: "system", Content: "Extract."},
		{Role: "user", Content: "A document."}}, ResponseFormat: okFormat{}, Scope: "retain", MaxRetries: &retries}); err != nil {
		t.Fatal(err)
	}
	if m := (*sent)[0]; !strings.Contains(m[0].Content, "JSON Schema") || strings.Contains(m[1].Content, "JSON Schema") {
		t.Errorf("messages %+v", m)
	}
}

func schemaCall(t *testing.T, choice llm.ToolChoice, replies ...string) (*llm.ToolCallResult, int) {
	t.Helper()
	p, sent := deepseek(t, replies...)
	strict, retries := false, 0
	res, err := p.CallWithTools(context.Background(), llm.ToolCallParams{Messages: []llm.Message{{Role: "user", Content: "What does the user prefer?"}},
		Tools: schemaTools(t), ToolChoice: choice, Scope: "reflect", MaxRetries: &retries, StrictSchema: &strict})
	if err != nil {
		t.Fatal(err)
	}
	return res, len(*sent)
}

func callsOf(t *testing.T, res *llm.ToolCallResult) string {
	t.Helper()
	var out []string
	for _, c := range res.ToolCalls {
		args, err := pyjson.Dumps(c.Arguments, pyjson.Options{})
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, c.Name+" "+args)
	}
	return strings.Join(out, "; ")
}

// test_tools_via_schema.py (#6956): a call JSON-encoded with one "}" too many is read as the call.
func TestACallSentAsAStringWithAStrayBraceIsReadAsTheCall(t *testing.T) {
	inner, _ := json.Marshal(map[string]any{"name": "recall", "arguments": map[string]string{"query": "editors"}})
	stringified, _ := json.Marshal(map[string]string{"call": string(inner) + "}"})
	for name, choice := range map[string]llm.ToolChoice{"free": {Mode: llm.ToolChoiceRequired},
		"forced": {Mode: llm.ToolChoiceNamed, FunctionName: "recall"}} {
		t.Run(name, func(t *testing.T) {
			res, n := schemaCall(t, choice, string(stringified))
			if n != 1 || callsOf(t, res) != `recall {"query": "editors"}` {
				t.Errorf("%d calls, %s", n, callsOf(t, res))
			}
		})
	}
}

func TestACallSentAsAStringThatIsNoObjectIsCorrectedOnce(t *testing.T) {
	res, n := schemaCall(t, llm.ToolChoice{Mode: llm.ToolChoiceRequired}, `{"call": "recall editors"}`,
		`{"call": {"name": "recall", "arguments": {"query": "editors"}}}`)
	if n != 2 || callsOf(t, res) != `recall {"query": "editors"}` {
		t.Errorf("%d calls, %s", n, callsOf(t, res))
	}
}
