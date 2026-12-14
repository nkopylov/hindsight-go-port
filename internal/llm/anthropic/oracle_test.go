//go:build oracle

package anthropic

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var (
	contents = []string{
		`{"facts": []}`, `{"a": [1, 2`, "```json\n{\"a\": 1}\n```", "Sure! {\"a\": 1} done", "<think>plan</think>{\"a\": 1}",
		"  answer  ", "", "[1, 2]", "not json", "{\"a\": \"```\\ncode\\n```\"}", "{\"a\": \"x\ny\"}", "Ünïcødé ✓ ответ", `{"call": {"name": "recall"}}`,
	}
	stops    = []any{"end_turn", "end_turn", "end_turn", "max_tokens", "refusal", "content_filter", "stop_sequence", nil}
	statuses = []int{400, 400, 401, 403, 404, 408, 409, 413, 418, 422, 429, 429, 500, 501, 502, 503, 504, 529, 529}
	bodies   = []string{
		`{"type": "error", "error": {"type": "invalid_request_error", "message": "output_config: Extra inputs are not permitted"}}`,
		`{"type": "error", "error": {"type": "invalid_request_error", "message": "output_config.format.schema: For 'array' type, property 'maxItems' is not supported"}}`,
		`{"type": "error", "error": {"type": "overloaded_error", "message": "Overloaded"}, "request_id": null}`,
		`{"error": {"message": "it's \"both\"", "details": {"error_code": "ramp_limit_exceeded"}}}`,
		`{"error": {"details": {"error_code": "thread_not_found"}, "n": [1, 2.5, true, null]}}`,
		`{"error": {"details": {"error_code": 7}}}`, `plain text failure`, ``, `  `, `[1, 2]`, `"str"`, `42`, `null`, `<html>output_config</html>`,
		`{"error": {"message": "max_tokens: 64000 > 8192"}}`, `{"error": {"message": "Привет ✓ \u0007"}}`,
	}
	okBodies = []string{
		`nope`, `[1]`, `null`, `{}`, `{"content": null}`, `{"content": "ab"}`, `{"content": ""}`, `{"content": []}`, `{"content": ["x"]}`,
		`{"content": [{"type": "text", "text": null}], "usage": {"input_tokens": 4, "output_tokens": 1}}`,
		`{"content": [{"type": "text"}]}`, `{"content": 5}`,
	}
	blockSets = []any{
		[]any{map[string]any{"type": "thinking", "thinking": "t", "signature": "s"}, map[string]any{"type": "text", "text": `{"b": 2}`}},
		[]any{map[string]any{"type": "text", "text": `{"b":`}, map[string]any{"type": "unknown", "text": "z"}, map[string]any{"type": "text", "text": ` 2}`}},
		[]any{},
	}
	usages = []any{
		map[string]any{"input_tokens": 7, "output_tokens": 3},
		map[string]any{"input_tokens": 5, "output_tokens": 9, "cache_read_input_tokens": 40, "cache_creation_input_tokens": 2},
		map[string]any{"input_tokens": 5, "output_tokens": 9, "cache_read_input_tokens": nil, "cache_creation_input_tokens": nil},
		map[string]any{"input_tokens": 0, "output_tokens": 0}, nil,
	}
	schemas = []map[string]any{
		{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "array", "minItems": 2, "maxItems": 3, "items": map[string]any{"type": "string", "maxLength": 4}}}},
		{"type": "object", "properties": map[string]any{"maxItems": map[string]any{"type": "string", "minLength": 1}, "é": map[string]any{"$ref": "#/$defs/maxLength"}},
			"$defs": map[string]any{"maxLength": map[string]any{"type": "array", "minItems": 1}}},
	}
	extras = []map[string]any{
		{"temperature": 0.2, "top_k": 40}, {"output_config": map[string]any{"effort": "low"}},
		{"output_config": map[string]any{"effort": "low", "format": map[string]any{"type": "x"}}, "max_tokens": 5}, {"system": "mine"},
	}
)

