//go:build oracle

package providers

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/anthropic"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
)

// With the variables the Python SDKs read themselves, both servers send a local stub the same request. The port
// sends no X-Stainless-* headers, and connection headers are the HTTP client's.
func TestOracleSDKVariables(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s := r.Method + " " + r.RequestURI + "\n"
		for _, k := range slices.Sorted(maps.Keys(r.Header)) {
			if !strings.HasPrefix(k, "X-Stainless-") && !slices.Contains([]string{"Accept-Encoding", "Connection", "Content-Length"}, k) {
				s += fmt.Sprintf("%s: %q\n", k, r.Header[k])
			}
		}
		canonical, err := jcs.Canonicalize(body)
		if err != nil {
			t.Error(err)
		}
		seen = append(seen, s+string(canonical))
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/messages") {
			_, _ = io.WriteString(w, `{"id": "m", "type": "message", "role": "assistant", "model": "m", "stop_reason": "end_turn",
				"content": [{"type": "text", "text": "ok"}], "usage": {"input_tokens": 1, "output_tokens": 1}}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices": [{"index": 0, "message": {"role": "assistant", "content": "ok"}, "finish_reason": "stop"}]}`)
	}))
	defer srv.Close()
	p, err := oracle.Start(oracle.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	const headers = "X-Env: 1\nx-both:  env \nnot a header\nAuthorization: Bearer env\nUser-Agent: env/1\nX-Colon: a:b"
	for name, c := range map[string]struct {
		provider, base string
		env            map[string]string
		headers        [][2]string
	}{
		"openai base from env":           {"openai", "", map[string]string{"OPENAI_BASE_URL": srv.URL + "/env"}, nil},
		"openai configured base wins":    {"openai", srv.URL + "/v1", map[string]string{"OPENAI_BASE_URL": srv.URL + "/env"}, nil},
		"openai trailing slash":          {"openai", "", map[string]string{"OPENAI_BASE_URL": srv.URL + "/env/v1/"}, nil},
		"openai org and project":         {"openai", srv.URL, map[string]string{"OPENAI_ORG_ID": "org", "OPENAI_PROJECT_ID": "proj"}, nil},
		"openai empty org":               {"openai", srv.URL, map[string]string{"OPENAI_ORG_ID": ""}, nil},
		"openrouter org":                 {"openrouter", srv.URL, map[string]string{"OPENAI_ORG_ID": "org", "OPENAI_BASE_URL": srv.URL + "/env"}, nil},
		"ollama org":                     {"ollama", srv.URL, map[string]string{"OPENAI_ORG_ID": "org"}, nil},
		"openai configured org, lower":   {"openai", srv.URL, map[string]string{"OPENAI_ORG_ID": "env"}, [][2]string{{"openai-organization", "configured"}}},
		"openai configured org, exact":   {"openai", srv.URL, map[string]string{"OPENAI_ORG_ID": "env"}, [][2]string{{"OpenAI-Organization", "configured"}}},
		"openai custom headers":          {"openai", srv.URL, map[string]string{"OPENAI_CUSTOM_HEADERS": headers, "OPENAI_ORG_ID": "org"}, [][2]string{{"X-Both", "configured"}}},
		"openai org in custom headers":   {"openai", srv.URL, map[string]string{"OPENAI_CUSTOM_HEADERS": "openai-organization: custom", "OPENAI_ORG_ID": "org"}, nil},
		"openai configured auth wins":    {"openai", srv.URL, map[string]string{"OPENAI_CUSTOM_HEADERS": headers}, [][2]string{{"authorization", "Bearer configured"}}},
		"openai unused variables":        {"openai", srv.URL, map[string]string{"OPENAI_API_KEY": "x", "OPENAI_ADMIN_KEY": "y", "ANTHROPIC_CUSTOM_HEADERS": headers}, nil},
		"anthropic base from env":        {"anthropic", "", map[string]string{"ANTHROPIC_BASE_URL": srv.URL + "/env"}, nil},
		"anthropic configured base wins": {"anthropic", srv.URL + "/gw/", map[string]string{"ANTHROPIC_BASE_URL": srv.URL + "/env"}, nil},
		"anthropic custom headers":       {"anthropic", srv.URL, map[string]string{"ANTHROPIC_CUSTOM_HEADERS": headers}, [][2]string{{"X-Both", "configured"}}},
		"anthropic version header":       {"anthropic", srv.URL, map[string]string{"ANTHROPIC_CUSTOM_HEADERS": "Anthropic-Version: 2099-01-01"}, nil},
		"anthropic unused variables":     {"anthropic", srv.URL, map[string]string{"ANTHROPIC_API_KEY": "x", "ANTHROPIC_AUTH_TOKEN": "y", "OPENAI_ORG_ID": "org"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			seen = nil
			hs := map[string]string{}
			for _, h := range c.headers {
				hs[h[0]] = h[1]
			}
			var failure *string
			if err := p.CallInto(context.Background(), "openaicompat.sdk_env",
				map[string]any{"provider": c.provider, "base_url": c.base, "env": c.env, "default_headers": hs}, &failure); err != nil {
				t.Fatal(err)
			}
			if failure != nil {
				t.Fatalf("Python: %s", *failure)
			}
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			var l llm.Interface
			if c.provider == "anthropic" {
				l = anthropic.New(anthropic.Options{APIKey: "k", BaseURL: c.base, Model: "m", Timeout: 20, DefaultHeaders: c.headers})
			} else if l, err = openaicompat.New(openaicompat.Options{Provider: c.provider, APIKey: "k", BaseURL: c.base, Model: "m", Timeout: 20, DefaultHeaders: c.headers}); err != nil {
				t.Fatal(err)
			}
			if _, err := l.Call(context.Background(), llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "hi"}}, Scope: "memory"}); err != nil {
				t.Fatal(err)
			}
			if len(seen) != 2 || seen[0] != seen[1] {
				t.Errorf("Python and Go sent\n%s", strings.Join(seen, "\n\n"))
			}
		})
	}
}
