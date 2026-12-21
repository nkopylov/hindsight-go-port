package fakellm

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWithReflect(t *testing.T) {
	s, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.WithReflect())
	defer srv.Close()
	ask := func(schema string, users ...string) string {
		t.Helper()
		msgs := []map[string]any{{"role": "system", "content": "functions"}}
		for _, u := range users {
			msgs = append(msgs, map[string]any{"role": "user", "content": u})
		}
		req := map[string]any{"model": "m", "messages": msgs}
		if schema != "" {
			req["response_format"] = map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "response", "schema": json.RawMessage(schema)}}
		}
		b, _ := json.Marshal(req)
		resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var out struct {
			Choices []struct {
				Message struct{ Content string }
			}
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || len(out.Choices) != 1 {
			t.Fatalf("%v %+v", err, out)
		}
		return out.Choices[0].Message.Content
	}
	const q = "What is stored?"
	results := "Result of `search_observations`:\n" + `{"observations": [{"id": "o1", "text": "b", "source_facts": [{"id": "f2", "text": "a"}]}]}` +
		"\n\nResult of `recall`:\n" + `{"memories": [{"id": "f1", "text": "c"}, {"id": "f2", "text": "a"}]}` + "\n\n"
	for _, c := range []struct {
		name, schema string
		users        []string
		want         string
	}{
		{"search", "", []string{q + "\n\nCall `recall` now (Search raw memories)."}, `{"query": "What is stored?", "reason": "hsfakellm"}`},
		{"search with the date header", "", []string{"## Current Date and Time\nThe current date and time is 2026-12-21 12:56 UTC.\n\n" + q + "\n\nCall `recall` now (Search raw memories)."},
			`{"query": "What is stored?", "reason": "hsfakellm"}`},
		{"free turn", "", []string{q, results + freeTurn + " of the declared functions."}, `{"call": {"name": "answer_ready", "arguments": {"answer_found": true}}}`},
		{"document", `{"type":"object","properties":{"markdown":{"type":"string"}}}`, []string{q, results + "Call `done` now."},
			`{"answer_found": true, "markdown": "## Known facts\n\n- a\n- b\n- c", "memory_ids": ["f2", "f1"], "mental_model_ids": [], "observation_ids": ["o1"]}`},
		{"nothing found", "", []string{q, "Call `done` now."},
			`{"answer_found": false, "answer": "Nothing is known about this.", "memory_ids": [], "mental_model_ids": [], "observation_ids": []}`},
		{"not a reflect turn", "", []string{"hello"}, "ok"},
	} {
		if got := ask(c.schema, c.users...); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
	if !strings.Contains(ask("", q+"\n\nCall `recall` now."), q) {
		t.Error("the query is not the question")
	}
}
