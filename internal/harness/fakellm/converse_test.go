package fakellm

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// The same extraction asked through the Responses API and Converse, with a native schema and with a tool, gets the
// answer chat completions gives.
func TestResponsesAndConverse(t *testing.T) {
	s := newServer(t, Options{})
	chat := goldenBody(t, "openai-reasoning-strict", "01-extract")
	want := post(t, s, "/v1/chat/completions", chat, nil).content
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}
		Format struct {
			Schema struct{ Schema json.RawMessage } `json:"json_schema"`
		} `json:"response_format"`
	}
	if err := json.Unmarshal(chat, &req); err != nil {
		t.Fatal(err)
	}
	type m = map[string]any
	system := []any{m{"text": req.Messages[0].Content}}
	turns := []any{m{"role": "user", "content": []any{m{"text": req.Messages[1].Content}}}}
	schema := req.Format.Schema.Schema
	tool := m{"toolSpec": m{"name": "json_tool_call", "inputSchema": m{"json": schema}}}
	for name, c := range map[string]struct {
		path string
		body m
		find []string
	}{
		"responses": {"/v1/responses", m{"input": req.Messages, "text": m{"format": m{"type": "json_schema", "name": "r", "schema": schema}}},
			[]string{"output", "content", "text"}},
		"native": {"/model/m/converse", m{"system": system, "messages": turns, "outputConfig": m{"textFormat": m{"structure": m{"jsonSchema": m{"schema": string(schema)}}}}},
			[]string{"output", "message", "content", "text"}},
		"tool": {"/model/m/converse", m{"system": system, "messages": turns, "toolConfig": m{"tools": []any{tool}}},
			[]string{"output", "message", "content", "toolUse", "input"}},
	} {
		body, err := json.Marshal(c.body)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, c.path, strings.NewReader(string(body))))
		var got any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		for _, k := range c.find {
			if list, ok := got.([]any); ok {
				got = list[0]
			}
			got = got.(m)[k]
		}
		text, ok := got.(string)
		if !ok {
			b, _ := json.Marshal(got)
			text = string(b)
		}
		if !sameJSON(t, text, want) || strings.Contains(want, `"facts":[]`) {
			t.Errorf("%s: %s\nwant %s", name, text, want)
		}
	}
}

func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}
