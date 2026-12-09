package openaicompat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// reply is one scripted upstream answer: an HTTP status with a body and headers, a chat
// completion, or a transport failure.
type reply struct {
	status  int
	body    string
	headers map[string]string
	content *string
	finish  string
	fail    string // "timeout" blocks until the attempt times out, "conn" refuses
}

type script struct {
	replies []reply
	n       int
}

func (s *script) RoundTrip(req *http.Request) (*http.Response, error) {
	r := s.replies[min(s.n, len(s.replies)-1)]
	s.n++
	switch r.fail {
	case "timeout":
		<-req.Context().Done()
		return nil, req.Context().Err()
	case "conn":
		return nil, errors.New("dial tcp 127.0.0.1:1: connect: connection refused")
	}
	h := http.Header{"Content-Type": {"application/json"}}
	for k, v := range r.headers {
		h.Set(k, v)
	}
	body := r.body
	if r.status == 0 {
		r.status = 200
		msg := map[string]any{"role": "assistant", "content": nil}
		if r.content != nil {
			msg["content"] = *r.content
		}
		var finish any = r.finish
		if r.finish == "-" {
			finish = nil
		}
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}},
			"usage": map[string]any{"prompt_tokens": 7, "completion_tokens": 3, "total_tokens": 10}})
		body = string(b)
	}
	return &http.Response{StatusCode: r.status, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func text(s string) *string { return &s }

type traced struct{ records []llm.CallRecord }

func (t *traced) RecordLLMCall(_ context.Context, r llm.CallRecord) { t.records = append(t.records, r) }

var t0 = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func newScripted(t *testing.T, replies ...reply) (*LLM, *script, *[]float64, *traced) {
	t.Helper()
	l, err := New(Options{Provider: "openrouter", APIKey: "k", Model: "openai/gpt-6-luna", Timeout: 0.05})
	if err != nil {
		t.Fatal(err)
	}
	s := &script{replies: replies}
	l.Client = &http.Client{Transport: s}
	var slept []float64
	l.Sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d.Seconds()); return nil }
	l.Rand = func() float64 { return 0.5 }
	l.Clock = clock.NewFixed(t0)
	tr := &traced{}
	l.Recorder = tr
	return l, s, &slept, tr
}

type fmtOnly struct{}

func (fmtOnly) FormatName() string { return "F" }

func params(rf llm.ResponseFormat) llm.CallParams {
	return llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "hi json"}}, ResponseFormat: rf,
		Scope: "memory", MaxRetries: 3, InitialBackoff: 1, MaxBackoff: 60, SkipValidation: true}
}

func errJSON(msg string) string { return `{"error": {"message": "` + msg + `", "type": "t"}}` }