func pick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }

func genReply(r *rand.Rand) map[string]any {
	switch k := r.IntN(22); {
	case k < 9:
		out := map[string]any{"content": pick(r, contents), "stop": pick(r, stops), "usage": pick(r, usages)}
		if r.IntN(5) == 0 {
			out["blocks"] = pick(r, blockSets)
		}
		return out
	case k < 17:
		return map[string]any{"status": pick(r, statuses), "body": pick(r, bodies)}
	case k < 19:
		out := map[string]any{"status": 200, "body": pick(r, okBodies)}
		if ct := pick(r, []string{"", "text/html; charset=utf-8", "application/problem+JSON"}); ct != "" {
			out["headers"] = map[string]any{"content-type": ct}
		}
		return out
	case k < 20:
		return map[string]any{"fail": "conn"}
	case k < 21:
		return map[string]any{"fail": "read_timeout"}
	}
	return map[string]any{"fail": "timeout"}
}

func genCall(r *rand.Rand) map[string]any {
	msgs := []any{}
	for range r.IntN(3) {
		msgs = append(msgs, map[string]any{"role": "system", "content": pick(r, []string{"You extract facts.", "", "Второй"})})
	}
	for range 1 + r.IntN(3) {
		var content any = pick(r, []string{"hi", "Привет", ""})
		if r.IntN(4) == 0 {
			content = []any{map[string]any{"type": "text", "text": "a", "cache_control": map[string]any{"type": "ephemeral"}}, map[string]any{"type": "text", "text": "b"}}
		}
		msgs = append(msgs, map[string]any{"role": pick(r, []string{"user", "user", "assistant"}), "content": content})
	}
	args := map[string]any{"model": pick(r, []string{"claude-haiku-5-5", "claude-opus-4-1@20250805"}), "messages": msgs,
		"max_retries": r.IntN(4), "scope": pick(r, []string{"memory", "reflect"}), "max_backoff": pick(r, []float64{60, 2.5}),
		"strict": r.IntN(2) == 0, "calls": 1 + r.IntN(2)}
	switch r.IntN(4) {
	case 0:
	case 1:
		args["response_format"] = true
	default:
		args["schema"] = pick(r, schemas)
	}
	replies := make([]any, 1+r.IntN(5))
	for i := range replies {
		replies[i] = genReply(r)
	}
	args["replies"] = replies
	if r.IntN(2) == 0 {
		args["max_completion_tokens"] = pick(r, []int{10, 64000, 100000})
	}
	if r.IntN(3) == 0 {
		args["temperature"] = 0.1
	}
	if r.IntN(3) == 0 {
		args["extra_body"] = pick(r, extras)
	}
	if r.IntN(4) == 0 {
		args["default_headers"] = pick(r, []map[string]any{{"X-Extra": "1"}, {"Authorization": "Bearer other"}})
	}
	if r.IntN(4) == 0 {
		args["base_url"] = pick(r, []string{"http://127.0.0.1:18080", "http://box:1/v1/"})
	}
	return args
}

type fmtOnly struct{}

func (fmtOnly) FormatName() string { return "F" }

