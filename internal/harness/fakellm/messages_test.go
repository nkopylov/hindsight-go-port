package fakellm

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type message struct {
	Type    string `json:"type"`
	Content []struct {
		Type, Text string
	} `json:"content"`
	StopReason string `json:"stop_reason"`
	Usage      struct {
		Input  int `json:"input_tokens"`
		Output int `json:"output_tokens"`
	} `json:"usage"`
	Error struct{ Type, Message string } `json:"error"`
}

func postMessage(t *testing.T, h http.Handler, body []byte, fault string) (int, message) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	if fault != "" {
		req.Header.Set(FaultHeader, fault)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var m message
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	return rec.Code, m
}

func goldenBody(t *testing.T, provider, step string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, "testdata", "requests", "chat", provider, step+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var g struct{ Body json.RawMessage }
	if err := json.Unmarshal(data, &g); err != nil {
		t.Fatal(err)
	}
	return g.Body
}

// The extraction request the Anthropic provider sends gets the facts the same request gets through
// chat completions, with the schema in the prompt and as output_config.
func TestMessages(t *testing.T) {
	s := newServer(t, Options{})
	want := post(t, s, "/v1/chat/completions", goldenBody(t, "openrouter-reasoning-strict", "01-extract"), nil)
	if !strings.Contains(want.content, `"facts":[{`) {
		t.Fatalf("chat answer %s", want.content)
	}
	for _, name := range []string{"anthropic-soft", "anthropic-strict"} {
		body := goldenBody(t, name, "01-extract")
		status, m := postMessage(t, s.Handler(), body, "")
		if status != 200 || m.Type != "message" || m.StopReason != "end_turn" || m.Usage.Input == 0 || m.Usage.Output == 0 ||
			len(m.Content) != 1 || m.Content[0].Type != "text" || m.Content[0].Text != want.content {
			t.Errorf("%s: %d %+v\nwant %s", name, status, m, want.content)
		}
		if status, m := postMessage(t, s.Handler(), body, "truncated"); status != 200 || m.StopReason != "max_tokens" {
			t.Errorf("%s truncated: %d %+v", name, status, m)
		}
		if status, m := postMessage(t, s.Handler(), body, "429"); status != 429 || m.Type != "error" || m.Error.Type != "rate_limit_error" {
			t.Errorf("%s 429: %d %+v", name, status, m)
		}
	}
	if status, m := postMessage(t, s.Handler(), goldenBody(t, "anthropic-soft", "04-probe"), ""); status != 200 || m.Content[0].Text != "ok" {
		t.Errorf("probe: %d %+v", status, m)
	}
}

func TestRelay(t *testing.T) {
	var got map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/embeddings" {
			_, _ = w.Write([]byte(`{"data": []}`))
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("%s: %v", r.URL.Path, err)
		}
		_, _ = w.Write([]byte(`{"id": "chatcmpl-1", "model": "m", "choices": [{"message": {"content": "hi"}, "finish_reason": "stop"}], "usage": {"prompt_tokens": 2, "completion_tokens": 1}}`))
	}))
	defer up.Close()
	h, err := Relay(up.URL + "/v1")
	if err != nil {
		t.Fatal(err)
	}
	status, m := postMessage(t, h, []byte(`{"model": "m", "max_tokens": 5, "system": [{"type": "text", "text": "s"}], "messages": [{"role": "user", "content": [{"type": "text", "text": "a", "cache_control": {"type": "ephemeral"}}, {"type": "text", "text": "b"}]}]}`), "")
	if status != 200 || m.Content[0].Text != "hi" || m.Usage.Input != 2 {
		t.Errorf("%d %+v", status, m)
	}
	b, _ := json.Marshal(got)
	if want := `{"max_tokens":5,"messages":[{"content":"s","role":"system"},{"content":"a\n\nb","role":"user"}],"model":"m"}`; string(b) != want {
		t.Errorf("relayed %s", b)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader("{}")))
	if rec.Body.String() != `{"data": []}` {
		t.Errorf("embeddings: %s", rec.Body)
	}
}
