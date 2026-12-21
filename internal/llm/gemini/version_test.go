package gemini

import (
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
)

// test_gemini_cache.py: the client targets v1beta unless GOOGLE_GENAI_API_VERSION chooses a
// version, which then stands as the SDK reads it ("beta" is v1beta).
func TestAPIVersion(t *testing.T) {
	cfg, err := config.Load([]string{"HINDSIGHT_API_LLM_PROVIDER=gemini", "HINDSIGHT_API_LLM_API_KEY=fake-key", "HINDSIGHT_API_LLM_MODEL=gemini-2.5-flash"})
	if err != nil {
		t.Fatal(err)
	}
	for env, want := range map[string]string{"": "/v1beta/", "v1": "/v1/", "beta": "/v1beta/", "v1alpha": "/v1alpha/"} {
		t.Setenv(apiVersionEnv, env)
		o, err := OptionsFromConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}
		l, err := New(o)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(l.endpoint, want+"models/gemini-2.5-flash:generateContent") {
			t.Errorf("GOOGLE_GENAI_API_VERSION=%q: %s, want %s", env, l.endpoint, want)
		}
	}
}
