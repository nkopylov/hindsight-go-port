package llmhealth

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
)

func three(l LLM) []Operation {
	return []Operation{{"retain", l}, {"consolidation", l}, {"reflect", l}}
}

func allStatus(t *testing.T, rs []Result, status string, ok bool) {
	t.Helper()
	if len(rs) != 3 {
		t.Fatalf("%d results", len(rs))
	}
	for i, op := range []string{"retain", "consolidation", "reflect"} {
		if rs[i].Operation != op || rs[i].Status != status || rs[i].OK != ok {
			t.Fatalf("result %d: %+v, want %s %s ok=%v", i, rs[i], op, status, ok)
		}
	}
}

func TestConnectedSharedConfigProbedOnce(t *testing.T) {
	calls := 0
	l := LLM{Provider: "mock", Model: "m", Verify: func(context.Context) error { calls++; return nil }}
	rs := Check(context.Background(), three(l))
	allStatus(t, rs, Connected, true)
	if calls != 1 {
		t.Fatalf("probed %d times, want 1", calls)
	}
	for _, r := range rs {
		if r.LatencyMs == nil || r.LatencyMs != rs[0].LatencyMs {
			t.Fatalf("latency not fanned out: %+v", rs)
		}
	}
}

func TestDifferentKeysProbedSeparately(t *testing.T) {
	calls := 0
	verify := func(context.Context) error { calls++; return nil }
	a := LLM{Provider: "openai", Model: "m", APIKey: "k1", Verify: verify}
	b := a
	b.APIKey = "k2"
	Check(context.Background(), []Operation{{"retain", a}, {"consolidation", b}, {"reflect", a}})
	if calls != 2 {
		t.Fatalf("probed %d times, want 2", calls)
	}
}

func TestNotConfigured(t *testing.T) {
	l := LLM{Provider: "none", Verify: func(context.Context) error { t.Fatal("probed provider none"); return nil }}
	rs := Check(context.Background(), three(l))
	allStatus(t, rs, NotConfigured, false)
	for _, r := range rs {
		if r.LatencyMs != nil {
			t.Fatalf("latency %v for not_configured", *r.LatencyMs)
		}
	}
}

func TestUnreachable(t *testing.T) {
	l := LLM{Provider: "openai", Verify: func(context.Context) error {
		return errors.New("Connection refused to model gpt-4 at https://secret.internal/v1")
	}}
	rs := Check(context.Background(), three(l))
	allStatus(t, rs, Unreachable, false)
	if rs[0].LatencyMs == nil {
		t.Fatal("no latency for unreachable")
	}
}

func TestAuthFailed(t *testing.T) {
	l := LLM{Provider: "openai", Verify: func(context.Context) error {
		return errors.New("Error code: 401 - {'error': {'message': 'Incorrect API key provided: sk-secret'}}")
	}}
	allStatus(t, Check(context.Background(), three(l)), AuthFailed, false)
}

type statusErr struct{ code int }

func (e statusErr) Error() string   { return "nope" }
func (e statusErr) StatusCode() int { return e.code }

func TestIsAuthError(t *testing.T) {
	for msg, want := range map[string]bool{
		"Error code: 401 Unauthorized": true,
		"Incorrect API key provided":   true,
		"permission denied":            true,
		"Connection refused":           false,
		"slow":                         false,
	} {
		if got := IsAuthError(errors.New(msg)); got != want {
			t.Errorf("%q: %v, want %v", msg, got, want)
		}
	}
	if !IsAuthError(statusErr{401}) || !IsAuthError(fmt.Errorf("wrapped: %w", statusErr{403})) {
		t.Error("status 401/403 in the chain is not auth")
	}
	if IsAuthError(statusErr{500}) {
		t.Error("status 500 is auth")
	}
}

func TestTimeout(t *testing.T) {
	old := ProbeTimeout
	ProbeTimeout = 50 * time.Millisecond
	t.Cleanup(func() { ProbeTimeout = old })
	l := LLM{Provider: "openai", Verify: func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return fmt.Errorf("request: %w", ctx.Err())
		case <-time.After(500 * time.Millisecond):
			return nil
		}
	}}
	allStatus(t, Check(context.Background(), three(l)), Timeout, false)
}

