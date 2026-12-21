//go:build oracle

package openaicompat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var (
	contents = []string{
		`{"facts": []}`, `{"a": [1, 2`, "```json\n{\"a\": 1}\n```", "Sure! {\"a\": 1} done", "<think>plan</think>{\"a\": 1}",
		"plan</think>\n{\"a\": 1}", "{\"a\": \"<think>\"}", "<thinking>\nhalf", "  answer  ", "", "[1, 2]", "not json",
		"```\n{\"a\": 1}", "|startthink|x|endthink|ok", "{\"a\": \"x\ny\"}", "Ünïcødé ✓ ответ",
	}
	finishes = []string{"stop", "stop", "stop", "length", "content_filter", "-", "error", "tool_calls", "end_turn", "weird"}
	statuses = []int{400, 401, 403, 404, 409, 422, 429, 429, 429, 500, 502, 503}
	bodies   = []string{
		`{"error": {"message": "slow down", "type": "rate_limit"}}`, `plain text failure`, ``, `{"detail": {"retry_after": 27}}`,
		`{"detail": {"retry_after": 7200}}`, `{"error": {"message": "Try again in 5 hours"}}`, `{"message": "Wait 10 seconds and try again"}`,
		`{"error": {"message": "Usage cap, reset at 2026-12-08T00:00:00Z"}}`, `{"error": {"message": "reset at 2026-12-08 00:00:00 +0100"}}`,
		`{"error": {"error": {"code": "tool_use_failed", "failed_generation": "{\"name\": \"done\", \"arguments\": {\"x\": 1}}"}}}`,
		`{"error": {"error": {"code": "tool_use_failed", "failed_generation": "nope"}}}`,
		`{"error": {"code": "tool_use_failed", "failed_generation": "{\"name\": \"done\", \"arguments\": {\"x\": 1}}"}}`, `[1, 2]`, `"str"`, `42`,
		`{"error": {"message": "x", "retryAfter": "3600"}}`,
	}
	headerSets = []map[string]string{
		nil, nil, {"retry-after": "30"}, {"retry-after": "3600"}, {"retry-after": "Wed, 09 Dec 2026 10:00:00 GMT"},
		{"retry-after": "junk"}, {"x-ratelimit-reset-requests": "6m0s"}, {"x-ratelimit-reset-tokens": "8.64s"},
		{"x-ratelimit-reset-requests": "1h2m", "x-ratelimit-reset-tokens": "0s"},
	}
	okBodies = []string{
		`{"error": {"message": "boom", "code": 502}}`, `{"choices": []}`,
		`{"provider": "X", "choices": [{"finish_reason": "error", "error": {"message": "died"}, "message": {"content": "x"}}]}`,
		`{"choices": [{"finish_reason": "stop", "provider_specific_fields": {"native_finish_reason": "error"}, "message": {"content": "x"}}]}`,
		`{"choices": [{"finish_reason": "stop"}]}`,
		`{"choices": [{"finish_reason": "stop", "message": {"content": [{"type": "thinking", "thinking": "t"}, {"type": "text", "text": "{\"b\": 2}"}]}}]}`,
		`{"choices": [{"finish_reason": "stop", "message": {"content": null, "refusal": "no", "tool_calls": [{"id": "c"}]}}]}`,
	}
	usages = []map[string]any{
		{"prompt_tokens": 7, "completion_tokens": 3, "total_tokens": 10},
		{"prompt_tokens": 5, "completion_tokens": 9, "total_tokens": 14, "completion_tokens_details": map[string]any{"reasoning_tokens": 4},
			"prompt_tokens_details": map[string]any{"cached_tokens": 2}},
		{"prompt_tokens": 5, "completion_tokens": 9, "total_tokens": 18, "completion_tokens_details": map[string]any{"reasoning_tokens": 4}},
		{"prompt_tokens": 5, "completion_tokens": 2, "completion_tokens_details": map[string]any{"reasoning_tokens": 4}},
	}
	models = []struct{ provider, model string }{
		{"openrouter", "openai/gpt-6-luna"}, {"openrouter", "openai/gpt-4o-mini"}, {"openai", "gpt-5-mini"}, {"openai", "gpt-4o"},
		{"openai", "gpt-4.1"}, {"groq", "openai/gpt-oss-120b"}, {"groq", "deepseek-r1-distill"}, {"ollama", "llama3.2"},
		{"deepseek", "deepseek-reasoner"}, {"minimax", "MiniMax-M3.1"}, {"lmstudio", "qwen"}, {"zai", "glm"},
	}
)

