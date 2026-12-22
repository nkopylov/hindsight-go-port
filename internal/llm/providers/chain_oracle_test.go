//go:build oracle

package providers

import (
	"context"
	crand "crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/llm/gemini"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
)

type chainMember struct {
	Provider          string          `json:"provider"`
	Model             string          `json:"model"`
	BaseURL           string          `json:"base_url"`
	APIKey            string          `json:"api_key"`
	ReasoningEffort   *string         `json:"reasoning_effort"`
	ExtraBody         json.RawMessage `json:"extra_body"`
	DefaultHeaders    json.RawMessage `json:"default_headers"`
	CacheAffinity     string          `json:"cache_affinity"`
	GroqServiceTier   *string         `json:"groq_service_tier"`
	OpenaiServiceTier *string         `json:"openai_service_tier"`
	GeminiServiceTier *string         `json:"gemini_service_tier"`
	BedrockTier       *string         `json:"bedrock_service_tier"`
	Vertexai          []string        `json:"vertexai"`
	OllamaNumCtx      *int            `json:"ollama_num_ctx"`
	Timeout           *float64        `json:"timeout"`
	MaxRetries        *int            `json:"max_retries"`
	InitialBackoff    *float64        `json:"initial_backoff"`
	MaxBackoff        *float64        `json:"max_backoff"`
}

type opChain struct {
	Strategy *config.LLMStrategy `json:"strategy"`
	Members  []chainMember       `json:"members"`
}

func (m chainMember) String() string {
	m.ExtraBody, m.DefaultHeaders = json.RawMessage(quoted(m.ExtraBody)), json.RawMessage(quoted(m.DefaultHeaders))
	m.CacheAffinity = affinity(&m.CacheAffinity)
	b, _ := json.Marshal(m)
	return string(b)
}

func quoted(raw []byte) string {
	b, _ := json.Marshal(extraText(raw))
	return string(b)
}

func goChain(t *testing.T, c *config.Config, op string) opChain {
	t.Helper()
	members, strategy, err := chain(c, op)
	if err != nil {
		t.Fatal(err)
	}
	out := opChain{Strategy: strategy}
	for _, m := range members {
		s := &m.cfg.Static
		cm := chainMember{Provider: s.LLMProvider, Model: s.LLMModel, BaseURL: deref(s.LLMBaseURL), APIKey: deref(s.LLMAPIKey),
			ReasoningEffort: s.LLMReasoningEffort, ExtraBody: s.LLMExtraBody, DefaultHeaders: s.LLMDefaultHeaders,
			CacheAffinity: deref(s.LLMCacheAffinity), OpenaiServiceTier: s.LLMOpenaiServiceTier, GeminiServiceTier: s.LLMGeminiServiceTier,
			BedrockTier:  s.LLMBedrockServiceTier,
			OllamaNumCtx: s.LLMOllamaNumCtx, Timeout: m.defaults.Timeout, MaxRetries: m.defaults.MaxRetries,
			InitialBackoff: m.defaults.InitialBackoff, MaxBackoff: m.defaults.MaxBackoff}
		if s.LLMGroqServiceTier != "" {
			cm.GroqServiceTier = &s.LLMGroqServiceTier
		}
		if s.LLMProvider == gemini.VertexProvider {
			o, err := gemini.OptionsFromConfig(m.cfg)
			if err != nil {
				t.Fatal(err)
			}
			l, err := gemini.New(o)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(o.Vertex.KeyFile)
			if err != nil {
				t.Fatal(err)
			}
			var key struct {
				Email string `json:"client_email"`
			}
			if err := json.Unmarshal(raw, &key); err != nil {
				t.Fatal(err)
			}
			cm.Model, cm.Vertexai, cm.GeminiServiceTier = l.Model(), []string{o.Vertex.Project, o.Vertex.Region, key.Email}, nil
		}
		if slices.Contains(openaicompat.Providers, s.LLMProvider) {
			o, err := openaicompat.OptionsFromConfig(s)
			if err != nil {
				t.Fatal(err)
			}
			l, err := openaicompat.New(o)
			if err != nil {
				t.Fatal(err)
			}
			cm.BaseURL = l.BaseURL()
		}
		out.Members = append(out.Members, cm)
	}
	return out
}

