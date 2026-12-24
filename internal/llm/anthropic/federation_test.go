package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

const okMessage = `{"id":"m","type":"message","role":"assistant","model":"m","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}],` +
	`"usage":{"input_tokens":1,"output_tokens":1}}`

func setFederation(t *testing.T, env map[string]string) {
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "ANTHROPIC_") {
			t.Setenv(name, "")
		}
	}
	t.Setenv("ANTHROPIC_FEDERATION_RULE_ID", "fdrl_1")
	t.Setenv("ANTHROPIC_ORGANIZATION_ID", "org-1")
	for k, v := range env {
		t.Setenv(k, v)
	}
}

func federated(t *testing.T, base string, headers [][2]string) *LLM {
	o, err := OptionsFromConfig(&config.StaticConfig{LLMProvider: provider, LLMModel: "m", LLMBaseURL: &base})
	if err != nil {
		t.Fatal(err)
	}
	o.DefaultHeaders = headers
	return New(o)
}

func ask(ctx context.Context, l *LLM) error {
	_, err := l.Call(ctx, llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "hi"}}, MaxRetries: 2, Scope: "memory"})
	return err
}

// TestFederationAsTheSDK compares the requests and errors with those of the original's SDK
// (tools/goldens/anthropic_federation.py).
func TestFederationAsTheSDK(t *testing.T) {
	type answer struct {
		Status    int             `json:"status"`
		Body      json.RawMessage `json:"body"`
		Text      *string         `json:"text"`
		RequestID string          `json:"request_id"`
	}
	type request struct {
		Path    string            `json:"path"`
		Body    string            `json:"body"`
		Headers map[string]string `json:"headers"`
	}
	var cases map[string]struct {
		File     *string           `json:"file"`
		Env      map[string]string `json:"env"`
		Headers  map[string]string `json:"headers"`
		Answers  []answer          `json:"answers"`
		Calls    int               `json:"calls"`
		Requests []request         `json:"requests"`
		Errors   []*struct {
			Class, Text string
			Status      *int
		} `json:"errors"`
	}
	data, err := os.ReadFile("../../../testdata/llm/anthropic-federation/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			seen := []request{}
			answers := c.Answers
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				q := request{Path: r.URL.Path, Headers: map[string]string{}}
				names := []string{"authorization", "x-api-key", "anthropic-beta", "content-type"}
				a := answer{Status: 200, Body: json.RawMessage(okMessage)}
				if r.URL.Path == "/v1/oauth/token" {
					names = append(names, "user-agent", "accept")
					q.Body = string(body)
					a, answers = answers[0], answers[1:]
				}
				for _, n := range names {
					if v := r.Header.Get(n); v != "" {
						q.Headers[n] = v
					}
				}
				seen = append(seen, q)
				if a.RequestID != "" {
					w.Header().Set("Request-Id", a.RequestID)
				}
				w.WriteHeader(a.Status)
				if a.Text != nil {
					a.Body = json.RawMessage(*a.Text)
				}
				_, _ = w.Write(a.Body)
			}))
			defer srv.Close()
			setFederation(t, c.Env)
			file := filepath.Join(t.TempDir(), "token")
			if _, ok := c.Env["ANTHROPIC_IDENTITY_TOKEN"]; !ok || c.File != nil {
				t.Setenv("ANTHROPIC_IDENTITY_TOKEN_FILE", file)
			}
			if c.File != nil {
				if err := os.WriteFile(file, []byte(*c.File), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var headers [][2]string
			for k, v := range c.Headers {
				headers = append(headers, [2]string{k, v})
			}
			l := federated(t, srv.URL, headers)
			for i := range c.Calls {
				err, want := ask(context.Background(), l), c.Errors[i]
				if (err == nil) != (want == nil) {
					t.Fatalf("call %d: %v, want %v", i, err, want)
				}
				if err == nil {
					continue
				}
				if text := strings.NewReplacer(srv.URL, "BASE", file, "FILE").Replace(err.Error()); text != want.Text || llm.PyClassOf(err) != want.Class {
					t.Errorf("%s: %s\nwant %s: %s", llm.PyClassOf(err), text, want.Class, want.Text)
				}
				status, ok := llm.StatusCodeOf(err)
				if ok != (want.Status != nil) || ok && status != *want.Status {
					t.Errorf("status %d %v", status, ok)
				}
			}
			if !reflect.DeepEqual(seen, c.Requests) {
				t.Errorf("sent %+v\nwant %+v", seen, c.Requests)
			}
		})
	}
}

