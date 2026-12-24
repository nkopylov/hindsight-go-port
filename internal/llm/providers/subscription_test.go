package providers_test

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/chatgpt"
	"github.com/nkopylov/hindsight-go-port/internal/llm/codex"
	"github.com/nkopylov/hindsight-go-port/internal/llm/none"
	"github.com/nkopylov/hindsight-go-port/internal/llm/nous"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
	"github.com/nkopylov/hindsight-go-port/internal/llm/xaioauth"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var (
	subscriptionDir = filepath.Join("..", "..", "..", "testdata", "llm", "subscriptions")
	subscriptionEnv = []string{"CODEX_HOME", "CODEX_REFRESH_TOKEN_URL_OVERRIDE", "HERMES_PORTAL_BASE_URL", "NOUS_PORTAL_BASE_URL",
		"NOUS_INFERENCE_BASE_URL"}
	httpNoise = regexp.MustCompile(`^(?:connection|accept-encoding|content-length)$`)
)

// anywhere sends every request to one scripted server and keeps its real URL.
type anywhere struct {
	server   *url.URL
	replies  []any
	mu       sync.Mutex
	requests []any
}

func (a *anywhere) RoundTrip(r *http.Request) (*http.Response, error) {
	raw, _ := io.ReadAll(r.Body)
	var body any = string(raw)
	if m, ok := mustLoad(raw).(*pyjson.OrderedMap); ok {
		sorted := object()
		for _, k := range slices.Sorted(slices.Values(m.Keys())) {
			sorted.Set(k, get(m, k))
		}
		body = sorted
	}
	headers := object()
	var names []string
	for k := range r.Header {
		if k = strings.ToLower(k); !httpNoise.MatchString(k) {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	for _, k := range names {
		headers.Set(k, r.Header.Get(k))
	}
	a.mu.Lock()
	a.requests = append(a.requests, object("method", r.Method, "url", r.URL.String(), "headers", headers, "body", body))
	a.mu.Unlock()
	out := r.Clone(r.Context())
	out.URL, out.Host, out.Body = a.server, "", io.NopCloser(bytes.NewReader(raw))
	resp, err := http.DefaultTransport.RoundTrip(out)
	if resp != nil {
		resp.Request = r
	}
	return resp, err
}

func mustLoad(raw []byte) any {
	v, err := pyjson.Loads(raw)
	if err != nil {
		return nil
	}
	return v
}

func (a *anywhere) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	reply := a.replies[min(len(a.requests), len(a.replies))-1]
	a.mu.Unlock()
	text, ok := get(reply, "body").(string)
	if !ok {
		text, _ = pyjson.Dumps(get(reply, "body"), pyjson.Options{})
	}
	switch get(reply, "fail") {
	case "disconnect":
		panic(http.ErrAbortHandler)
	case "cut":
		w.Header().Set("Content-Length", "100000")
		_, _ = io.WriteString(w, text)
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}
	w.Header().Set("Content-Type", "application/json")
	if h, ok := get(reply, "headers").(*pyjson.OrderedMap); ok {
		for k, v := range h.All() {
			w.Header().Set(k, v.(string))
		}
	}
	if n, ok := get(reply, "status").(int64); ok {
		w.WriteHeader(int(n))
	}
	_, _ = io.WriteString(w, text)
}

// signedOut makes home the only place where a login can be found.
func signedOut(t *testing.T) (home string) {
	t.Helper()
	home = t.TempDir()
	setEnv(t, nil)
	for _, k := range subscriptionEnv {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", home)
	return home
}

// useServer sends all requests of impl to rt and records its backoff instead of sleeping.
func useServer(t *testing.T, impl llm.Interface, rt http.RoundTripper, cfg *config.StaticConfig, clk clock.Clock, sleep func(context.Context, time.Duration) error) {
	t.Helper()
	half := func() float64 { return 0.5 }
	switch l := impl.(type) {
	case *codex.LLM:
		l.UseTransport(rt)
		l.Sleep = sleep
	case *nous.LLM:
		l.UseTransport(rt)
		l.Sleep, l.Rand = sleep, half
	case *xaioauth.LLM:
		l.UseTransport(rt)
		l.Sleep = sleep
	case *openaicompat.LLM:
		home, err := chatgpt.Home(cfg)
		if err != nil {
			t.Fatal(err)
		}
		auth, err := chatgpt.Shared(home, clk)
		if err != nil {
			t.Fatal(err)
		}
		auth.Client.Transport = rt
		l.Client, l.Sleep, l.Rand = &http.Client{Transport: rt}, sleep, half
	case none.Unavailable:
	default:
		t.Fatalf("no hooks for %T", impl)
	}
}

// embed is the model id and the vectors of every batch.
func embed(cfg *config.StaticConfig, batches []any, env []string, clk clock.Clock, rt http.RoundTripper) ([]any, error) {
	ctx := context.Background()
	client, err := embeddings.FromConfig(cfg, env)
	if err != nil {
		return nil, err
	}
	client.Backend.Client = &http.Client{Transport: rt}
	client.Backend.Sleep = func(context.Context, time.Duration) error { return nil }
	client.Backend.Login.Client.Transport, client.Backend.Login.Clock = rt, clk
	if err := client.Initialize(ctx); err != nil {
		return nil, err
	}
	content := []any{client.ModelID()}
	for _, batch := range batches {
		var texts []string
		for _, s := range batch.([]any) {
			texts = append(texts, s.(string))
		}
		vectors, err := client.Embed(ctx, texts, embeddings.Document)
		if err != nil {
			return nil, err
		}
		rows := []any{}
		for _, v := range vectors {
			row := []any{}
			for _, f := range v {
				row = append(row, f)
			}
			rows = append(rows, row)
		}
		content = append(content, rows)
	}
	return content, nil
}

func runSubscription(t *testing.T, args *pyjson.OrderedMap) *pyjson.OrderedMap {
	t.Helper()
	home := signedOut(t)
	for name, content := range get(args, "home").(*pyjson.OrderedMap).All() {
		text, ok := content.(string)
		if !ok {
			text = dumps(t, content)
		}
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	up := &anywhere{replies: get(args, "replies").([]any), requests: []any{}}
	srv := httptest.NewServer(up)
	defer srv.Close()
	up.server, _ = url.Parse(srv.URL + "/")
	var env []string
	for k, v := range get(args, "env").(*pyjson.OrderedMap).All() {
		v := strings.ReplaceAll(v.(string), "{home}", home)
		env = append(env, k+"="+v)
		t.Setenv(k, v)
	}
	out := object("content", nil, "usage", nil, "error", nil)
	rec := &recorded{records: []any{}}
	sleeps := []any{}
	err := func() error {
		cfg, err := config.Load(env)
		if err != nil {
			return err
		}
		clk := clock.NewFixed(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC))
		if batches, ok := get(args, "embed").([]any); ok {
			content, err := embed(&cfg.Static, batches, env, clk, up)
			if err == nil {
				out.Set("content", content)
			}
			return err
		}
		timeout := 120.0
		impl, name, model, err := providers.New(cfg, &timeout, clk, rec)
		if err != nil {
			return err
		}
		useServer(t, impl, up, &cfg.Static, clk, func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d.Seconds())
			return nil
		})
		p := &llm.Provider{Name: name, Model: model, Impl: impl, Recorder: rec}
		retries, initial, maxBackoff, calls := 2, 1.0, 60.0, 1
		if n := intPtr(get(args, "max_retries")); n != nil {
			retries = *n
		}
		if f := floatPtr(get(args, "max_backoff")); f != nil {
			maxBackoff = *f
		}
		if n := intPtr(get(args, "calls")); n != nil {
			calls = *n
		}
		scope := strOf(get(args, "scope"))
		if scope == "" {
			scope = "memory"
		}
		for range calls {
			if get(args, "verify") == true {
				if err := impl.VerifyConnection(context.Background()); err != nil {
					return err
				}
				continue
			}
			res, err := p.Call(context.Background(), llm.Request{Messages: messagesOf(get(args, "messages")), ResponseFormat: formatOf(t, get(args, "format")),
				MaxCompletionTokens: intPtr(get(args, "max_completion_tokens")), Temperature: floatPtr(get(args, "temperature")),
				Scope: scope, MaxRetries: &retries, InitialBackoff: &initial, MaxBackoff: &maxBackoff, SkipValidation: true,
				StrictSchema: boolPtr(get(args, "strict"))})
			if err != nil {
				return err
			}
			u := res.Usage
			out.Set("content", res.Content)
			out.Set("usage", object("input_tokens", u.InputTokens, "output_tokens", u.OutputTokens, "total_tokens", u.TotalTokens,
				"cached_tokens", u.CachedTokens, "thoughts_tokens", u.ThoughtsTokens))
		}
		return nil
	}()
	if err != nil {
		e := object("class", llm.PyClassOf(err), "message", strings.ReplaceAll(err.Error(), home, "{home}"))
		if quota, ok := err.(*llm.RateLimitResetError); ok {
			e.Set("retry_at", pyfmt.Isoformat(quota.RetryAt))
		}
		out.Set("error", e)
	}
	out.Set("requests", up.requests)
	out.Set("sleeps", sleeps)
	out.Set("records", rec.records)
	files := object()
	_ = filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) == ".lock" {
			return err
		}
		raw, err := os.ReadFile(path)
		name, _ := filepath.Rel(home, path)
		files.Set(name, string(raw))
		if info, serr := d.Info(); serr == nil && info.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v", name, info.Mode())
		}
		return err
	})
	out.Set("home", files)
	return out
}