func genReply(r *rand.Rand) map[string]any {
	switch k := r.IntN(20); {
	case k < 9:
		return map[string]any{"content": contents[r.IntN(len(contents))], "finish": finishes[r.IntN(len(finishes))],
			"usage": usages[r.IntN(len(usages))]}
	case k < 16:
		out := map[string]any{"status": statuses[r.IntN(len(statuses))], "body": bodies[r.IntN(len(bodies))]}
		if h := headerSets[r.IntN(len(headerSets))]; h != nil {
			out["headers"] = h
		}
		return out
	case k < 18:
		return map[string]any{"status": 200, "body": okBodies[r.IntN(len(okBodies))]}
	case k < 19:
		return map[string]any{"fail": "conn"}
	}
	return map[string]any{"fail": "timeout"}
}

var ollamaBodies = []string{
	`{"error": "model requires more system memory"}`, `not json`, `[1]`, `{}`, `{"message": null}`, `{"message": {}, "done_reason": "load"}`,
	`{"message": {"content": null, "thinking": "hm"}, "done_reason": "length", "prompt_eval_count": 9, "eval_count": 4}`,
	`{"message": {"content": "", "tool_calls": [{"function": {"name": "f", "arguments": {"a": 1}}}]}, "done_reason": "stop"}`,
	`{"message": {"content": "{\"a\": 1}"}, "done_reason": 5, "prompt_eval_count": null, "eval_count": 3}`,
}

func genOllamaReply(r *rand.Rand) map[string]any {
	switch k := r.IntN(20); {
	case k < 9:
		b := map[string]any{"message": map[string]any{"role": "assistant", "content": contents[r.IntN(len(contents))]}, "prompt_eval_count": 11, "eval_count": 5}
		if f := finishes[r.IntN(len(finishes))]; f != "-" {
			b["done_reason"] = f
		}
		text, _ := json.Marshal(b)
		return map[string]any{"status": 200, "body": string(text)}
	case k < 14:
		return map[string]any{"status": append(statuses, 408)[r.IntN(len(statuses)+1)], "body": []string{bodies[r.IntN(len(bodies))], strings.Repeat("я", 600)}[r.IntN(2)]}
	case k < 17:
		return map[string]any{"status": 200, "body": ollamaBodies[r.IntN(len(ollamaBodies))]}
	case k < 19:
		return map[string]any{"fail": "conn"}
	}
	return map[string]any{"fail": "timeout"}
}

