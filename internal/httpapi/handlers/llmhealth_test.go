package handlers

import (
	"regexp"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
)

func TestBankLLMHealthMock(t *testing.T) {
	s := newServer(t, "HINDSIGHT_API_ENABLE_BANK_LLM_HEALTH=true", "HINDSIGHT_API_LLM_PROVIDER=mock")
	a := do(t, s.Handler(), "POST", "/v1/default/banks/llm-ok/health/llm", "", "")
	op := func(name string) string {
		return `\{"operation":"` + name + `","ok":true,"status":"connected","latency_ms":[0-9.e-]+\}`
	}
	want := regexp.MustCompile(`^\{"bank_id":"llm-ok","operations":\[` + op("retain") + `,` + op("consolidation") + `,` + op("reflect") + `\]\}$`)
	if a.status != 200 || !want.MatchString(a.body) || a.header.Get("Content-Type") != "application/json" {
		t.Fatalf("%d %s %s", a.status, a.header.Get("Content-Type"), a.body)
	}
}

func TestBankLLMHealthNotConfigured(t *testing.T) {
	s := newServer(t, "HINDSIGHT_API_ENABLE_BANK_LLM_HEALTH=true", "HINDSIGHT_API_LLM_PROVIDER=none")
	a := do(t, s.Handler(), "POST", "/v1/default/banks/llm-none/health/llm", "", "")
	const want = `{"bank_id":"llm-none","operations":[` +
		`{"operation":"retain","ok":false,"status":"not_configured","latency_ms":null},` +
		`{"operation":"consolidation","ok":false,"status":"not_configured","latency_ms":null},` +
		`{"operation":"reflect","ok":false,"status":"not_configured","latency_ms":null}]}`
	if a.status != 200 || a.body != want {
		t.Fatalf("%d %s", a.status, a.body)
	}
}

func TestBankLLMHealthDisabledBeforeAuth(t *testing.T) {
	s := newServer(t, "HINDSIGHT_API_TENANT_EXTENSION="+apikey.APIKeyExtension, "HINDSIGHT_API_TENANT_API_KEY="+testKey)
	a := do(t, s.Handler(), "POST", "/v1/default/banks/llm-off/health/llm", "Bearer wrong", "")
	if a.status != 404 || a.body != `{"detail":"Bank LLM health check is disabled. Set HINDSIGHT_API_ENABLE_BANK_LLM_HEALTH=true to enable."}` {
		t.Fatalf("%d %s", a.status, a.body)
	}
}

func TestBankLLMHealthAuthenticates(t *testing.T) {
	s := newServer(t, "HINDSIGHT_API_ENABLE_BANK_LLM_HEALTH=true", "HINDSIGHT_API_LLM_PROVIDER=mock",
		"HINDSIGHT_API_TENANT_EXTENSION="+apikey.APIKeyExtension, "HINDSIGHT_API_TENANT_API_KEY="+testKey)
	h := s.Handler()
	if a := do(t, h, "POST", "/v1/default/banks/b/health/llm", "Bearer wrong", ""); a.status != 401 ||
		a.body != `{"detail":"Authentication failed: Invalid API key"}` {
		t.Fatalf("wrong key: %d %s", a.status, a.body)
	}
	if a := do(t, h, "POST", "/v1/default/banks/b/health/llm", "Bearer "+testKey, ""); a.status != 200 {
		t.Fatalf("right key: %d %s", a.status, a.body)
	}
}
