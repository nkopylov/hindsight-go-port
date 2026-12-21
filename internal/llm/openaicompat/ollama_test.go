package openaicompat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

func newOllama(t *testing.T, provider, base string, numCtx *int) (*LLM, *traced) {
	t.Helper()
	l, err := New(Options{Provider: provider, APIKey: map[bool]string{true: "k"}[provider != "ollama"], Model: "m", BaseURL: base, Timeout: 20, OllamaNumCtx: numCtx})
	if err != nil {
		t.Fatal(err)
	}
	l.Sleep = func(context.Context, time.Duration) error { return nil }
	tr := &traced{}
	l.Recorder = tr
	return l, tr
}

// Structured calls and a configured context window need Ollama's own API; everything else stays on /v1.
func TestOllamaEndpoint(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = io.WriteString(w, `{"message": {"content": "{}"}, "choices": [{"message": {"content": "{}"}, "finish_reason": "stop"}]}`)
	}))
	defer srv.Close()
	n := 8192
	for _, c := range []struct {
		provider string
		numCtx   *int
		rf       llm.ResponseFormat
		want     string
	}{
		{"ollama", nil, nil, "/v1/chat/completions"},
		{"ollama", nil, fmtOnly{}, "/api/chat"},
		{"ollama", &n, nil, "/api/chat"},
		{"ollama-cloud", &n, fmtOnly{}, "/v1/chat/completions"},
		{"lmstudio", &n, fmtOnly{}, "/v1/chat/completions"},
	} {
		l, _ := newOllama(t, c.provider, srv.URL+"/v1", c.numCtx)
		if _, err := l.Call(context.Background(), params(c.rf)); err != nil {
			t.Fatal(err)
		}
		if path != c.want {
			t.Errorf("%s num_ctx %t structured %t: %s, want %s", c.provider, c.numCtx != nil, c.rf != nil, path, c.want)
		}
	}
}

func TestOllamaRetriesAndTrace(t *testing.T) {
	replies := []string{"500 oom", `{"message": {"content": "nope"}, "done_reason": "stop", "prompt_eval_count": 7, "eval_count": 3}`,
		`{"message": {"content": "{\"a\": 1}"}, "done_reason": "stop", "prompt_eval_count": 8, "eval_count": 4}`}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		r := replies[0]
		replies = replies[1:]
		if s, ok := strings.CutPrefix(r, "500 "); ok {
			w.WriteHeader(500)
			r = s
		}
		_, _ = io.WriteString(w, r)
	}))
	defer srv.Close()
	l, tr := newOllama(t, "ollama", srv.URL, nil)
	ctx, seen := recordStages(context.Background())
	res, err := l.Call(ctx, params(fmtOnly{}))
	if err != nil {
		t.Fatal(err)
	}
	if want := (llm.TokenUsage{InputTokens: 8, OutputTokens: 4, TotalTokens: 12}); res.Usage != want {
		t.Errorf("usage %+v", res.Usage)
	}
	if len(*seen) != 3 || (*seen)[2] != "llm.ollama_native.memory.attempt=3/4" {
		t.Errorf("stages %q", *seen)
	}
	var got []string
	for _, r := range tr.records {
		class := "ok"
		if r.Err != nil {
			class = llm.PyClassOf(r.Err)
		}
		got = append(got, fmt.Sprintf("%s %d %s", class, r.Usage.InputTokens, r.FinishReason))
	}
	if want := "UpstreamHTTPError 0 |JSONDecodeError 7 |ok 8 stop"; strings.Join(got, "|") != want {
		t.Errorf("trace %q, want %q", strings.Join(got, "|"), want)
	}
}

func TestOllamaErrors(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		http.Error(w, `{"error": "model 'm' not found"}`, http.StatusNotFound)
	}))
	l, _ := newOllama(t, "ollama", srv.URL, nil)
	_, err := l.Call(context.Background(), params(fmtOnly{}))
	srv.Close()
	var se *llm.StatusError
	if want := "HTTP 404 from " + srv.URL + "/api/chat: {\"error\": \"model 'm' not found\"}\n"; calls != 1 || !errors.As(err, &se) || err.Error() != want {
		t.Errorf("%d calls, %v, want one and %q", calls, err, want)
	}

	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	_, err = l.Call(context.Background(), params(fmtOnly{}))
	if llm.PyClassOf(err) != "ClientConnectorError" || !strings.HasPrefix(err.Error(), "Cannot connect to host 127.0.0.1:"+port+" ssl:default [") {
		t.Errorf("refused connection: %s: %v", llm.PyClassOf(err), err)
	}
}
