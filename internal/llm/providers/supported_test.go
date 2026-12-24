package providers_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
)

// referenceProviders is valid_providers of engine/llm_wrapper.py at 1.3.3.
var referenceProviders = []string{
	"openai", "openai-responses", "groq", "ollama", "ollama-cloud", "gemini", "anthropic", "lmstudio", "llamacpp",
	"vertexai", "openai-codex", "chatgpt", "claude-code", "cursor", "antigravity", "github-copilot", "mock", "none",
	"minimax", "deepseek", "litellm", "litellmrouter", "bedrock", "volcano", "openrouter", "requesty", "zai",
	"opencode-go", "atlas", "fireworks", "nous", "xai-oauth", "meta",
}

func build(t *testing.T, op string, env ...string) error {
	t.Helper()
	c, err := config.Load(append([]string{"HINDSIGHT_API_LLM_MODEL=m"}, env...))
	if err != nil {
		t.Fatalf("%v: config: %v", env, err)
	}
	if op != "" {
		c = providers.ForOperation(c, op)
	}
	_, _, _, err = providers.New(c, nil, clock.Real{}, nil)
	return err
}

func TestEveryReferenceProviderIsServedOrRefusedByName(t *testing.T) {
	signedOut(t)
	withAgents(t)
	works := strings.Join(providers.Supported(), ", ")
	served := 0
	for _, p := range referenceProviders {
		if slices.Contains(providers.Supported(), p) {
			served++
			if err := build(t, "", "HINDSIGHT_API_LLM_PROVIDER="+p, "HINDSIGHT_API_LLM_API_KEY=k",
				"HINDSIGHT_API_LLM_VERTEXAI_PROJECT_ID=p"); err != nil {
				t.Errorf("%s: %v", p, err)
			}
			continue
		}
		err := build(t, "", "HINDSIGHT_API_LLM_PROVIDER="+p)
		want := "unsupported configuration: LLM provider '" + p + "' is not available in this port. Use one of: " + works
		if err == nil || err.Error() != want {
			t.Errorf("%s without a key:\n got %v\nwant %s", p, err, want)
		}
		var u *config.UnsupportedError
		if !errors.As(err, &u) {
			t.Errorf("%s: %T is not a config.UnsupportedError", p, err)
		}
	}
	if served != len(providers.Supported()) {
		t.Errorf("Supported() names %d providers, %d of them in the reference", len(providers.Supported()), served)
	}
}

func TestCustomProviderIsRefused(t *testing.T) {
	err := build(t, "", "HINDSIGHT_API_LLM_PROVIDER=my_pkg.llm:MyLLM")
	if err == nil || !strings.HasPrefix(err.Error(), "unsupported configuration: LLM provider 'my_pkg.llm:MyLLM' is not available in this port.") {
		t.Errorf("got %v", err)
	}
}

func TestUnknownProvider(t *testing.T) {
	err := build(t, "", "HINDSIGHT_API_LLM_PROVIDER=nope")
	want := "Invalid LLM provider: nope. Must be one of: " + strings.Join(providers.Supported(), ", ")
	if err == nil || err.Error() != want {
		t.Errorf("got %v\nwant %s", err, want)
	}
}

func TestOperationProviderIsRefused(t *testing.T) {
	for op, prefix := range map[string]string{providers.Retain: "RETAIN", providers.Reflect: "REFLECT",
		providers.Consolidation: "CONSOLIDATION", providers.MentalModelRefresh: "MENTAL_MODEL_REFRESH"} {
		err := build(t, op, "HINDSIGHT_API_LLM_PROVIDER=openai", "HINDSIGHT_API_LLM_API_KEY=k",
			"HINDSIGHT_API_"+prefix+"_LLM_PROVIDER=litellm")
		if err == nil || !strings.Contains(err.Error(), "LLM provider 'litellm' is not available in this port.") {
			t.Errorf("%s: got %v", op, err)
		}
	}
}