func genCall(r *rand.Rand) map[string]any {
	m := models[r.IntN(len(models))]
	msgs := []any{}
	if r.IntN(3) > 0 {
		msgs = append(msgs, map[string]any{"role": "system", "content": "You extract facts."})
	}
	for range 1 + r.IntN(2) {
		msgs = append(msgs, map[string]any{"role": []string{"user", "user", "assistant"}[r.IntN(3)],
			"content": []string{"hi", "Return json please", "Привет"}[r.IntN(3)]})
	}
	args := map[string]any{
		"provider": m.provider, "model": m.model, "messages": msgs, "max_retries": r.IntN(4),
		"response_format": r.IntN(2) == 0, "scope": []string{"memory", "retain_extract_facts", "reflect"}[r.IntN(3)],
		"max_backoff": []float64{60, 2.5, 100000}[r.IntN(3)],
	}
	replies := make([]any, 1+r.IntN(5))
	for i := range replies {
		replies[i] = genReply(r)
	}
	if m.provider == "ollama" {
		if r.IntN(2) == 0 {
			args["ollama_num_ctx"] = []int{1, 8192}[r.IntN(2)]
		}
		if args["response_format"] == true || args["ollama_num_ctx"] != nil {
			for i := range replies {
				replies[i] = genOllamaReply(r)
			}
		}
	}
	args["replies"] = replies
	if r.IntN(2) == 0 {
		args["max_completion_tokens"] = []int{100, 20000, 64000}[r.IntN(3)]
	}
	if r.IntN(2) == 0 {
		args["temperature"] = []float64{0.1, 0.0, 1.7}[r.IntN(3)]
	}
	if r.IntN(3) == 0 {
		args["reasoning_effort"] = "low"
	}
	if r.IntN(3) == 0 {
		args["groq_service_tier"] = "flex"
	}
	if r.IntN(4) == 0 {
		args["extra_body"] = map[string]any{"provider": map[string]any{"order": []any{"openai"}}, "top_k": 5}
		if m.provider == "ollama" {
			args["extra_body"] = []map[string]any{
				{"think": "low", "keep_alive": "5m", "options": map[string]any{"num_ctx": 4096, "seed": 1, "temperature": 0.7}},
				{"options": map[string]any{}}, {"format": "json", "model": "other"},
			}[r.IntN(3)]
		}
	}
	if r.IntN(5) == 0 {
		args["base_url"] = []string{"http://127.0.0.1:18080/v1/", "http://127.0.0.1:18080/v1", "https://openrouter.ai/api/v1", "http://box:11434"}[r.IntN(4)]
	}
	return args
}

type replayed struct {
	mu      sync.Mutex
	replies []map[string]any
	bodies  []json.RawMessage
}

func (s *replayed) RoundTrip(req *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(req.Body)
	s.mu.Lock()
	s.bodies = append(s.bodies, body)
	r := s.replies[min(len(s.bodies)-1, len(s.replies)-1)]
	s.mu.Unlock()
	switch r["fail"] {
	case "timeout":
		<-req.Context().Done()
		return nil, req.Context().Err()
	case "conn":
		if strings.HasSuffix(req.URL.Path, "/api/chat") {
			return nil, io.EOF
		}
		return nil, fmt.Errorf("dial tcp: connection refused")
	}
	status, _ := r["status"].(float64)
	h := http.Header{"Content-Type": {"application/json"}}
	if hs, ok := r["headers"].(map[string]any); ok {
		for k, v := range hs {
			h.Set(k, v.(string))
		}
	}
	text, _ := r["body"].(string)
	if status == 0 {
		status = 200
		finish := any(r["finish"])
		if finish == "-" {
			finish = nil
		}
		b, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": r["content"]}, "finish_reason": finish}},
			"usage":   r["usage"],
		})
		text = string(b)
	}
	return &http.Response{StatusCode: int(status), Header: h, Body: io.NopCloser(strings.NewReader(text)), Request: req}, nil
}

type callOut struct {
	Content  json.RawMessage                  `json:"content"`
	Usage    *llm.TokenUsage                  `json:"usage"`
	Error    *struct{ Class, Message string } `json:"error"`
	Requests []json.RawMessage                `json:"requests"`
	Sleeps   []float64                        `json:"sleeps"`
	Spans    []span                           `json:"spans"`
}

type span struct {
	Error        *string       `json:"error"`
	Content      string        `json:"content"`
	Usage        [3]int64      `json:"usage"`
	FinishReason string        `json:"finish_reason"`
	Messages     []llm.Message `json:"messages"`
}

func canon(t *testing.T, raw json.RawMessage) string {
	if len(raw) == 0 {
		return "null"
	}
	v, err := pyjson.Loads(raw)
	if err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	s, _ := pyjson.Dumps(v, pyjson.Options{})
	return s
}

func summary(t *testing.T, o callOut) string {
	var b strings.Builder
	for _, r := range o.Requests {
		c, err := jcs.Canonicalize(r)
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString(string(c) + "\n")
	}
	fmt.Fprintf(&b, "sleeps %v\n", o.Sleeps)
	if o.Error != nil {
		fmt.Fprintf(&b, "error %s: %s\n", o.Error.Class, o.Error.Message)
	} else {
		fmt.Fprintf(&b, "content %s usage %+v\n", canon(t, o.Content), *o.Usage)
	}
	for _, sp := range o.Spans {
		j, _ := json.Marshal(sp)
		b.WriteString("span " + string(j) + "\n")
	}
	return b.String()
}

