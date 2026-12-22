//go:build oracle

package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
)

type pyOpLLM struct {
	Provider        string          `json:"provider"`
	Model           string          `json:"model"`
	BaseURL         *string         `json:"base_url"`
	APIKey          *string         `json:"api_key"`
	ReasoningEffort *string         `json:"reasoning_effort"`
	ExtraBody       json.RawMessage `json:"extra_body"`
	CacheAffinity   *string         `json:"cache_affinity"`
	Timeout         *float64        `json:"timeout"`
	MaxRetries      *int            `json:"max_retries"`
	InitialBackoff  *float64        `json:"initial_backoff"`
	MaxBackoff      *float64        `json:"max_backoff"`
	SupportsVision  *bool           `json:"supports_vision"`
}

var opBase = []string{
	"HINDSIGHT_API_LLM_PROVIDER=openai", "HINDSIGHT_API_LLM_API_KEY=global-key",
	"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=k",
	"HINDSIGHT_API_RERANKER_PROVIDER=rrf", "HINDSIGHT_API_DATABASE_URL=postgresql://x@127.0.0.1:1/x",
}

var opPrefixes = map[string]string{Retain: "RETAIN_", Reflect: "REFLECT_", Consolidation: "CONSOLIDATION_",
	MentalModelRefresh: "MENTAL_MODEL_REFRESH_", "vision": ""}

func memberFor(c *config.Config, op string) member {
	switch {
	case op != "vision":
		return primary(c, op)
	case ownVision(&c.Static):
		return vision(c)
	}
	return primary(c, Retain)
}

func show[T any](p *T) string {
	if p == nil {
		return "null"
	}
	return fmt.Sprint(*p)
}

func strOr(p *string, def string) string {
	if p == nil {
		return def
	}
	return *p
}

// affinity is the mode a cache_affinity value selects: unset and empty select none on both sides.
func affinity(p *string) string {
	if v := strings.ToLower(strings.TrimSpace(strOr(p, ""))); v != "" {
		return v
	}
	return "none"
}

func extraText(raw []byte) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func compareOps(t *testing.T, o *oracle.Pool, env []string) {
	t.Helper()
	m := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	var py map[string]pyOpLLM
	if err := o.CallInto(context.Background(), "config.operation_llms", map[string]any{"env": m}, &py); err != nil {
		t.Fatalf("%v: oracle: %v", env, err)
	}
	c, err := config.Load(env)
	if err != nil {
		t.Fatalf("%v: Go refuses: %v", env, err)
	}
	for op := range opPrefixes {
		m := memberFor(c, op)
		s := &m.cfg.Static
		p, err := m.provider(nil, clock.Real{}, nil)
		if err != nil {
			t.Fatalf("%v: %s: %v", env, op, err)
		}
		want := py[op]
		baseURL := s.LLMBaseURL
		if s.LLMProvider != "anthropic" {
			o, err := openaicompat.OptionsFromConfig(s)
			if err != nil {
				t.Fatalf("%v: %s options: %v", env, op, err)
			}
			l, err := openaicompat.New(o)
			if err != nil {
				t.Fatalf("%v: %s: %v", env, op, err)
			}
			u := l.BaseURL()
			baseURL = &u
		}
		got := pyOpLLM{Provider: s.LLMProvider, Model: s.LLMModel, BaseURL: baseURL, APIKey: s.LLMAPIKey,
			ReasoningEffort: s.LLMReasoningEffort, ExtraBody: json.RawMessage(s.LLMExtraBody), CacheAffinity: s.LLMCacheAffinity}
		for _, d := range []struct{ field, g, w string }{
			{"provider", got.Provider, want.Provider},
			{"model", got.Model, want.Model},
			{"base_url", strOr(got.BaseURL, ""), strOr(want.BaseURL, "")},
			{"api_key", strOr(got.APIKey, ""), strOr(want.APIKey, "")},
			{"reasoning_effort", strOr(got.ReasoningEffort, ""), strOr(want.ReasoningEffort, "")},
			{"extra_body", extraText(got.ExtraBody), extraText(want.ExtraBody)},
			{"timeout", show(m.defaults.Timeout), show(want.Timeout)},
			{"max_retries", show(m.defaults.MaxRetries), show(want.MaxRetries)},
			{"initial_backoff", show(m.defaults.InitialBackoff), show(want.InitialBackoff)},
			{"max_backoff", show(m.defaults.MaxBackoff), show(want.MaxBackoff)},
			{"supports_vision", show(p.SupportsVision()), show(want.SupportsVision)},
			{"cache_affinity", affinity(got.CacheAffinity), affinity(want.CacheAffinity)},
		} {
			if d.g != d.w {
				t.Errorf("%v: %s %s: go %q, python %q", env, op, d.field, d.g, d.w)
			}
		}
	}
}