// The retry table of the reference provider (08 §3.3): which failures are retried, after which
// sleep (exponential, or jittered for HTTP errors), and what is raised at the end.
func TestRetryTable(t *testing.T) {
	ok := reply{content: text(`{"a": 1}`), finish: "stop"}
	cases := []struct {
		name     string
		rf       llm.ResponseFormat
		replies  []reply
		requests int
		sleeps   []float64
		class    string
		msg      string
		want     string
	}{
		{name: "401", replies: []reply{{status: 401, body: errJSON("bad key")}}, requests: 1,
			class: "AuthenticationError", msg: "Error code: 401 - bad key"},
		{name: "403", replies: []reply{{status: 403, body: `forbidden`}}, requests: 1,
			class: "PermissionDeniedError", msg: "Error code: 403"},
		{name: "429 jittered", replies: []reply{{status: 429, body: errJSON("slow down")}}, requests: 4,
			sleeps: []float64{1, 2, 4}, class: "RateLimitError", msg: "Error code: 429 - slow down"},
		{name: "429 short retry-after", replies: []reply{{status: 429, headers: map[string]string{"Retry-After": "30"}}, ok},
			requests: 2, sleeps: []float64{1}, want: `"{\"a\": 1}"`},
		{name: "429 far retry-after", replies: []reply{{status: 429, body: errJSON("quota"), headers: map[string]string{"Retry-After": "3600"}}},
			requests: 1, class: "ProviderRateLimitResetError",
			msg: `Provider quota exhausted (openrouter/openai/gpt-6-luna, scope=memory); retry at 2026-12-07T13:00:00+00:00: ` +
				`HTTP 429: {"message": "quota", "type": "t"}`},
		{name: "429 body window", replies: []reply{{status: 429, body: errJSON("Try again in 5 hours")}}, requests: 1,
			class: "ProviderRateLimitResetError"},
		{name: "429 ratelimit-reset header", replies: []reply{{status: 429, headers: map[string]string{"x-ratelimit-reset-tokens": "6m0s"}}},
			requests: 1, class: "ProviderRateLimitResetError"},
		{name: "400 retried", replies: []reply{{status: 400, body: errJSON("bad")}}, requests: 4, sleeps: []float64{1, 2, 4},
			class: "BadRequestError"},
		{name: "500 then ok", replies: []reply{{status: 502, body: "bad gateway"}, ok}, requests: 2, sleeps: []float64{1}, want: `"{\"a\": 1}"`},
		{name: "timeout", replies: []reply{{fail: "timeout"}}, requests: 4, sleeps: []float64{1, 2, 4}, class: "TimeoutError"},
		{name: "connection", replies: []reply{{fail: "conn"}, {fail: "conn"}, ok}, requests: 3, sleeps: []float64{1, 2}, want: `"{\"a\": 1}"`},
		{name: "length", replies: []reply{{content: text(`{"a"`), finish: "length"}}, requests: 1, class: "OutputTooLongError",
			msg: "LLM output exceeded token limits (openrouter/openai/gpt-6-luna, scope=memory). Input may need to be split into smaller chunks."},
		{name: "content filter", replies: []reply{{finish: "content_filter"}}, requests: 1, class: "ProviderContentPolicyError"},
		{name: "empty content", replies: []reply{{content: text(""), finish: "stop"}}, requests: 4, sleeps: []float64{1, 2, 4},
			class: "ProviderResponseError",
			msg:   "Provider returned empty message content (openrouter/openai/gpt-6-luna, scope=memory, finish_reason=stop, has_tool_calls=False, refusal=False)"},
		{name: "error payload", replies: []reply{{status: 200, body: `{"error": {"message": "boom", "code": 502}}`}}, requests: 1,
			class: "ProviderResponseError", msg: "Provider returned error payload (openrouter/openai/gpt-6-luna, scope=memory): boom"},
		{name: "finish error", replies: []reply{{status: 200, body: `{"provider": "X", "choices": [{"finish_reason": "error", "error": {"message": "died"}, "message": {"content": "x"}}]}`}, ok},
			requests: 2, sleeps: []float64{1}, want: `"{\"a\": 1}"`},
		{name: "free-form strips reasoning", replies: []reply{{content: text("<think>plan</think>\n  answer  "), finish: "stop"}},
			requests: 1, want: `"answer"`},
		{name: "structured strips tags and fences", rf: fmtOnly{},
			replies: []reply{{content: text("<think>x</think>\n```json\n{\"facts\": []}\n```"), finish: "stop"}}, requests: 1, want: `{"facts": []}`},
		{name: "bad json retried then repaired", rf: fmtOnly{}, replies: []reply{{content: text(`{"facts": [1, 2`), finish: "stop"}},
			requests: 4, sleeps: []float64{1, 2, 4}, want: `{"facts": [1, 2]}`},
		{name: "bad json without finish reason", rf: fmtOnly{}, replies: []reply{{content: text(`{"facts": [1, 2`), finish: "-"}},
			requests: 4, sleeps: []float64{1, 2, 4}, class: "JSONDecodeError"},
		{name: "tool_use_failed", rf: fmtOnly{}, replies: []reply{{status: 400,
			body: `{"error": {"error": {"code": "tool_use_failed", "failed_generation": "{\"name\": \"done\", \"arguments\": {\"x\": 1}}"}}}`}},
			requests: 1, want: `{"actions": [{"tool": "done", "x": 1}]}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l, s, slept, _ := newScripted(t, c.replies...)
			res, err := l.Call(context.Background(), params(c.rf))
			if s.n != c.requests {
				t.Errorf("%d requests, want %d", s.n, c.requests)
			}
			if !slices.Equal(*slept, c.sleeps) && (len(*slept) > 0 || len(c.sleeps) > 0) {
				t.Errorf("sleeps %v, want %v", *slept, c.sleeps)
			}
			if c.class != "" {
				if err == nil {
					t.Fatalf("no error, want %s", c.class)
				}
				if got := llm.PyClassOf(err); got != c.class {
					t.Errorf("class %s (%v), want %s", got, err, c.class)
				}
				if c.msg != "" && err.Error() != c.msg {
					t.Errorf("message\n got %q\nwant %q", err.Error(), c.msg)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, _ := pyjson.Dumps(res.Content, pyjson.Options{})
			if got != c.want {
				t.Errorf("content %s, want %s", got, c.want)
			}
		})
	}
}

func TestRateLimitResetAt(t *testing.T) {
	l, _, _, _ := newScripted(t, reply{status: 429, headers: map[string]string{"Retry-After": "3600"}})
	_, err := l.Call(context.Background(), params(nil))
	var rl *llm.RateLimitResetError
	if !errors.As(err, &rl) || !rl.RetryAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("%v", err)
	}
	if !llm.IsTransientRemoteError(&llm.StatusError{Status: 429}) || !llm.IsNonRetryable(&llm.StatusError{Status: 401}) {
		t.Fatal("status classification")
	}
}

// Permits are taken per attempt; retried attempts are traced with their error and the usage
// of the reply they got, and the success with the request's messages as sent.
func TestPermitsAndTrace(t *testing.T) {
	l, _, _, tr := newScripted(t, reply{content: text(""), finish: "stop"}, reply{content: text(`{"a": 1}`), finish: "stop"})
	acquired, released := 0, 0
	p := params(fmtOnly{})
	p.AttemptPermits = func(context.Context) (func(), error) { acquired++; return func() { released++ }, nil }
	if _, err := l.Call(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if acquired != 2 || released != 2 {
		t.Fatalf("permits %d/%d", acquired, released)
	}
	if len(tr.records) != 2 {
		t.Fatalf("%d records", len(tr.records))
	}
	if r := tr.records[0]; r.Err == nil || r.Usage.InputTokens != 7 || r.Messages[0].Content != "hi json" {
		t.Errorf("retried record %+v", r)
	}
	if r := tr.records[1]; r.Err != nil || r.ResponseContent != `{"a": 1}` || r.FinishReason != "stop" ||
		r.Usage.TotalTokens != 10 || !strings.HasPrefix(r.Messages[0].Content, "hi json") {
		t.Errorf("success record %+v", r)
	}
}

func TestVerifyConnectionError(t *testing.T) {
	l, s, slept, _ := newScripted(t, reply{status: 500, body: "down"})
	err := l.VerifyConnection(context.Background())
	if err == nil || err.Error() != "Connection verification failed for openrouter/openai/gpt-6-luna: Error code: 500" {
		t.Fatalf("%v", err)
	}
	if s.n != 3 || !slices.Equal(*slept, []float64{0.5, 1}) {
		t.Fatalf("%d requests, sleeps %v", s.n, *slept)
	}
}

func TestConfigErrors(t *testing.T) {
	for _, c := range []struct {
		o    Options
		want string
	}{
		{Options{Provider: "openrouter", Model: "m"}, "API key is required for openrouter"},
		{Options{Provider: "bogus", Model: "m"}, "OpenAICompatibleLLM only supports"},
		{Options{Provider: "openai", APIKey: "k", Model: "m", CacheAffinity: text("nope")}, "Invalid cache_affinity 'nope'"},
	} {
		if _, err := New(c.o); err == nil || !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("%+v: %v", c.o, err)
		}
	}
	for _, c := range []struct{ provider, base, want string }{
		{"ollama", "", "http://localhost:11434/v1"},
		{"ollama", "http://box:11434", "http://box:11434/v1"},
		{"lmstudio", "http://localhost:1234/", "http://localhost:1234/v1"},
		{"groq", "", "https://api.groq.com/openai/v1"},
		{"openai", "", ""},
		{"openai", "https://x.openai.azure.com/openai?api-version=2024-10-01", "https://x.openai.azure.com/openai"},
	} {
		l, err := New(Options{Provider: c.provider, APIKey: "k", Model: "m", BaseURL: c.base})
		if err != nil || l.BaseURL() != c.want {
			t.Errorf("%s %q: %q %v, want %q", c.provider, c.base, l.BaseURL(), err, c.want)
		}
	}
}
