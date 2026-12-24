package openaicompat

import (
	"context"
	"slices"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// test_opencode_host.py: opencode.ai and its subdomains, plus the HINDSIGHT_API_LLM_OPENCODE_DOMAINS
// hosts (exact or parent domain, case-insensitive); look-alikes never match.
func TestIsOpencodeHost(t *testing.T) {
	for base, want := range map[string]bool{
		"https://opencode.ai/zen/go/v1": true, "https://api.opencode.ai/v1": true, "https://api.openai.com/v1": false,
		"https://evil-opencode.ai": false, "https://opencode.ai.evil.example": false, "": false,
	} {
		if got := isOpencodeHost(base, nil); got != want {
			t.Errorf("%q: %t, want %t", base, got, want)
		}
	}
	cfg, err := config.Load([]string{"HINDSIGHT_API_LLM_OPENCODE_DOMAINS= NewAPI.example.com , gw.internal ,"})
	if err != nil {
		t.Fatal(err)
	}
	domains := cfg.Static.LLMOpencodeDomains
	for base, want := range map[string]bool{
		"https://newapi.example.com/v1": true, "https://eu.newapi.example.com/v1": true, "https://gw.internal/v1": true,
		"https://opencode.ai/zen/go/v1": true, "https://evil-newapi.example.com/v1": false,
		"https://newapi.example.com.evil.example/v1": false, "https://example.com/v1": false,
	} {
		if got := isOpencodeHost(base, domains); got != want {
			t.Errorf("%q with %v: %t, want %t", base, domains, got, want)
		}
	}
}

// A configured gateway gets the x-opencode-session header whatever the provider name.
func TestConfiguredGatewayGetsTheSessionHeader(t *testing.T) {
	cfg, err := config.Load([]string{"HINDSIGHT_API_LLM_PROVIDER=openai", "HINDSIGHT_API_LLM_API_KEY=k",
		"HINDSIGHT_API_LLM_BASE_URL=https://gw.internal/v1", "HINDSIGHT_API_LLM_OPENCODE_DOMAINS=gw.internal"})
	if err != nil {
		t.Fatal(err)
	}
	l, err := FromConfig(&cfg.Static)
	if err != nil {
		t.Fatal(err)
	}
	req := l.buildRequest(context.Background(), llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "hi"}}})
	if !slices.ContainsFunc(req.headers, func(h [2]string) bool { return h[0] == "x-opencode-session" }) {
		t.Errorf("headers %v", req.headers)
	}
}

// "auto" gives the Responses API the same prompt_cache_key as chat completions, on OpenAI's own hosts only.
func TestAutoCacheAffinity(t *testing.T) {
	for _, c := range []struct {
		provider, base string
		want           affinityMode
	}{
		{"openai-responses", "", affinityOpenAIKey}, {"openai-responses", "https://eu.api.openai.com/v1", affinityOpenAIKey},
		{"openai-responses", "https://api.x.ai/v1", affinityXAI}, {"openai-responses", "https://gw.example/v1", affinityNone},
		{"openai", "", affinityOpenAIKey}, {"fireworks", "", affinityNone},
	} {
		if got := resolveCacheAffinity(affinityAuto, c.provider, c.base); got != c.want {
			t.Errorf("%s at %q: %s, want %s", c.provider, c.base, got, c.want)
		}
	}
}