// TestOracleOperationLLMs: the provider settings each operation's LLM gets equal those MemoryEngine builds
// (D-5), for fixed cases and random combinations of the per-operation variables.
func TestOracleOperationLLMs(t *testing.T) {
	o, err := oracle.Start(oracle.Options{Procs: 2, Timeout: 3 * time.Minute})
	if err != nil {
		t.Fatalf("start oracle: %v", err)
	}
	t.Cleanup(o.Close)
	fixed := [][]string{
		nil,
		{"HINDSIGHT_API_RETAIN_LLM_MODEL=cheap", "HINDSIGHT_API_REFLECT_LLM_MODEL=strong"},
		{"HINDSIGHT_API_LLM_BASE_URL=http://global/v1", "HINDSIGHT_API_CONSOLIDATION_LLM_PROVIDER=groq"},
		{"HINDSIGHT_API_REFLECT_LLM_PROVIDER=groq", "HINDSIGHT_API_REFLECT_LLM_BASE_URL=http://reflect/v1",
			"HINDSIGHT_API_MENTAL_MODEL_REFRESH_LLM_MODEL=mm"},
		{"HINDSIGHT_API_REFLECT_LLM_BASE_URL=http://reflect/v1", "HINDSIGHT_API_MENTAL_MODEL_REFRESH_LLM_PROVIDER=openrouter"},
		{"HINDSIGHT_API_LLM_EXTRA_BODY={\"a\": 1}", "HINDSIGHT_API_RETAIN_LLM_EXTRA_BODY={}",
			"HINDSIGHT_API_REFLECT_LLM_EXTRA_BODY={\"b\": 2}", "HINDSIGHT_API_LLM_REASONING_EFFORT=low",
			"HINDSIGHT_API_CONSOLIDATION_LLM_REASONING_EFFORT=high", "HINDSIGHT_API_RETAIN_LLM_CACHE_AFFINITY=none"},
		{"HINDSIGHT_API_RETAIN_LLM_API_KEY=", "HINDSIGHT_API_RETAIN_LLM_MODEL=", "HINDSIGHT_API_REFLECT_LLM_API_KEY=r-key"},
		{"HINDSIGHT_API_RETAIN_LLM_PROVIDER=groq", "HINDSIGHT_API_RETAIN_LLM_BASE_URL=http://retain/v1", "HINDSIGHT_API_VLM_PROVIDER=openrouter"},
		{"HINDSIGHT_API_VLM_PROVIDER=ollama", "HINDSIGHT_API_LLM_VISION=true"},
		{"HINDSIGHT_API_VLM_MODEL=eyes", "HINDSIGHT_API_LLM_VISION=false", "HINDSIGHT_API_VLM_TIMEOUT=7", "HINDSIGHT_API_VLM_MAX_RETRIES=0",
			"HINDSIGHT_API_VLM_INITIAL_BACKOFF=0.5", "HINDSIGHT_API_VLM_MAX_BACKOFF=9"},
	}
	for _, extra := range fixed {
		compareOps(t, o, append(append([]string{}, opBase...), extra...))
	}
	r := rand.New(rand.NewPCG(20261219, 0))
	keys := []string{"PROVIDER", "MODEL", "BASE_URL", "API_KEY", "REASONING_EFFORT", "CACHE_AFFINITY", "EXTRA_BODY"}
	values := map[string][]string{
		"PROVIDER": {"openai", "groq", "openrouter", "ollama", "anthropic", ""}, "MODEL": {"m1", "m2", ""},
		"BASE_URL": {"http://h1/v1", "http://h2/v1", ""}, "API_KEY": {"k1", "k2", ""},
		"REASONING_EFFORT": {"low", "high", ""}, "CACHE_AFFINITY": {"auto", "none", "openai_prompt_cache_key", ""},
		"EXTRA_BODY": {`{"x": 1}`, `{}`, `null`}, "TIMEOUT": {"5", "12.5"}, "MAX_RETRIES": {"0", "4"}, "VISION": {"true", "false"},
	}
	for i := range 150 {
		env := append([]string{}, opBase...)
		for _, prefix := range append([]string{""}, "RETAIN_", "REFLECT_", "CONSOLIDATION_", "MENTAL_MODEL_REFRESH_") {
			for _, k := range keys {
				if prefix == "" && (k == "PROVIDER" || k == "API_KEY") || r.IntN(4) != 0 {
					continue
				}
				vs := values[k]
				env = append(env, fmt.Sprintf("HINDSIGHT_API_%sLLM_%s=%s", prefix, k, vs[r.IntN(len(vs))]))
			}
		}
		for _, k := range append(keys, "TIMEOUT", "MAX_RETRIES", "VISION") {
			if r.IntN(3) == 0 {
				vs := values[k]
				env = append(env, "HINDSIGHT_API_VLM_"+k+"="+vs[r.IntN(len(vs))])
			}
		}
		if t.Failed() {
			t.Fatalf("stopped at random case %d", i)
		}
		compareOps(t, o, env)
	}
}