func TestFederationIsAskedOnce(t *testing.T) {
	var exchanges atomic.Int32
	hold := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/oauth/token" {
			exchanges.Add(1)
			<-hold
			_, _ = io.WriteString(w, `{"access_token":"t","expires_in":3600}`)
			return
		}
		_, _ = io.WriteString(w, okMessage)
	}))
	defer srv.Close()
	setFederation(t, map[string]string{"ANTHROPIC_IDENTITY_TOKEN": "jwt"})
	retain, reflect := federated(t, srv.URL, nil), federated(t, srv.URL, nil)

	ctx, cancel := context.WithCancel(context.Background())
	gone := make(chan error)
	go func() { gone <- ask(ctx, retain) }()
	for exchanges.Load() == 0 {
	}
	cancel()
	if err := <-gone; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			if err := ask(context.Background(), []*LLM{retain, reflect}[i%2]); err != nil {
				t.Error(err)
			}
		})
	}
	close(hold)
	wg.Wait()
	if n := exchanges.Load(); n != 1 {
		t.Errorf("%d exchanges", n)
	}
}

func TestFederationUnreachable(t *testing.T) {
	srv := httptest.NewServer(nil)
	srv.Close()
	setFederation(t, map[string]string{"ANTHROPIC_IDENTITY_TOKEN": "jwt"})
	err := ask(context.Background(), federated(t, srv.URL, nil))
	if err == nil || !strings.HasPrefix(err.Error(), "Failed to reach token endpoint "+srv.URL+"/v1/oauth/token: ") || !llm.IsTransientRemoteError(err) {
		t.Fatal(err)
	}
}

func TestFederationSettings(t *testing.T) {
	for name, c := range map[string]struct {
		base string
		env  map[string]string
		key  string
		err  string
	}{
		"no organization": {"", map[string]string{"ANTHROPIC_ORGANIZATION_ID": "", "ANTHROPIC_IDENTITY_TOKEN": "j"}, "", "ANTHROPIC_ORGANIZATION_ID is required"},
		"no token":        {"", nil, "", "ANTHROPIC_IDENTITY_TOKEN_FILE or ANTHROPIC_IDENTITY_TOKEN is required"},
		"profile":         {"", map[string]string{"ANTHROPIC_IDENTITY_TOKEN": "j", "ANTHROPIC_PROFILE": "p"}, "", "ANTHROPIC_PROFILE is not supported"},
		"plain http": {"http://gateway/x/", map[string]string{"ANTHROPIC_IDENTITY_TOKEN": "j"}, "",
			"base_url must use https (got 'http://gateway/x'); the token-exchange endpoint carries secret material and cannot be used over cleartext HTTP."},
		"API key wins":    {"", map[string]string{"ANTHROPIC_API_KEY": "k"}, "k", ""},
		"auth token wins": {"", map[string]string{"ANTHROPIC_AUTH_TOKEN": "a"}, "a", ""},
		"no rule":         {"", map[string]string{"ANTHROPIC_FEDERATION_RULE_ID": ""}, "", "HINDSIGHT_API_LLM_API_KEY environment variable is required"},
	} {
		t.Run(name, func(t *testing.T) {
			setFederation(t, c.env)
			o, err := OptionsFromConfig(&config.StaticConfig{LLMProvider: provider, LLMBaseURL: &c.base})
			if o.APIKey != c.key || (err == nil) != (c.err == "") || err != nil && !strings.HasPrefix(err.Error(), c.err) {
				t.Errorf("%q %v", o.APIKey, err)
			}
		})
	}
}
