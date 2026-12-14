package fakellm

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type generated struct {
	Candidates []struct {
		Content struct {
			Parts []struct{ Text string } `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	Usage struct {
		Prompt     int `json:"promptTokenCount"`
		Candidates int `json:"candidatesTokenCount"`
		Thoughts   int `json:"thoughtsTokenCount"`
	} `json:"usageMetadata"`
	Error struct {
		Code   int
		Status string
	} `json:"error"`
}

func (g generated) text() string {
	if len(g.Candidates) == 0 || len(g.Candidates[0].Content.Parts) == 0 {
		return ""
	}
	return g.Candidates[0].Content.Parts[0].Text
}

func postGenerate(t *testing.T, h http.Handler, body []byte, fault string) (int, generated) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/models/gemini-2.5-flash:generateContent", bytes.NewReader(body))
	if fault != "" {
		req.Header.Set(FaultHeader, fault)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var g generated
	if err := json.Unmarshal(rec.Body.Bytes(), &g); err != nil {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	return rec.Code, g
}

// The extraction request the Gemini provider sends gets the facts the same request gets through
// chat completions, and faults come back in the API's own error and finish-reason form.
func TestGenerate(t *testing.T) {
	s := newServer(t, Options{})
	want := post(t, s, "/v1/chat/completions", goldenBody(t, "openrouter-reasoning-strict", "01-extract"), nil)
	body := goldenBody(t, "gemini", "01-extract")
	status, g := postGenerate(t, s.Handler(), body, "")
	if status != 200 || g.text() != want.content || g.Candidates[0].FinishReason != "STOP" || g.Usage.Prompt == 0 || g.Usage.Candidates == 0 {
		t.Errorf("%d %+v\nwant %s", status, g, want.content)
	}
	if status, g := postGenerate(t, s.Handler(), body, "truncated"); status != 200 || g.Candidates[0].FinishReason != "MAX_TOKENS" {
		t.Errorf("truncated: %d %+v", status, g)
	}
	if status, g := postGenerate(t, s.Handler(), body, "empty"); status != 200 || len(g.Candidates) != 1 || len(g.Candidates[0].Content.Parts) != 0 {
		t.Errorf("empty: %d %+v", status, g)
	}
	if status, g := postGenerate(t, s.Handler(), body, "429"); status != 429 || g.Error.Code != 429 || g.Error.Status != "RESOURCE_EXHAUSTED" {
		t.Errorf("429: %d %+v", status, g)
	}
	if status, g := postGenerate(t, s.Handler(), goldenBody(t, "gemini", "04-probe"), ""); status != 200 || g.text() != "ok" {
		t.Errorf("probe: %d %+v", status, g)
	}
}

func TestRelayGenerate(t *testing.T) {
	var got map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("%s: %v", r.URL.Path, err)
		}
		_, _ = w.Write([]byte(`{"id": "chatcmpl-1", "model": "m", "choices": [{"message": {"content": "{}"}, "finish_reason": "stop"}],
			"usage": {"prompt_tokens": 2, "completion_tokens": 9, "total_tokens": 11, "completion_tokens_details": {"reasoning_tokens": 5}}}`))
	}))
	defer up.Close()
	h, err := Relay(up.URL + "/v1")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ config, system, want string }{
		"schema message": {
			`{"maxOutputTokens": 5, "responseSchema": {"type": "OBJECT", "properties": {"a": {"nullable": true, "type": "STRING"}}, "property_ordering": ["a"]}}`, "s",
			`"schema":{"properties":{"a":{"anyOf":[{"type":"string"},{"type":"null"}],"default":null}},"type":"object"}`,
		},
		"json schema": {
			`{"maxOutputTokens": 5, "responseJsonSchema": {"type": "object", "additionalProperties": false}}`, "s",
			`"schema":{"additionalProperties":false,"type":"object"}`,
		},
		"schema in prompt": {
			`{"maxOutputTokens": 5}`, `s\n\nYou must respond with valid JSON matching this schema:\n{\"type\": \"object\"}`, `"schema":{"type":"object"}`,
		},
	} {
		got = nil
		status, g := postGenerate(t, h, []byte(`{"contents": [{"parts": [{"text": "q"}], "role": "user"}, {"parts": [{"text": "r"}], "role": "model"}],
			"systemInstruction": {"parts": [{"text": "`+c.system+`"}]}, "generationConfig": `+c.config+`}`), "")
		if status != 200 || g.text() != "{}" || g.Usage.Candidates != 4 || g.Usage.Thoughts != 5 {
			t.Errorf("%s: %d %+v", name, status, g)
		}
		b, _ := json.Marshal(got)
		messages := `"messages":[{"content":"s","role":"system"},{"content":"q","role":"user"},{"content":"r","role":"assistant"}],"model":"gemini-2.5-flash"`
		if !strings.Contains(string(b), c.want) || !strings.Contains(string(b), messages) || !strings.Contains(string(b), `"max_tokens":5`) {
			t.Errorf("%s: relayed %s", name, b)
		}
	}
}