func runGo(t *testing.T, args map[string]any) callOut {
	raw, _ := json.Marshal(args)
	var a struct {
		Provider, Model, BaseURL, Scope  string
		ReasoningEffort, GroqServiceTier *string
		OllamaNumCtx                     *int
		ExtraBody                        json.RawMessage
		Messages                         []llm.Message
		MaxRetries                       int
		ResponseFormat                   bool
		MaxCompletionTokens              *int
		Temperature                      *float64
		MaxBackoff                       float64
		Replies                          []map[string]any
	}
	dec := json.NewDecoder(strings.NewReader(strings.NewReplacer(`"base_url"`, `"BaseURL"`, `"reasoning_effort"`, `"ReasoningEffort"`,
		`"groq_service_tier"`, `"GroqServiceTier"`, `"extra_body"`, `"ExtraBody"`, `"ollama_num_ctx"`, `"OllamaNumCtx"`, `"max_retries"`, `"MaxRetries"`,
		`"response_format"`, `"ResponseFormat"`, `"max_completion_tokens"`, `"MaxCompletionTokens"`, `"max_backoff"`, `"MaxBackoff"`).Replace(string(raw))))
	if err := dec.Decode(&a); err != nil {
		t.Fatal(err)
	}
	o := Options{Provider: a.Provider, Model: a.Model, BaseURL: a.BaseURL, APIKey: "k", ReasoningEffort: a.ReasoningEffort,
		GroqServiceTier: a.GroqServiceTier, Timeout: 0.05, OllamaNumCtx: a.OllamaNumCtx}
	if len(a.ExtraBody) > 0 {
		v, _ := pyjson.Loads(a.ExtraBody)
		o.ExtraBody = v.(*pyjson.OrderedMap)
	}
	l, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	s := &replayed{replies: a.Replies}
	l.Client = &http.Client{Transport: s}
	var out callOut
	l.Sleep = func(_ context.Context, d time.Duration) error {
		out.Sleeps = append(out.Sleeps, d.Seconds())
		return nil
	}
	rec := &traced{}
	l.Recorder = rec
	l.Rand = func() float64 { return 0.5 }
	l.Clock = clock.NewFixed(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC))
	p := llm.CallParams{Messages: a.Messages, MaxCompletionTokens: a.MaxCompletionTokens, Temperature: a.Temperature,
		Scope: a.Scope, MaxRetries: a.MaxRetries, InitialBackoff: 1, MaxBackoff: a.MaxBackoff, SkipValidation: true}
	if a.ResponseFormat {
		p.ResponseFormat = fmtOnly{}
	}
	res, err := l.Call(context.Background(), p)
	if err != nil {
		out.Error = &struct{ Class, Message string }{llm.PyClassOf(err), err.Error()}
	} else {
		c, _ := pyjson.Dumps(res.Content, pyjson.Options{})
		out.Content = json.RawMessage(c)
		out.Usage = &res.Usage
	}
	out.Requests = s.bodies
	for _, r := range rec.records {
		content, _ := r.ResponseContent.(string)
		sp := span{Content: content, Usage: [3]int64{r.Usage.InputTokens, r.Usage.OutputTokens, r.Usage.CachedTokens},
			FinishReason: r.FinishReason, Messages: r.Messages}
		if r.Err != nil {
			e := llm.PyClassOf(r.Err) + ": " + r.Err.Error()
			sp.Error = &e
		}
		out.Spans = append(out.Spans, sp)
	}
	if out.Sleeps == nil {
		out.Sleeps = []float64{}
	}
	return out
}