func obj(t *testing.T, v any) *pyjson.OrderedMap {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pyjson.Loads(raw)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := out.(*pyjson.OrderedMap)
	return m
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// runGo is the Go side of anthropic.call in the shape of its answer.
func runGo(t *testing.T, args map[string]any) string {
	a := obj(t, args)
	arg := func(k string) any { v, _ := a.Get(k); return v }
	o := Options{Model: arg("model").(string), APIKey: "k", Timeout: 0.03}
	o.BaseURL, _ = arg("base_url").(string)
	o.ExtraBody, _ = arg("extra_body").(*pyjson.OrderedMap)
	if h, ok := arg("default_headers").(*pyjson.OrderedMap); ok {
		for k, v := range h.All() {
			o.DefaultHeaders = append(o.DefaultHeaders, [2]string{k, v.(string)})
		}
	}
	raw, _ := json.Marshal(args["replies"])
	var replies []map[string]any
	if err := json.Unmarshal(raw, &replies); err != nil {
		t.Fatal(err)
	}
	l, up, slept, rec := scripted(o, replies...)
	p := llm.CallParams{Scope: arg("scope").(string), MaxRetries: int(arg("max_retries").(int64)), InitialBackoff: 1,
		MaxBackoff: args["max_backoff"].(float64), StrictSchema: arg("strict").(bool), SkipValidation: true}
	for _, m := range arg("messages").([]any) {
		msg := llm.Message{Role: get(m, "role").(string)}
		msg.Content, _ = get(m, "content").(string)
		msg.Parts, _ = get(m, "content").([]any)
		p.Messages = append(p.Messages, msg)
	}
	if n, ok := arg("max_completion_tokens").(int64); ok {
		i := int(n)
		p.MaxCompletionTokens = &i
	}
	if arg("response_format") == true {
		p.ResponseFormat = fmtOnly{}
	}
	if s, ok := arg("schema").(*pyjson.OrderedMap); ok {
		p.ResponseFormat = jsonschema.FromRaw("held", s)
	}
	var b strings.Builder
	for range arg("calls").(int64) {
		sink := &spans{}
		wrapper := &llm.Provider{Name: provider, Model: o.Model, Impl: l, Recorder: sink}
		res, err := wrapper.Call(context.Background(), llm.Request{Messages: p.Messages, ResponseFormat: p.ResponseFormat,
			MaxCompletionTokens: p.MaxCompletionTokens, Scope: p.Scope, MaxRetries: &p.MaxRetries, InitialBackoff: &p.InitialBackoff,
			MaxBackoff: &p.MaxBackoff, SkipValidation: true, StrictSchema: &p.StrictSchema})
		if err != nil {
			u := sink.records[0].Usage
			fmt.Fprintf(&b, "error %s stash [%d, %d, %d]\n", llmtrace.ErrorText(err), u.InputTokens, u.OutputTokens, u.CachedTokens)
			continue
		}
		fmt.Fprintf(&b, "content %s usage %d %d %d %d\n", jsonText(t, res.Content), res.Usage.InputTokens, res.Usage.OutputTokens,
			res.Usage.TotalTokens, res.Usage.CachedTokens)
	}
	for i, r := range up.requests {
		h := up.headers[i]
		fmt.Fprintf(&b, "request %s %s|%s|%s\n", canonical(t, r), h["authorization"], h["x-extra"], h["anthropic-version"])
	}
	for _, s := range *slept {
		fmt.Fprintf(&b, "sleep %v\n", s)
	}
	for _, r := range rec.records {
		msgs := make([]any, len(r.Messages))
		for i, m := range r.Messages {
			msgs[i] = object("role", m.Role, "content", m.ContentValue())
		}
		class, response := "", ""
		if r.Err != nil {
			class = llm.PyClassOf(r.Err)
		} else {
			response, _ = r.ResponseContent.(string)
		}
		fmt.Fprintf(&b, "span %s %s %q [%d, %d, %d] %s %s\n", r.Scope, canonical(t, []byte(jsonText(t, msgs))), response,
			r.Usage.InputTokens, r.Usage.OutputTokens, r.Usage.CachedTokens, r.FinishReason, class)
	}
	return b.String()
}

func pySummary(t *testing.T, raw json.RawMessage) string {
	v, err := pyjson.Loads(raw)
	if err != nil {
		t.Fatal(err)
	}
	str := func(v any) string { s, _ := v.(string); return s }
	var b strings.Builder
	for _, r := range get(v, "results").([]any) {
		if e := get(r, "error"); e != nil {
			fmt.Fprintf(&b, "error %s: %s stash %s\n", get(e, "class"), get(e, "message"), jsonText(t, get(r, "stash")))
			continue
		}
		u := get(r, "usage")
		fmt.Fprintf(&b, "content %s usage %d %d %d %d\n", jsonText(t, get(r, "content")), get(u, "input_tokens"), get(u, "output_tokens"),
			get(u, "total_tokens"), get(u, "cached_tokens"))
	}
	headers := get(v, "headers").([]any)
	for i, r := range get(v, "requests").([]any) {
		h := headers[i]
		fmt.Fprintf(&b, "request %s %s|%s|%s\n", canonical(t, []byte(jsonText(t, r))), str(get(h, "authorization")), str(get(h, "x-extra")), str(get(h, "anthropic-version")))
	}
	for _, s := range get(v, "sleeps").([]any) {
		fmt.Fprintf(&b, "sleep %v\n", s)
	}
	for _, s := range get(v, "spans").([]any) {
		fmt.Fprintf(&b, "span %s %s %q %s %s %s\n", get(s, "scope"), canonical(t, []byte(jsonText(t, get(s, "messages")))), str(get(s, "response")),
			jsonText(t, get(s, "tokens")), str(get(s, "finish_reason")), str(get(s, "error")))
	}
	return b.String()
}

// Random scripted upstreams through the reference AnthropicLLM.call and through the port give the
// same request bodies and headers, backoff sleeps, traced attempts, and per call the result with its
// usage or the traced error text with the usage of the failed reply.
func TestOracleCall(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r, n := oracletest.Rand(t), oracletest.N()
	calls := make([]oracle.BatchCall, n)
	for i := range calls {
		calls[i] = oracle.BatchCall{Fn: "anthropic.call", Args: genCall(r)}
	}
	res, err := pool.CallMany(context.Background(), calls, 50)
	if err != nil {
		t.Fatal(err)
	}
	mismatches := 0
	for i, want := range res {
		if want.Err != nil {
			t.Fatalf("case %d: %v", i, want.Err)
		}
		w, g := pySummary(t, want.Raw), runGo(t, calls[i].Args.(map[string]any))
		if w != g {
			mismatches++
			if mismatches <= 5 {
				a, _ := json.Marshal(calls[i].Args)
				t.Errorf("case %d %s\npython:\n%s\ngo:\n%s", i, a, w, g)
			}
		}
	}
	t.Logf("target call: %d cases, %d mismatches", n, mismatches)
}

// Every strict schema golden loses the same keywords, and every row of the SDK's class table (with
// and without its error code, and statuses outside it) names the same class and text.
func TestOracleTables(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	var cases []oracletest.Case
	files, err := filepath.Glob(filepath.Join("..", "..", "..", "testdata", "schemas", "*", "*", "strict.json"))
	if err != nil || len(files) < 100 {
		t.Fatalf("%d schema goldens, %v", len(files), err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		cases = append(cases, oracletest.Case{Fn: "anthropic.native_schema", Args: map[string]any{"schema": json.RawMessage(raw)}, Want: func() any {
			v, err := pyjson.Loads(raw)
			if err != nil {
				t.Fatal(err)
			}
			return json.RawMessage(jsonText(t, nativeSchema(v)))
		}})
	}
	add := func(status int, body string) {
		cases = append(cases, oracletest.Case{Fn: "anthropic.error_class", Args: map[string]any{"status": status, "body": body}, Want: func() any {
			e := newStatusError(status, []byte(body))
			return map[string]string{"class": e.Class, "message": e.Msg}
		}})
	}
	for _, line := range strings.Split(strings.TrimSpace(errorClassesTSV), "\n") {
		f := strings.Split(line, "\t")
		status, _ := strconv.Atoi(f[0])
		add(status, fmt.Sprintf(`{"error": {"message": "m", "details": {"error_code": %q}}}`, f[1]))
	}
	for status := 400; status < 600; status++ {
		add(status, "")
		add(status, `{"error": {"details": {"error_code": "other"}}}`)
	}
	oracletest.Run(t, pool, cases)
}
