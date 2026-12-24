package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// gateway answers chat and Claude calls and keeps "model key team" of each.
type gateway struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string
	fail string // the model whose calls fail
}

func newGateway(t *testing.T) *gateway {
	g := &gateway{}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct{ Model string }
		_ = json.Unmarshal(body, &req)
		g.mu.Lock()
		g.seen = append(g.seen, strings.TrimSpace(req.Model+" "+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")+" "+r.Header.Get("X-Team")))
		g.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if req.Model == g.fail {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/messages") {
			_, _ = io.WriteString(w, `{"id":"m","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","created":0,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	t.Cleanup(g.Close)
	return g
}

func (g *gateway) calls() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := strings.Join(g.seen, ", ")
	g.seen = nil
	return out
}

func routedConfig(t *testing.T, routes string, env ...string) *config.Config {
	t.Helper()
	c, err := config.Load(append([]string{
		"HINDSIGHT_API_LLM_REQUEST_EXTENSION=hindsight_ext_bank_llm_routing:BankLLMRoutingExtension",
		"HINDSIGHT_API_LLM_REQUEST_ROUTES=" + routes, "HINDSIGHT_API_LLM_API_KEY=sk-server", "HINDSIGHT_API_LLM_MAX_RETRIES=0",
	}, env...))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func callFor(t *testing.T, c *config.Config, op, bank string) error {
	t.Helper()
	p, err := LLM(c, op, clock.Real{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := llm.OperationRun(context.Background(), &bank, op)
	_, err = p.Call(ctx, llm.Request{Messages: []llm.Message{{Role: "user", Content: "hi"}}})
	return err
}

func TestRoutedCalls(t *testing.T) {
	g := newGateway(t)
	openai := []string{"HINDSIGHT_API_LLM_PROVIDER=openai", "HINDSIGHT_API_LLM_MODEL=server", "HINDSIGHT_API_LLM_BASE_URL=" + g.URL + "/v1"}
	claude := []string{"HINDSIGHT_API_LLM_PROVIDER=anthropic", "HINDSIGHT_API_LLM_MODEL=claude", "HINDSIGHT_API_LLM_BASE_URL=" + g.URL}
	chain := append([]string{"HINDSIGHT_API_LLM_1_PROVIDER=openai", "HINDSIGHT_API_LLM_1_MODEL=second", "HINDSIGHT_API_LLM_1_API_KEY=sk-second",
		"HINDSIGHT_API_LLM_1_BASE_URL=" + g.URL + "/v1", `HINDSIGHT_API_LLM_STRATEGY={"mode":"failover"}`}, openai...)
	own := func(rest string) string {
		return fmt.Sprintf(`[{"bank":"acme-*","llm":{"provider":"openai","model":"own","base_url":"%s/v1"%s]`, g.URL, rest)
	}
	for _, tc := range []struct {
		name, routes, bank string
		env                []string
		fail               string
		want, wantErr      string
	}{
		{"a key and a header", `[{"bank":"acme-*","api_key":"sk-acme","headers":{"X-Team":"acme"}}]`, "acme-1", openai, "", "server sk-acme acme", ""},
		{"Claude takes them too", `[{"bank":"acme-*","api_key":"sk-acme","headers":{"X-Team":"acme"}}]`, "acme-1", claude, "", "claude sk-acme acme", ""},
		{"headers alone keep the key", `[{"bank":"acme-*","headers":{"X-Team":"acme"}}]`, "acme-1", openai, "", "server sk-server acme", ""},
		{"no route is refused", `[{"bank":"acme-*","api_key":"sk-acme"}]`, "other", openai, "", "", "No LLM route matches bank 'other' (schema 'public', operation 'retain')"},
		{"no route on the server's key", `[{"bank":"acme-*","api_key":"sk-acme"}]`, "other", append([]string{"HINDSIGHT_API_LLM_REQUEST_UNMATCHED=server"}, openai...), "", "server sk-server", ""},
		{"an LLM with its own key", own(`,"api_key":"sk-own"}}`), "acme-1", openai, "", "own sk-own", ""},
		{"the route's key fills the LLM", own(`},"api_key":"sk-acme"}`), "acme-1", openai, "", "own sk-acme", ""},
		{"the route's key wins", own(`,"api_key":"sk-own"},"api_key":"sk-acme"}`), "acme-1", openai, "", "own sk-acme", ""},
		{"the LLM gets none of the server's headers", own(`,"api_key":"sk-own"}}`), "acme-1", append([]string{`HINDSIGHT_API_LLM_DEFAULT_HEADERS={"X-Team":"server"}`}, openai...), "", "own sk-own", ""},
		{"a header with the server's key is refused", `[{"bank":"acme-*","api_key":"sk-acme"}]`, "acme-1", append([]string{`HINDSIGHT_API_LLM_DEFAULT_HEADERS={"X-Api-Key":"sk-gateway"}`}, openai...), "", "", "headers ['X-Api-Key'] carry a credential"},
		{"or replaced by the route", `[{"bank":"acme-*","api_key":"sk-acme","headers":{"x-api-key":"sk-b"}}]`, "acme-1", append([]string{`HINDSIGHT_API_LLM_DEFAULT_HEADERS={"X-Api-Key":"sk-gateway"}`}, openai...), "", "server sk-acme", ""},
		{"a provider without keys per call is refused", `[{"bank":"acme-*","api_key":"sk-acme"}]`, "acme-1", []string{"HINDSIGHT_API_LLM_PROVIDER=ollama", "HINDSIGHT_API_LLM_MODEL=m", "HINDSIGHT_API_LLM_BASE_URL=" + g.URL + "/v1"}, "", "", "provider 'ollama' cannot send a call with per-request credentials"},
		{"each member of a chain is asked", `[{"bank":"acme-*","model":"server","api_key":"sk-acme"},{"bank":"acme-*","api_key":"sk-acme-2"}]`, "acme-1", chain, "server", "server sk-acme, second sk-acme-2", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g.fail = tc.fail
			err := callFor(t, routedConfig(t, tc.routes, tc.env...), Retain, tc.bank)
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("error %v, want %q", err, tc.wantErr)
			}
			if tc.wantErr != "" && llm.PyClassOf(err) != "LLMRequestRefused" {
				t.Errorf("class %s", llm.PyClassOf(err))
			}
			if got := g.calls(); got != tc.want {
				t.Errorf("sent %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRouteOfACallWithoutARun(t *testing.T) {
	g := newGateway(t)
	c := routedConfig(t, `[{"bank":"acme-*","api_key":"sk-acme"}]`, "HINDSIGHT_API_LLM_MODEL=server", "HINDSIGHT_API_LLM_BASE_URL="+g.URL+"/v1")
	p, err := LLM(c, Retain, clock.Real{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	bank := "acme-1"
	r := llm.Request{Messages: []llm.Message{{Role: "user", Content: "hi"}}}
	if _, err := p.Call(llm.WithBankID(context.Background(), &bank), r); err != nil || g.calls() != "server sk-acme" {
		t.Errorf("bound bank: %v", err)
	}
	other := fq.WithSchema(llm.WithBankID(context.Background(), &bank), "tenant_a")
	c.Routes.Routes[0].Schema = new(string)
	*c.Routes.Routes[0].Schema = "tenant_a"
	if _, err := p.Call(other, r); err != nil || g.calls() != "server sk-acme" {
		t.Errorf("the request's schema: %v", err)
	}
	if _, err := p.Call(llm.WithBankID(context.Background(), &bank), r); err == nil {
		t.Error("the route of another schema matched")
	}
	if _, err := p.Call(context.Background(), r); err == nil || !strings.Contains(err.Error(), "matches bank None") {
		t.Errorf("no bank: %v", err)
	}
}

func TestCheckRoutes(t *testing.T) {
	for routes, want := range map[string]string{
		`[{"bank":"*","llm":{"provider":"openai","model":"m","api_key":"k"}}]`:  "",
		`[{"bank":"*","llm":{"provider":"litellm","model":"m","api_key":"k"}}]`: "'litellm' is not available in this port",
		`[{"bank":"*","llm":{"provider":"openai","model":"m"}}]`:                "HINDSIGHT_API_LLM_REQUEST_ROUTES",
	} {
		err := CheckRoutes(routedConfig(t, routes))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", routes, err, want)
		}
	}
}
