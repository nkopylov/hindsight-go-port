package dimension

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
)

func load(t *testing.T, env ...string) *config.StaticConfig {
	t.Helper()
	c, err := config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	return &c.Static
}

type stub struct {
	mu      sync.Mutex
	bodies  []string
	reqs    []*http.Request
	replies []func(w http.ResponseWriter)
}

func vector(dim int) string { return base64.StdEncoding.EncodeToString(make([]byte, 4*dim)) }

func okReply(dim int) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		_, _ = io.WriteString(w, `{"object":"list","data":[{"object":"embedding","index":0,"embedding":"`+vector(dim)+`"}],"model":"m"}`)
	}
}

func statusReply(code int, body string, headers ...string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		for i := 0; i+1 < len(headers); i += 2 {
			w.Header().Set(headers[i], headers[i+1])
		}
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
}

func (s *stub) start(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		n := len(s.bodies)
		s.bodies = append(s.bodies, string(b))
		s.reqs = append(s.reqs, r)
		reply := s.replies[min(n, len(s.replies)-1)]
		s.mu.Unlock()
		reply(w)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func noSleep(slept *[]time.Duration) func(context.Context, time.Duration) error {
	return func(_ context.Context, d time.Duration) error {
		*slept = append(*slept, d)
		return nil
	}
}

func TestDimensionWithoutProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("probe request sent")
	}))
	defer srv.Close()
	for _, tc := range []struct {
		env  []string
		want string
	}{
		{[]string{"HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=text-embedding-3-small"}, "openai:text-embedding-3-small:1536"},
		{[]string{"HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=text-embedding-3-large"}, "openai:text-embedding-3-large:3072"},
		{[]string{"HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=text-embedding-ada-002"}, "openai:text-embedding-ada-002:1536"},
		{[]string{"HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=text-embedding-3-large", "HINDSIGHT_API_EMBEDDINGS_OPENAI_DIMENSIONS=256"}, "openai:text-embedding-3-large:256"},
		{[]string{"HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=openai/text-embedding-3-small", "HINDSIGHT_API_EMBEDDINGS_OPENAI_DIMENSIONS=1536"}, "openai:openai/text-embedding-3-small:1536"},
		{[]string{"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openrouter", "HINDSIGHT_API_EMBEDDINGS_OPENROUTER_MODEL=openai/text-embedding-3-small", "HINDSIGHT_API_EMBEDDINGS_OPENAI_DIMENSIONS=1536"}, "openai:openai/text-embedding-3-small:1536"},
	} {
		env := append([]string{"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_LLM_API_KEY=k", "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=" + srv.URL + "/v1"}, tc.env...)
		r, err := Resolve(context.Background(), load(t, env...), nil)
		if err != nil {
			t.Fatal(err)
		}
		if r.ModelID != tc.want {
			t.Errorf("%v: model id %q, want %q", tc.env, r.ModelID, tc.want)
		}
	}
}