// Random scripted upstreams (completions of every shape, HTTP errors with rate-limit headers and
// bodies, refused and hung connections) through the reference OpenAICompatibleLLM.call and
// through LLM.Call give the same request bodies, backoff sleeps, and result or error text.
func TestOracleCall(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r, n := oracletest.Rand(t), oracletest.N()
	calls := make([]oracle.BatchCall, n)
	for i := range calls {
		calls[i] = oracle.BatchCall{Fn: "openaicompat.call", Args: genCall(r)}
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
		var py callOut
		if err := json.Unmarshal(want.Raw, &py); err != nil {
			t.Fatal(err)
		}
		if py.Sleeps == nil {
			py.Sleeps = []float64{}
		}
		w, g := summary(t, py), summary(t, runGo(t, calls[i].Args.(map[string]any)))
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

var textPieces = []string{
	"<think>", "</think>", "<thinking>", "</thinking>", "<thought>", "</thought>", "<reasoning>", "</reasoning>",
	"|startthink|", "|endthink|", "```", "```json", "\n", "\n", " ", "\t", "  ", "{", "}", "[", "]", "\"", ":", ",",
	`{"a": 1}`, `[1, 2]`, `"s"`, "1", "null", "plan", "ответ", "🧠", " ", " ", "x\ny", "\r\n",
}

func genText(r *rand.Rand) string {
	var b strings.Builder
	for range r.IntN(14) {
		b.WriteString(textPieces[r.IntN(len(textPieces))])
	}
	return b.String()
}

func genUsage(r *rand.Rand) map[string]any {
	n := func() any {
		switch r.IntN(6) {
		case 0:
			return nil
		case 1:
			return 0
		}
		return r.IntN(50)
	}
	u := map[string]any{}
	for _, k := range []string{"prompt_tokens", "completion_tokens", "total_tokens"} {
		if r.IntN(5) > 0 {
			u[k] = n()
		}
	}
	if r.IntN(2) == 0 {
		u["completion_tokens_details"] = map[string]any{"reasoning_tokens": n()}
	}
	if r.IntN(3) == 0 {
		u["prompt_tokens_details"] = map[string]any{"cached_tokens": n()}
	}
	return u
}

// The reply-cleaning helpers and the usage reading equal the reference's on random inputs.
func TestOracleHelpers(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r, n := oracletest.Rand(t), oracletest.N()
	targets := []struct {
		fn    string
		gen   func() map[string]any
		local func(a map[string]any) any
	}{
		{"openaicompat.strip_reasoning_tags", func() map[string]any { return map[string]any{"text": genText(r)} },
			func(a map[string]any) any { return stripReasoningTags(a["text"].(string)) }},
		{"openaicompat.strip_code_fences", func() map[string]any { return map[string]any{"text": genText(r)} },
			func(a map[string]any) any { return stripCodeFences(a["text"].(string)) }},
		{"openaicompat.visible_token_usage", func() map[string]any { return map[string]any{"usage": genUsage(r)} },
			func(a map[string]any) any {
				b, _ := json.Marshal(map[string]any{"usage": a["usage"]})
				v, _ := pyjson.Loads(b)
				u := visibleUsage(v)
				return map[string]any{"input_tokens": u.InputTokens, "output_tokens": u.OutputTokens, "total_tokens": u.TotalTokens,
					"cached_tokens": u.CachedTokens, "thoughts_tokens": u.ThoughtsTokens}
			}},
	}
	for _, tg := range targets {
		calls := make([]oracle.BatchCall, n)
		for i := range calls {
			calls[i] = oracle.BatchCall{Fn: tg.fn, Args: tg.gen()}
		}
		res, err := pool.CallMany(context.Background(), calls, 500)
		if err != nil {
			t.Fatal(err)
		}
		mismatches := 0
		for i, want := range res {
			if want.Err != nil {
				t.Fatalf("%s case %d: %v", tg.fn, i, want.Err)
			}
			g, _ := json.Marshal(tg.local(calls[i].Args.(map[string]any)))
			wc, _ := jcs.Canonicalize(want.Raw)
			gc, _ := jcs.Canonicalize(g)
			if string(wc) != string(gc) {
				mismatches++
				if mismatches <= 5 {
					a, _ := json.Marshal(calls[i].Args)
					t.Errorf("%s %s\npython %s\n    go %s", tg.fn, a, want.Raw, g)
				}
			}
		}
		t.Logf("target %s: %d cases, %d mismatches", tg.fn, n, mismatches)
	}
}
