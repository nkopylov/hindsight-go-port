//go:build oracle

package gemini

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

type dict = map[string]any

func pick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }

var (
	texts = []string{
		`{"facts": []}`, `{"a": [1, 2`, "```json\n{\"a\": 1}\n```", "Sure! {\"a\": 1} done", "", "[1, 2]", "not json", "null",
		"{\"a\": \"x\ny\"}", "Ünïcödé ✓ ответ", "  answer  ", "```\n{\"a\": 1}", "{}", "\"s\"", "42", "{\"a\": 1.0}", "\\ud800",
	}
	finishes = []any{"STOP", "STOP", "STOP", "MAX_TOKENS", "SAFETY", "RECITATION", "PROHIBITED_CONTENT", "MALFORMED_FUNCTION_CALL", nil}
	usages   = []any{
		dict{"promptTokenCount": 7, "candidatesTokenCount": 3, "totalTokenCount": 10},
		dict{"promptTokenCount": 70, "candidatesTokenCount": 3, "cachedContentTokenCount": 40, "thoughtsTokenCount": 12, "totalTokenCount": 85},
		dict{"promptTokenCount": 5}, dict{}, nil,
	}
	errorBodies = []dict{
		{"body": dict{"error": dict{"code": 429, "message": "Resource has been exhausted (e.g. check quota).", "status": "RESOURCE_EXHAUSTED"}}},
		{"body": dict{"error": dict{"code": 400, "message": "it's bad", "status": "INVALID_ARGUMENT", "details": []any{dict{"@type": "x", "n": 1.5, "b": true, "z": nil}}}}},
		{"body": []any{dict{"error": dict{"message": "in a list", "status": "UNAVAILABLE"}}}},
		{"body": []any{1, 2}}, {"body": dict{"error": "a string"}}, {"body": dict{"status": "TOP", "error": nil}},
		{"body": dict{"status": "TOP", "message": "m"}}, {"body": `"text"`}, {"body": ""}, {"body": "{broken"},
		{"body": "upstream connect error", "content_type": "text/plain"}, {"body": "<html>502</html>", "content_type": "text/html; charset=utf-8"},
		{"body": dict{"error": dict{"status": "X"}}, "content_type": "application/problem+json"},
	}
	statuses = []int{400, 401, 403, 404, 408, 409, 422, 429, 429, 429, 500, 502, 503, 503, 504}
)

func genReply(r *rand.Rand) dict {
	switch k := r.IntN(20); {
	case k < 9:
		parts := []any{dict{"text": pick(r, texts)}}
		switch r.IntN(6) {
		case 0:
			parts = append([]any{dict{"text": "thinking", "thought": true}}, parts...)
		case 1:
			parts = append(parts, dict{"text": pick(r, texts)})
		case 2:
			parts = append(parts, dict{"functionCall": dict{"name": "f", "args": dict{"x": 1}}})
		}
		c := dict{"content": dict{"parts": parts, "role": "model"}, "index": 0}
		if f := pick(r, finishes); f != nil {
			c["finishReason"] = f
		}
		b := dict{"candidates": []any{c}}
		if u := pick(r, usages); u != nil {
			b["usageMetadata"] = u
		}
		return dict{"body": b}
	case k < 12:
		return pick(r, []dict{
			{"body": dict{"candidates": []any{dict{"finishReason": pick(r, finishes), "index": 0}}, "usageMetadata": dict{"promptTokenCount": 9}}},
			{"body": dict{"promptFeedback": dict{"blockReason": pick(r, []string{"SAFETY", "OTHER", "BLOCKLIST", "JAILBREAK"})}}},
			{"body": dict{"candidates": []any{dict{"content": dict{"role": "model"}, "finishReason": "STOP"}}}},
			{"body": dict{"candidates": []any{dict{"content": dict{"parts": []any{dict{"text": "only thoughts", "thought": true}}}}}}},
			{"body": dict{}}, {"body": ""}, {"body": "{broken"}, {"body": dict{"candidates": []any{}}},
		})
	case k < 18:
		out := dict{"status": pick(r, statuses)}
		for k, v := range pick(r, errorBodies) {
			out[k] = v
		}
		return out
	case k < 19:
		return dict{"fail": "disconnect"}
	}
	return dict{"fail": "timeout"}
}

var safetyLists = []any{
	nil, []any{}, []any{dict{"category": "HARM_CATEGORY_HARASSMENT", "threshold": "BLOCK_NONE"}},
	[]any{dict{"category": "HARM_CATEGORY_HATE_SPEECH", "threshold": "OFF", "note": "ignored"},
		dict{"threshold": "BLOCK_ONLY_HIGH", "category": "HARM_CATEGORY_DANGEROUS_CONTENT"}},
}

func genFormat(r *rand.Rand) any {
	switch r.IntN(9) {
	case 0, 1:
		return dict{"kind": "retain", "config": dict{"mode": pick(r, []string{"concise", "verbose", "verbatim", "custom"}), "causal": r.IntN(2) == 0,
			"pattern": r.IntN(2) == 0, "optdims": r.IntN(2) == 0, "free_form": r.IntN(2) == 0, "entity_labels": pick(r, []any{nil, []any{
				dict{"key": "tone", "type": "value", "values": []any{dict{"value": "calm"}, dict{"value": "angry"}}, "optional": true},
				dict{"key": "topic", "type": "multi-values", "values": []any{dict{"value": "work"}}, "description": "What it is about"},
				dict{"key": "note", "type": "text"},
			}})}}
	case 2:
		return dict{"kind": "consolidation", "fact_ids": pick(r, []any{[]any{"F1"}, []any{"F1", "F2", "F3"}})}
	case 3:
		return dict{"kind": "dedup"}
	case 4:
		return dict{"kind": "delta"}
	case 5:
		return dict{"kind": "structured", "schema": dict{"type": "object", "properties": genProperties(r, 0), "required": []any{"a"}}}
	}
	return nil
}