// Each subscription provider sends the recorded requests of the reference, wherever they go, and leaves the same results,
// errors, sleeps, trace records and credential files, without a token in the log or in an error. The files come from
// tools/goldens/subscriptions.py.
func TestGoldenSubscriptions(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(subscriptionDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 150 {
		t.Fatalf("%d goldens; run tools/goldens/subscriptions.py", len(files))
	}
	log := slog.Default()
	defer slog.SetDefault(log)
	secret := regexp.MustCompile(`eyJ[\w-]+\.|refresh-\d|xai-\d|id-\d|opaque|prompt: secret`)
	for _, f := range files {
		t.Run(strings.TrimSuffix(filepath.Base(f), ".json"), func(t *testing.T) {
			var logged bytes.Buffer
			slog.SetDefault(slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
			g := readJSON(t, f)
			got := runSubscription(t, get(g, "args").(*pyjson.OrderedMap))
			want := get(g, "want").(*pyjson.OrderedMap)
			if e, ok := get(want, "error").(*pyjson.OrderedMap); ok {
				e.Set("message", strings.Replace(strOf(get(e, "message")), "python -m hindsight_api.engine.providers.xai_oauth_auth login", xaioauth.LoginCommand, 1))
			}
			for _, d := range differences(t, got, want) {
				t.Error(d)
			}
			for _, text := range []string{logged.String(), dumps(t, get(got, "error")), dumps(t, get(got, "records"))} {
				if s := secret.FindString(text); s != "" {
					t.Errorf("%q in %s", s, text)
				}
			}
		})
	}
}