func TestProbe(t *testing.T) {
	s := &stub{replies: []func(http.ResponseWriter){okReply(1536)}}
	srv := s.start(t)
	st := load(t, "HINDSIGHT_API_EMBEDDINGS_PROVIDER=OpenAI", "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=sk-1",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=openai/text-embedding-3-small",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL="+srv.URL+"/v1?api-version=2024-01&blank=&api-version=x&q=a+b")
	r, err := Resolve(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r != (Result{1536, "openai:openai/text-embedding-3-small:1536"}) {
		t.Errorf("result %+v", r)
	}
	if len(s.reqs) != 1 {
		t.Fatalf("%d requests", len(s.reqs))
	}
	req := s.reqs[0]
	if got := req.URL.RequestURI(); got != "/v1/embeddings?api-version=2024-01&q=a+b" {
		t.Errorf("request URI %q", got)
	}
	if req.Header.Get("Authorization") != "Bearer sk-1" || req.Header.Get("User-Agent") != userAgent || req.Header.Get("Content-Type") != "application/json" {
		t.Errorf("headers %v", req.Header)
	}
	if want := `{"model":"openai/text-embedding-3-small","input":["test"],"encoding_format":"base64"}`; s.bodies[0] != want {
		t.Errorf("body %s, want %s", s.bodies[0], want)
	}
}

func TestProbeDecimalVector(t *testing.T) {
	s := &stub{replies: []func(http.ResponseWriter){func(w http.ResponseWriter) {
		_, _ = io.WriteString(w, `{"data":[{"index":0,"embedding":[0.1,0.2,0.3]}]}`)
	}}}
	srv := s.start(t)
	b := &Backend{Model: "m", BaseURL: srv.URL + "/v1/", APIKey: "k"}
	d, err := b.Dimension(context.Background())
	if err != nil || d != 3 {
		t.Fatalf("dimension %d, %v", d, err)
	}
	if s.reqs[0].URL.Path != "/v1/embeddings" {
		t.Errorf("path %s", s.reqs[0].URL.Path)
	}
}

func TestProbeBodyExtraBody(t *testing.T) {
	for _, tc := range []struct{ extra, want string }{
		{"", `{"model":"m/é","input":["test"],"encoding_format":"base64"}`},
		{`{}`, `{"model":"m/é","input":["test"],"encoding_format":"base64"}`},
		{`[]`, `{"model":"m/é","input":["test"],"encoding_format":"base64"}`},
		{`{"provider": {"order": ["openai"], "allow_fallbacks": false}}`, `{"model":"m/é","input":["test"],"encoding_format":"base64","provider":{"order":["openai"],"allow_fallbacks":false}}`},
		{`{"encoding_format": "float", "model": "x", "n": 1.0, "big": 12345678901234567890}`, `{"model":"x","input":["test"],"encoding_format":"float","n":1.0,"big":12345678901234567890}`},
	} {
		env := []string{"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_LLM_API_KEY=k", "HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=m/é"}
		if tc.extra != "" {
			env = append(env, "HINDSIGHT_API_EMBEDDINGS_OPENAI_EXTRA_BODY="+tc.extra)
		}
		b, err := FromConfig(load(t, env...), nil)
		if err != nil {
			t.Fatal(err)
		}
		got, err := b.ProbeBody()
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.want {
			t.Errorf("extra %s: body %s, want %s", tc.extra, got, tc.want)
		}
	}
	_, err := FromConfig(load(t, "HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_LLM_API_KEY=k", `HINDSIGHT_API_EMBEDDINGS_OPENAI_EXTRA_BODY=["x"]`), nil)
	var ce *config.Error
	if !errors.As(err, &ce) {
		t.Errorf("list extra body: %v", err)
	}
}

func TestFromConfig(t *testing.T) {
	b, err := FromConfig(load(t, "HINDSIGHT_API_EMBEDDINGS_PROVIDER=openrouter", "HINDSIGHT_API_OPENROUTER_API_KEY=or", "HINDSIGHT_API_LLM_API_KEY=llm"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if b.BaseURL != openRouterBaseURL || b.APIKey != "or" || b.Model != "perplexity/pplx-embed-v1-0.6b" || b.ProviderName() != "openai" {
		t.Errorf("openrouter backend %+v", b)
	}
	if b.MaxRetries != 4 || b.Retry != (RetryPolicy{4, 0.5, 4.0, 15.0}) || b.Timeout != 60*time.Second {
		t.Errorf("retry settings %+v", b)
	}
	b, err = FromConfig(load(t, "HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_LLM_API_KEY=llm"), []string{"OPENAI_BASE_URL=http://gw/v1"})
	if err != nil {
		t.Fatal(err)
	}
	if b.BaseURL != "http://gw/v1" || b.APIKey != "llm" || b.Model != "text-embedding-3-small" {
		t.Errorf("openai backend %+v", b)
	}
	b, err = FromConfig(load(t, "HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_LLM_API_KEY=llm"), nil)
	if err != nil || b.BaseURL != defaultOpenAIBaseURL {
		t.Errorf("default base URL %v %v", b, err)
	}

	for _, tc := range []struct {
		env         []string
		unsupported bool
		msg         string
	}{
		{[]string{"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai"}, false, "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY or HINDSIGHT_API_LLM_API_KEY is required when HINDSIGHT_API_EMBEDDINGS_PROVIDER is 'openai'"},
		{[]string{"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openrouter", "HINDSIGHT_API_EMBEDDINGS_OPENROUTER_API_KEY="}, false, "HINDSIGHT_API_EMBEDDINGS_OPENROUTER_API_KEY, HINDSIGHT_API_OPENROUTER_API_KEY, or HINDSIGHT_API_LLM_API_KEY is required when HINDSIGHT_API_EMBEDDINGS_PROVIDER is 'openrouter'"},
		{[]string{"HINDSIGHT_API_EMBEDDINGS_PROVIDER=Onnx"}, true, "unsupported configuration: HINDSIGHT_API_EMBEDDINGS_PROVIDER=Onnx (only openai, openrouter, tei)"},
		{[]string{}, true, "unsupported configuration: HINDSIGHT_API_EMBEDDINGS_PROVIDER=local (only openai, openrouter, tei)"},
		{[]string{"HINDSIGHT_API_EMBEDDINGS_PROVIDER=Foo"}, false, "Unknown embeddings provider: foo. Supported: 'local', 'onnx', 'tei', 'openai', 'openai-codex', 'openrouter', 'requesty', 'cohere', 'google', 'zeroentropy', 'hindsight', 'nvidia', 'litellm', 'litellm-sdk'"},
	} {
		_, err := FromConfig(load(t, tc.env...), nil)
		var ue *config.UnsupportedError
		if err == nil || err.Error() != tc.msg || errors.As(err, &ue) != tc.unsupported {
			t.Errorf("%v: error %v, want %q (unsupported %t)", tc.env, err, tc.msg, tc.unsupported)
		}
	}
}

func retryBackend(url string, transport, outer int, slept *[]time.Duration) *Backend {
	return &Backend{Model: "m", BaseURL: url, APIKey: "k", MaxRetries: transport,
		Retry: RetryPolicy{MaxRetries: outer, InitialBackoff: 0.5, MaxBackoff: 4, BudgetSeconds: 15},
		Sleep: noSleep(slept), Rand: func() float64 { return 0.5 }}
}

func TestRetries(t *testing.T) {
	for _, tc := range []struct {
		name             string
		replies          []func(http.ResponseWriter)
		transport, outer int
		wantReqs         int
		wantDim          int
		wantErr          string
		wantSleeps       []time.Duration
	}{
		{"500 exhausts both layers", []func(http.ResponseWriter){statusReply(500, `{"error":{"message":"boom"}}`)}, 1, 1, 4, 0, "Error code: 500 - boom",
			[]time.Duration{437500 * time.Microsecond, 500 * time.Millisecond, 437500 * time.Microsecond}},
		{"400 is permanent", []func(http.ResponseWriter){statusReply(400, `{"error":{"code":"x"}}`)}, 3, 3, 1, 0, "Error code: 400", nil},
		{"429 then ok", []func(http.ResponseWriter){statusReply(429, "slow", "Retry-After", "2"), okReply(8)}, 1, 0, 2, 8, "", []time.Duration{2 * time.Second}},
		{"x-should-retry false is retried by the policy", []func(http.ResponseWriter){statusReply(503, "no", "x-should-retry", "false"), okReply(4)}, 2, 1, 2, 4, "", []time.Duration{500 * time.Millisecond}},
		{"retry-after over two minutes", []func(http.ResponseWriter){statusReply(429, "", "retry-after-ms", "121000"), okReply(4)}, 2, 0, 1, 0, "Error code: 429", nil},
		{"409 transport backoff grows", []func(http.ResponseWriter){statusReply(409, ""), statusReply(409, ""), statusReply(409, ""), okReply(2)}, 3, 0, 4, 2, "",
			[]time.Duration{437500 * time.Microsecond, 875 * time.Millisecond, 1750 * time.Millisecond}},
		{"empty data", []func(http.ResponseWriter){func(w http.ResponseWriter) { _, _ = io.WriteString(w, `{"data":[]}`) }}, 2, 2, 1, 0, "No embedding data received", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &stub{replies: tc.replies}
			srv := s.start(t)
			var slept []time.Duration
			d, err := retryBackend(srv.URL, tc.transport, tc.outer, &slept).Dimension(context.Background())
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Errorf("error %v, want %q", err, tc.wantErr)
				}
			} else if err != nil || d != tc.wantDim {
				t.Errorf("dimension %d, %v", d, err)
			}
			if len(s.bodies) != tc.wantReqs {
				t.Errorf("%d requests, want %d", len(s.bodies), tc.wantReqs)
			}
			if !equalDurations(slept, tc.wantSleeps) {
				t.Errorf("sleeps %v, want %v", slept, tc.wantSleeps)
			}
		})
	}
}

func TestConnectionErrorIsRetried(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	var slept []time.Duration
	_, err := retryBackend(url, 1, 2, &slept).Dimension(context.Background())
	var ce *ConnectionError
	if !errors.As(err, &ce) || err.Error() != "Connection error." {
		t.Fatalf("error %v", err)
	}
	if len(slept) != 5 {
		t.Errorf("sleeps %v, want 3 transport + 2 policy", slept)
	}
}

func TestRetryBudget(t *testing.T) {
	s := &stub{replies: []func(http.ResponseWriter){statusReply(502, "")}}
	srv := s.start(t)
	var slept []time.Duration
	b := retryBackend(srv.URL, 0, 10, &slept)
	b.Retry.BudgetSeconds = 1.7
	if _, err := b.Dimension(context.Background()); err == nil || !strings.HasPrefix(err.Error(), "Error code: 502") {
		t.Fatalf("error %v", err)
	}
	if len(slept) != 3 || slept[0] != 500*time.Millisecond || slept[2] > 200*time.Millisecond {
		t.Errorf("sleeps %v", slept)
	}
}

func equalDurations(a, b []time.Duration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if d := a[i] - b[i]; d > time.Microsecond || d < -time.Microsecond {
			return false
		}
	}
	return true
}