func load(t *testing.T, env ...string) *config.Config {
	t.Helper()
	c, err := config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestOperationsResolvePerOperationLLM(t *testing.T) {
	c := load(t, "HINDSIGHT_API_LLM_PROVIDER=openai", "HINDSIGHT_API_LLM_API_KEY=k", "HINDSIGHT_API_LLM_MODEL=m",
		"HINDSIGHT_API_CONSOLIDATION_LLM_API_KEY=other", "HINDSIGHT_API_RETAIN_LLM_MODEL=")
	var got []string
	ops := Operations(c, func(op string) (*llm.Provider, error) {
		got = append(got, op)
		return nil, errors.New("stop")
	})
	if len(ops) != 3 || ops[0].Name != "retain" || ops[1].Name != "consolidation" || ops[2].Name != "reflect" {
		t.Fatalf("operations %+v", ops)
	}
	if ops[0].LLM.key() != ops[2].LLM.key() || ops[0].LLM.key() == ops[1].LLM.key() {
		t.Fatalf("keys %v %v %v", ops[0].LLM.key(), ops[1].LLM.key(), ops[2].LLM.key())
	}
	for _, op := range ops {
		_ = op.LLM.Verify(context.Background())
	}
	if want := []string{"retain", "consolidation", "reflect"}; !slices.Equal(got, want) {
		t.Fatalf("built %v, want %v", got, want)
	}
	if *c.Static.LLMAPIKey != "k" {
		t.Fatal("the process config was modified")
	}
}

func TestOperationsProviderNone(t *testing.T) {
	c := load(t, "HINDSIGHT_API_LLM_PROVIDER=none", "HINDSIGHT_API_REFLECT_LLM_PROVIDER=mock")
	ops := Operations(c, func(string) (*llm.Provider, error) { return nil, errors.New("unused") })
	if ops[0].LLM.Provider != "none" || ops[1].LLM.Provider != "none" || ops[2].LLM.Provider != "mock" {
		t.Fatalf("providers %s %s %s", ops[0].LLM.Provider, ops[1].LLM.Provider, ops[2].LLM.Provider)
	}
}

func TestProvidersAgainstFakeUpstream(t *testing.T) {
	cases := []struct {
		provider, fault, want string
	}{
		{"openai", "", Connected},
		{"openai", "http401:always", AuthFailed},
		{"openai", "http400:always", Unreachable},
		{"anthropic", "", Connected},
		{"anthropic", "http401:always", AuthFailed},
		{"anthropic", "http400:always", Unreachable},
		{"gemini", "", Connected},
		{"gemini", "http403:always", AuthFailed},
		{"gemini", "http400:always", Unreachable},
	}
	for _, tc := range cases {
		t.Run(tc.provider+"/"+tc.fault, func(t *testing.T) {
			fake, err := fakellm.New(fakellm.Options{Fault: tc.fault})
			if err != nil {
				t.Fatal(err)
			}
			up := httptest.NewServer(fake.Handler())
			defer up.Close()
			base := up.URL + "/v1"
			if tc.provider == "anthropic" {
				base = up.URL
			}
			t.Setenv("GOOGLE_GEMINI_BASE_URL", up.URL)
			c := load(t, "HINDSIGHT_API_LLM_PROVIDER="+tc.provider, "HINDSIGHT_API_LLM_MODEL=fake-model",
				"HINDSIGHT_API_LLM_API_KEY=dummy", "HINDSIGHT_API_LLM_BASE_URL="+base)
			ops := Operations(c, func(op string) (*llm.Provider, error) {
				return providers.LLM(c, op, clock.Real{}, nil)
			})
			rs := Check(context.Background(), ops)
			allStatus(t, rs, tc.want, tc.want == Connected)
			if strings.Contains(fmt.Sprint(rs), "fake-model") {
				t.Fatal("result leaks the model")
			}
		})
	}
}