// accountKey is the file of a new service account key.
func accountKey(t *testing.T, email string) string {
	t.Helper()
	k, err := rsa.GenerateKey(crand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]string{"type": "service_account", "client_email": email, "token_uri": "http://127.0.0.1:1/token",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))})
	path := filepath.Join(t.TempDir(), "key.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestOracleChains: the models of every operation and their settings equal those MemoryEngine builds,
// and what one side refuses the other refuses with the same text.
func TestOracleChains(t *testing.T) {
	o, err := oracle.Start(oracle.Options{Procs: 4, Timeout: 3 * time.Minute})
	if err != nil {
		t.Fatalf("start oracle: %v", err)
	}
	t.Cleanup(o.Close)
	r := rand.New(rand.NewPCG(20261222, 5))
	pick := func(l ...string) string { return l[r.IntN(len(l))] }
	key1, key2 := accountKey(t, "one@example.com"), accountKey(t, "two@example.com")
	primaryKeys := map[string][]string{
		"PROVIDER": {"openai", "groq", "ollama", "anthropic", ""}, "MODEL": {"m1", ""}, "BASE_URL": {"http://h1/v1", ""},
		"REASONING_EFFORT": {"low", ""}, "EXTRA_BODY": {`{"x": 1}`, `{}`}, "TIMEOUT": {"7", "30"}, "MAX_RETRIES": {"0", "4"},
		"INITIAL_BACKOFF": {"2"}, "MAX_BACKOFF": {"9"}, "CACHE_AFFINITY": {"openai_prompt_cache_key"},
	}
	memberKeys := map[string][]string{
		"MODEL": {"mm1", "mm2", ""}, "BASE_URL": {"http://m1/v1", ""}, "REASONING_EFFORT": {"high", ""}, "EXTRA_BODY": {`{"top_p": 0.5}`, `{}`, "null"},
		"DEFAULT_HEADERS": {`{"X-M": "1"}`, `{}`}, "CACHE_AFFINITY": {"none", "openai_prompt_cache_key", ""}, "GEMINI_SERVICE_TIER": {"flex", ""},
		"TIMEOUT": {"3", "2.5", " "}, "MAX_RETRIES": {"0", "2", ""}, "BEDROCK_SERVICE_TIER": {"flex", "Standard", ""},
		"VERTEXAI_PROJECT_ID": {"member-project", ""}, "VERTEXAI_REGION": {"europe-west4", ""}, "VERTEXAI_SERVICE_ACCOUNT_KEY": {key2, ""},
	}
	var envs [][]string
	var built, refused, chains atomic.Int64
	for range 200 {
		env := append([]string{"HINDSIGHT_API_LLM_VERTEXAI_PROJECT_ID=project", "HINDSIGHT_API_LLM_VERTEXAI_SERVICE_ACCOUNT_KEY=" + key1}, opBase...)
		for k, v := range map[string]string{"LLM_OPENAI_SERVICE_TIER": "priority", "LLM_DEFAULT_HEADERS": `{"X-G": "1"}`, "LLM_REASONING_EFFORT": "medium",
			"LLM_OLLAMA_NUM_CTX": "8192", "LLM_EXTRA_BODY": `{"g": 1}`, "LLM_BASE_URL": "http://global/v1", "LLM_CACHE_AFFINITY": "openai_prompt_cache_key",
			"LLM_BEDROCK_SERVICE_TIER": "priority", "LLM_VERTEXAI_REGION": "global", "LLM_TIMEOUT": "50", "LLM_MAX_RETRIES": "3"} {
			if r.IntN(3) == 0 {
				env = append(env, "HINDSIGHT_API_"+k+"="+v)
			}
		}
		for _, prefix := range []string{"", "RETAIN_", "REFLECT_", "CONSOLIDATION_", "MENTAL_MODEL_REFRESH_"} {
			if prefix != "" {
				for k, vs := range primaryKeys {
					if r.IntN(12) == 0 {
						env = append(env, "HINDSIGHT_API_"+prefix+"LLM_"+k+"="+pick(vs...))
					}
				}
			}
			if r.IntN(2) == 0 {
				for n := range r.IntN(3) + 1 {
					base := fmt.Sprintf("HINDSIGHT_API_%sLLM_%d_", prefix, n+1)
					env = append(env, base+"PROVIDER="+pick("openai", "groq", "ollama", "gemini", "anthropic", "mock",
						"openai-responses", "fireworks", "vertexai", "bedrock"), base+"API_KEY=k"+fmt.Sprint(n))
					for k, vs := range memberKeys {
						if r.IntN(4) == 0 {
							env = append(env, base+k+"="+pick(vs...))
						}
					}
				}
			}
			if r.IntN(2) == 0 {
				modes := []string{`{"mode":"failover"}`, `{"mode":"round-robin"}`, `{"mode":"round-robin","weights":[2,1]}`, `{"mode":"failover","cooldown_seconds":5}`}
				if prefix == "" || prefix == "RETAIN_" || r.IntN(6) == 0 {
					modes = append(modes, `{"mode":"metadata","routes":[{"key":"k","value":"it's","member":1}]}`)
				}
				env = append(env, "HINDSIGHT_API_"+prefix+"LLM_STRATEGY="+pick(modes...))
			}
		}
		envs = append(envs, env)
	}
	t.Run("case", func(t *testing.T) {
		for i, env := range envs {
			t.Run(fmt.Sprint(i), func(t *testing.T) {
				t.Parallel()
				m := map[string]string{}
				for _, kv := range env {
					k, v, _ := strings.Cut(kv, "=")
					m[k] = v
				}
				var py struct {
					Ops        map[string]opChain `json:"ops"`
					OwnRefresh bool               `json:"own_refresh"`
				}
				perr := o.CallInto(context.Background(), "config.operation_chains", map[string]any{"env": m}, &py)
				c, err := config.Load(env)
				if err != nil {
					t.Fatalf("%q: Go refuses: %v", env, err)
				}
				var gerr error
				for _, op := range []string{Default, Retain, Reflect, MentalModelRefresh, Consolidation} {
					if op == MentalModelRefresh && !OwnRefreshLLM(&c.Static) {
						continue
					}
					if _, gerr = LLM(c, op, clock.Real{}, nil); gerr != nil {
						break
					}
				}
				var oe *oracle.Error
				if perr != nil && !errors.As(perr, &oe) {
					t.Fatal(perr)
				}
				if perr != nil || gerr != nil {
					if perr == nil || gerr == nil || oe.Msg != gerr.Error() {
						t.Errorf("%q:\n go     %v\n python %v", env, gerr, perr)
					}
					refused.Add(1)
					return
				}
				built.Add(1)
				if OwnRefreshLLM(&c.Static) != py.OwnRefresh {
					t.Errorf("%q: own refresh LLM: go %v, python %v", env, !py.OwnRefresh, py.OwnRefresh)
				}
				for op, want := range py.Ops {
					if op == MentalModelRefresh && !py.OwnRefresh {
						continue
					}
					got := goChain(t, c, op)
					if want.Strategy != nil {
						chains.Add(1)
					}
					if !reflect.DeepEqual(got.Strategy, want.Strategy) || fmt.Sprint(got.Members) != fmt.Sprint(want.Members) {
						t.Errorf("%q: %s\n go     %+v %v\n python %+v %v", env, op, got.Strategy, got.Members, want.Strategy, want.Members)
					}
				}
			})
		}
	})
	t.Logf("%d environments built the same models (%d chains), %d refused with the same text", built.Load(), chains.Load(), refused.Load())
}
