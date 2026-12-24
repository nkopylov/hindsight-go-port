package providers_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
)

var refreshNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func fakeJWT(name string, life time.Duration) string {
	part := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	return part(map[string]any{"alg": "none"}) + "." + part(map[string]any{"exp": refreshNow.Add(life).Unix(), "sub": name}) + ".c2ln"
}

// rotating is an authorization server whose refresh tokens work once, in front of an API that takes every access token it issued.
type rotating struct {
	mu        sync.Mutex
	refreshes int
	reused    int
	calls     int
	rejected  int
	access    string
	issued    map[string]bool
	entered   chan struct{} // told of a refresh before its answer, when set
	leave     chan struct{}
}

func (s *rotating) RoundTrip(r *http.Request) (*http.Response, error) {
	raw, _ := io.ReadAll(r.Body)
	answer := func(status int, body, kind string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {kind}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	if strings.HasSuffix(r.URL.Path, "/token") {
		var form struct {
			RefreshToken string `json:"refresh_token"`
		}
		if q, err := url.ParseQuery(string(raw)); err == nil && q.Get("refresh_token") != "" {
			form.RefreshToken = q.Get("refresh_token")
		} else if r.Header.Get("X-Nous-Refresh-Token") != "" {
			form.RefreshToken = r.Header.Get("X-Nous-Refresh-Token")
		} else {
			_ = json.Unmarshal(raw, &form)
		}
		if s.entered != nil {
			s.entered <- struct{}{}
			<-s.leave
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if form.RefreshToken != fmt.Sprintf("refresh-%d", s.refreshes) {
			s.reused++
			return answer(400, `{"error":"refresh_token_reused"}`, "application/json")
		}
		s.refreshes++
		s.access = fakeJWT(fmt.Sprintf("access-%d", s.refreshes), 2*time.Hour)
		if s.issued == nil {
			s.issued = map[string]bool{}
		}
		s.issued[s.access] = true
		return answer(200, fmt.Sprintf(`{"access_token":%q,"refresh_token":"refresh-%d","expires_in":7200}`, s.access, s.refreshes), "application/json")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if !s.issued[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")] {
		s.rejected++
		return answer(401, `{"error":{"message":"expired"}}`, "application/json")
	}
	if strings.HasSuffix(r.URL.Path, "/chat/completions") {
		return answer(200, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`, "application/json")
	}
	item := `{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}`
	return answer(200, "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":"+item+"}\n\n"+
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"object\":\"response\",\"status\":\"completed\",\"output\":["+
		item+"]}}\n\n", "text/event-stream")
}

type loginStore struct {
	file string
	text func(access string) string
}

var loginStores = map[string]loginStore{
	"openai-codex": {".codex/auth.json", func(a string) string {
		return `{"auth_mode":"chatgpt","tokens":{"access_token":"` + a + `","refresh_token":"refresh-0","account_id":"acct"}}`
	}},
	"nous": {".hermes/auth.json", func(a string) string {
		return `{"providers":{"nous":{"access_token":"` + a + `","refresh_token":"refresh-0"}}}`
	}},
	"xai-oauth": {".hindsight/xai_oauth.json", func(a string) string {
		return fmt.Sprintf(`{"tokens":{"access_token":%q,"refresh_token":"refresh-0"},"expires_at":%d,"token_endpoint":"https://auth.x.ai/oauth2/token"}`,
			a, refreshNow.Unix()+map[bool]int64{true: 10, false: 7200}[strings.Contains(a, staleMark)])
	}},
	"chatgpt": {".hindsight/chatgpt/credentials.json", func(a string) string {
		return `{"client_id":"c","access_token":"` + a + `","refresh_token":"refresh-0","expires_in":3600,"saved_at":"2026-12-07T11:59:00Z",` +
			`"scopes":["chatgpt.tokens.use.direct"]}`
	}},
}

var staleMark = strings.Split(fakeJWT("stale", 10*time.Second), ".")[1]

// logIn stores a login of provider and returns the file.
func logIn(t *testing.T, provider, access string) string {
	t.Helper()
	path := filepath.Join(signedOut(t), loginStores[provider].file)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(loginStores[provider].text(access)), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func subscriptionLLM(t *testing.T, provider string, rt http.RoundTripper) llm.Interface {
	t.Helper()
	cfg, err := config.Load([]string{"HINDSIGHT_API_LLM_PROVIDER=" + provider})
	if err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFixed(refreshNow)
	impl, _, _, err := providers.New(cfg, nil, clk, nil)
	if err != nil {
		t.Fatal(err)
	}
	useServer(t, impl, rt, &cfg.Static, clk, func(context.Context, time.Duration) error { return nil })
	return impl
}

func ask(ctx context.Context, impl llm.Interface) error {
	res, err := impl.Call(ctx, llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "hi"}}, Scope: "memory"})
	if err == nil && res.Content != "ok" {
		err = fmt.Errorf("content %v", res.Content)
	}
	return err
}

// Calls of several instances that share one store never use a refresh token twice, before the token's expiry and after a 401.
func TestConcurrentCallsRefreshOnce(t *testing.T) {
	for provider := range loginStores {
		for name, access := range map[string]string{"near expiry": fakeJWT("stale", 10*time.Second), "after a 401": fakeJWT("revoked", 2*time.Hour)} {
			t.Run(provider+" "+name, func(t *testing.T) {
				path := logIn(t, provider, access)
				s := &rotating{}
				var wg sync.WaitGroup
				const instances = 3
				impls := make([]llm.Interface, instances)
				for i := range impls {
					impls[i] = subscriptionLLM(t, provider, s)
				}
				for _, impl := range impls {
					for range 4 {
						wg.Go(func() {
							if err := ask(t.Context(), impl); err != nil {
								t.Error(err)
							}
						})
					}
				}
				wg.Wait()
				// As the original's, an instance for Nous takes over the refresh token of another, not its access token.
				want := 1
				if provider == "nous" {
					want = instances
				}
				// A 401 that arrives after another caller's refresh makes these two refresh again, as the original.
				again := name == "after a 401" && (provider == "nous" || provider == "openai-codex")
				if s.refreshes < want || s.refreshes > want && !again || s.reused != 0 {
					t.Errorf("%d refreshes, %d with a spent token", s.refreshes, s.reused)
				}
				if name == "near expiry" && s.rejected != 0 {
					t.Errorf("%d calls with the old token", s.rejected)
				}
				data, _ := os.ReadFile(path)
				if !strings.Contains(string(data), fmt.Sprintf(`"refresh-%d"`, s.refreshes)) || !strings.Contains(string(data), s.access) {
					t.Errorf("the store has not the new tokens: %s", data)
				}
				if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".*tmp")); left != nil {
					t.Errorf("left behind: %v", left)
				}
			})
		}
	}
}

// A caller that gives up during a refresh does not cost the login: the rotated token is stored.
func TestCancelledCallKeepsTheRotatedToken(t *testing.T) {
	for provider := range loginStores {
		t.Run(provider, func(t *testing.T) {
			path := logIn(t, provider, fakeJWT("stale", 10*time.Second))
			s := &rotating{entered: make(chan struct{}), leave: make(chan struct{})}
			impl := subscriptionLLM(t, provider, s)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- ask(ctx, impl) }()
			<-s.entered
			cancel()
			if err := <-done; err == nil {
				t.Error("the cancelled call succeeded")
			}
			close(s.leave)
			for range 200 {
				if data, _ := os.ReadFile(path); strings.Contains(string(data), `"refresh-1"`) {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Error("the rotated token is lost")
		})
	}
}

// A store that cannot be written does not stop the running server. Only chatgpt keeps the rotated refresh token for the
// refresh after the next one, as the original.
func TestReadOnlyStore(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes everywhere")
	}
	for _, provider := range []string{"openai-codex", "chatgpt"} {
		t.Run(provider, func(t *testing.T) {
			path := logIn(t, provider, fakeJWT("stale", 10*time.Second))
			dir := filepath.Dir(path)
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.Chmod(dir, 0o700) }()
			s := &rotating{}
			impl := subscriptionLLM(t, provider, s)
			for range 2 {
				if err := ask(t.Context(), impl); err != nil {
					t.Fatal(err)
				}
			}
			if s.refreshes != 1 {
				t.Errorf("%d refreshes", s.refreshes)
			}
			s.issued = nil
			err := ask(t.Context(), impl)
			if (err == nil) != (provider == "chatgpt") {
				t.Errorf("after the next 401: %v", err)
			}
		})
	}
}

// A chain goes on from a login that is missing, and from one whose quota is used up to a second account of LLM_1_CODEX_HOME.
func TestChainOfLogins(t *testing.T) {
	home := signedOut(t)
	for dir, token := range map[string]string{".codex": "first", "second": "second"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, dir, "auth.json"), []byte(loginStores["openai-codex"].text(token)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var tokens []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		tokens = append(tokens, token)
		if token == "first" {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = fmt.Fprintf(w, `{"error":{"type":"usage_limit_reached","resets_at":%d}}`, refreshNow.Add(time.Hour).Unix())
			return
		}
		_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"delta\":\"ok\"}\n\n")
	}))
	defer srv.Close()
	cfg, err := config.Load([]string{"HINDSIGHT_API_LLM_PROVIDER=nous", `HINDSIGHT_API_LLM_STRATEGY={"mode":"failover"}`,
		"HINDSIGHT_API_LLM_1_PROVIDER=openai-codex", "HINDSIGHT_API_LLM_1_BASE_URL=" + srv.URL,
		"HINDSIGHT_API_LLM_2_PROVIDER=openai-codex", "HINDSIGHT_API_LLM_2_BASE_URL=" + srv.URL,
		"HINDSIGHT_API_LLM_2_CODEX_HOME=" + filepath.Join(home, "second")})
	if err != nil {
		t.Fatal(err)
	}
	p, err := providers.LLM(cfg, providers.Default, clock.NewFixed(refreshNow), nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Call(t.Context(), llm.Request{Messages: []llm.Message{{Role: "user", Content: "hi"}}, Scope: "memory"})
	if err != nil || res.Content != "ok" || strings.Join(tokens, " ") != "first second" {
		t.Errorf("content %v, tokens %v, %v", res.Content, tokens, err)
	}
}
