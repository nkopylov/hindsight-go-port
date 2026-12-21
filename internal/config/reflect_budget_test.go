package config

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// Upstream tests/test_config_validation.py test_reflect_context_budget_* (410035a1f, #7260).
func TestReflectContextBudgetFollowsOllamaNumCtx(t *testing.T) {
	for _, c := range []struct {
		provider, numCtx, completion, explicit string
		want                                   int
	}{
		{"ollama", "", "", "", 100_000},
		{"ollama", "32768", "8192", "", 22118},
		{"ollama", "32768", "", "", 22118},
		{"ollama", "1000000", "", "", 100_000},
		{"ollama", "32768", "8192", "50000", 50_000},
		{"ollama", "32768", "8192", "0", 0},
		{"openai", "32768", "8192", "", 100_000},
		{"Ollama", "32768", "8192", "", 22118},
	} {
		env := []string{"HINDSIGHT_API_LLM_PROVIDER=" + c.provider, "HINDSIGHT_API_LLM_API_KEY=test-key"}
		for k, v := range map[string]string{"HINDSIGHT_API_LLM_OLLAMA_NUM_CTX": c.numCtx,
			"HINDSIGHT_API_REFLECT_MAX_COMPLETION_TOKENS": c.completion, "HINDSIGHT_API_REFLECT_MAX_CONTEXT_TOKENS": c.explicit} {
			if v != "" {
				env = append(env, k+"="+v)
			}
		}
		if got := budgetOf(t, env...); got != c.want {
			t.Errorf("%+v: reflect_max_context_tokens = %d, want %d", c, got, c.want)
		}
	}
}

func TestReflectContextBudgetFollowsAPageRefreshOnOllama(t *testing.T) {
	got := budgetOf(t, "HINDSIGHT_API_LLM_PROVIDER=openai", "HINDSIGHT_API_LLM_API_KEY=test-key",
		"HINDSIGHT_API_MENTAL_MODEL_REFRESH_LLM_PROVIDER=ollama", "HINDSIGHT_API_LLM_OLLAMA_NUM_CTX=32768",
		"HINDSIGHT_API_REFLECT_MAX_COMPLETION_TOKENS=8192")
	if want := 22118; got != want {
		t.Errorf("got %d, want %d", got, want)
	}
}

func TestReflectContextBudgetFollowsAnOllamaFailoverMember(t *testing.T) {
	got := budgetOf(t, "HINDSIGHT_API_LLM_PROVIDER=openai", "HINDSIGHT_API_LLM_API_KEY=test-key",
		"HINDSIGHT_API_REFLECT_LLM_1_PROVIDER=ollama", "HINDSIGHT_API_REFLECT_LLM_1_MODEL=qwen3",
		"HINDSIGHT_API_LLM_OLLAMA_NUM_CTX=32768", "HINDSIGHT_API_REFLECT_MAX_COMPLETION_TOKENS=8192")
	if want := 22118; got != want {
		t.Errorf("got %d, want %d", got, want)
	}
}

func TestReflectContextBudgetWarnsWhenTheReplyFillsTheWindow(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	if got := reflectContextBudgetFor(8192, ptr(8192)); got != 1 {
		t.Errorf("got %d, want 1", got)
	}
	if !strings.Contains(buf.String(), "leaves no room") {
		t.Errorf("no warning:\n%s", buf.String())
	}
}

func budgetOf(t *testing.T, env ...string) int {
	t.Helper()
	cfg, err := Parse(env)
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Static.ReflectMaxContextTokens
}