func genProperties(r *rand.Rand, depth int) dict {
	out := dict{"a": dict{"type": "string", "description": "the \"a\" field"}}
	for _, k := range []string{"b", "count", "Ünï"} {
		switch r.IntN(8) {
		case 0:
			out[k] = dict{"type": "integer", "minimum": 1}
		case 1:
			out[k] = dict{"type": "array", "items": dict{"type": "string"}}
		case 2:
			out[k] = dict{"type": "boolean", "description": "yes or no"}
		case 3:
			out[k] = dict{"type": "number"}
		case 4:
			if depth < 2 {
				out[k] = dict{"type": "object", "properties": genProperties(r, depth+1), "required": []any{"a"}}
			}
		case 5:
			out[k] = pick(r, []any{dict{"type": "object"}, dict{"type": "array"}, dict{}})
		}
	}
	return out
}

func genArgs(r *rand.Rand) dict {
	var msgs []any
	for range r.IntN(3) {
		msgs = append(msgs, dict{"role": "system", "content": pick(r, []string{"You extract facts.", "", "Second \"system\" text"})})
	}
	for range 1 + r.IntN(3) {
		msgs = append(msgs, dict{"role": pick(r, []string{"user", "user", "assistant"}), "content": pick(r, []string{"hi", "Привет 🧠\n", "", "Return json"})})
	}
	if r.IntN(40) == 0 {
		msgs = []any{dict{"role": "system", "content": "alone"}}
	}
	args := dict{"messages": msgs, "max_retries": r.IntN(5), "scope": pick(r, []string{"memory", "retain_extract_facts", "reflect"})}
	if f := genFormat(r); f != nil {
		args["format"] = f
	}
	replies := make([]any, 1+r.IntN(6))
	for i := range replies {
		replies[i] = genReply(r)
	}
	args["replies"] = replies
	if r.IntN(2) == 0 {
		args["max_completion_tokens"] = pick(r, []int{100, 64000})
	}
	if r.IntN(2) == 0 {
		args["temperature"] = pick(r, []float64{0.1, 0, 1.7})
	}
	if r.IntN(3) == 0 {
		args["max_backoff"] = pick(r, []float64{1.5, 5})
	}
	if s := pick(r, safetyLists); s != nil {
		args["safety"] = s
	}
	if r.IntN(3) == 0 {
		args["bank_safety"] = pick(r, safetyLists)
	}
	if r.IntN(5) == 0 {
		args["service_tier"] = "flex"
	}
	if r.IntN(4) == 0 {
		args["extra_body"] = pick(r, []any{
			dict{"top_p": 0.9, "seed": 7, "temperature": 0.5}, dict{"topK": 40.0, "stop_sequences": []any{"END"}, "max_output_tokens": 9},
			dict{"thinking_config": dict{"thinking_budget": 0}}, dict{"thinkingConfig": dict{"thinkingLevel": "low", "includeThoughts": false}},
			dict{"presence_penalty": 0.5, "frequencyPenalty": 1.5, "candidate_count": 1, "response_logprobs": true, "logprobs": 2}, dict{},
		})
	}
	if r.IntN(6) == 0 {
		args["model"] = pick(r, []string{"models/gemini-2.5-pro", "tunedModels/mine", "google/gemma"})
	}
	if r.IntN(6) == 0 {
		args["base_path"] = pick(r, []string{"/", "/proxy", "/proxy/"})
	}
	return args
}

func decodeArgs(t *testing.T, args any) *pyjson.OrderedMap {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return decode(t, raw).(*pyjson.OrderedMap)
}

// Random calls of every operation's response format against random upstreams (replies of every
// shape, HTTP errors with JSON and other bodies, dropped and hung connections) through the
// reference provider on the real SDK and through LLM.Call give the same requests byte for byte,
// the same sleeps and trace records, and the same result or error.
func TestOracleCall(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r, n := oracletest.Rand(t), oracletest.N()
	calls := make([]oracle.BatchCall, n)
	for i := range calls {
		calls[i] = oracle.BatchCall{Fn: "gemini.call", Args: genArgs(r)}
	}
	res, err := pool.CallMany(context.Background(), calls, 20)
	if err != nil {
		t.Fatal(err)
	}
	mismatches := 0
	for i, want := range res {
		if want.Err != nil {
			t.Fatalf("case %d: %v", i, want.Err)
		}
		diffs := differences(t, runCall(t, decodeArgs(t, calls[i].Args)), decode(t, want.Raw))
		if len(diffs) == 0 {
			continue
		}
		if mismatches++; mismatches <= 5 {
			a, _ := json.Marshal(calls[i].Args)
			t.Errorf("case %d %s", i, a)
			for _, d := range diffs {
				t.Error(d)
			}
		}
	}
	t.Logf("target gemini.call: %d cases, %d mismatches", n, mismatches)
}
