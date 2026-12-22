package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
)

const testKey = "hs-test-key"

func newServer(t *testing.T, env ...string) *Server {
	t.Helper()
	cfg, err := config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := apikey.FromEnv(env, cfg.Static.DatabaseSchema)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Deps{
		Engine:  engine.New(cfg, nil, auth, clock.Real{}),
		Config:  cfg,
		Metrics: metrics.New(),
		Started: clock.MonoNow(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type answer struct {
	status int
	header http.Header
	body   string
}

func do(t *testing.T, h http.Handler, method, path, auth, body string) answer {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return answer{w.Code, w.Header(), w.Body.String()}
}

func TestVersionFeaturesForcedOff(t *testing.T) {
	s := newServer(t, "HINDSIGHT_API_ENABLE_KB=true",
		"HINDSIGHT_API_ENABLE_FILE_UPLOAD_API=true", "HINDSIGHT_API_ENABLE_DOCUMENT_EXPORT_API=true",
		"HINDSIGHT_API_ENABLE_DOCUMENT_IMPORT_API=true", "HINDSIGHT_API_AUDIT_LOG_ENABLED=true")
	want := `{"api_version":"1.4.0","features":{"observations":true,"mcp":true,"worker":true,` +
		`"bank_config_api":true,"bank_llm_health":false,"file_upload_api":false,"document_export_api":false,` +
		`"document_import_api":false,"knowledge_banks":false,"sessions":true,"audit_log":true,"llm_trace":true,"store_document_text":true}}`
	for _, p := range []string{"/version", "/v1/version"} {
		a := do(t, s.Handler(), "GET", p, "", "")
		if a.status != 200 || a.body != want || a.header.Get("Content-Type") != "application/json" {
			t.Fatalf("%s: %d %s %s", p, a.status, a.header.Get("Content-Type"), a.body)
		}
	}
	if a := do(t, s.Handler(), "GET", "/api/version", "", ""); a.status != 404 || a.body != `{"detail":"Not Found"}` {
		t.Fatalf("/api/version: %d %s", a.status, a.body)
	}
}

func TestLiveness(t *testing.T) {
	a := do(t, newServer(t).Handler(), "GET", "/health/live", "", "")
	var got map[string]any
	if err := json.Unmarshal([]byte(a.body), &got); err != nil || a.status != 200 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	if !strings.HasPrefix(a.body, `{"status":"alive","version":"1.4.0","uptime_seconds":`) {
		t.Fatalf("body %s", a.body)
	}
}

func TestReadinessNotInitialized(t *testing.T) {
	s := newServer(t)
	for _, p := range []string{"/health", "/health/ready"} {
		a := do(t, s.Handler(), "GET", p, "", "")
		if a.status != 503 || a.body != `{"status":"unhealthy","reason":"not_initialized"}` {
			t.Fatalf("%s: %d %s", p, a.status, a.body)
		}
	}
}

func TestMetrics(t *testing.T) {
	s := newServer(t)
	do(t, s.Handler(), "GET", "/version", "", "")
	a := do(t, s.Handler(), "GET", "/metrics", "", "")
	if a.status != 200 || a.header.Get("Content-Type") != metrics.ContentType {
		t.Fatalf("%d %s", a.status, a.header.Get("Content-Type"))
	}
	if !strings.Contains(a.body, `hindsight_http_requests_total{endpoint="/version",method="GET",otel_scope_name="hindsight_api.metrics",`+
		`otel_scope_schema_url="",otel_scope_version="",status_class="2xx",status_code="200"} 1`) {
		t.Fatalf("no /version count:\n%s", a.body)
	}
}

func TestIgnoredParamsOnMonitoring(t *testing.T) {
	a := do(t, newServer(t).Handler(), "GET", "/version?foo=1&bar=2", "", "")
	if a.status != 200 || a.header.Get("X-Ignored-Params") != "foo, bar" {
		t.Fatalf("%d %q", a.status, a.header.Get("X-Ignored-Params"))
	}
}

func TestBasePath(t *testing.T) {
	s := newServer(t, "HINDSIGHT_API_BASE_PATH=/hs")
	for _, p := range []string{"/hs/version", "/version"} {
		if a := do(t, s.Handler(), "GET", p, "", ""); a.status != 200 {
			t.Fatalf("%s: %d %s", p, a.status, a.body)
		}
	}
}

func TestGoneStubs(t *testing.T) {
	s := newServer(t)
	for _, c := range []struct{ method, path, body, prefix string }{
		{"GET", "/v1/default/banks/b1/profile", "", "The bank profile endpoints have been removed."},
		{"PUT", "/v1/default/banks/b1/profile", `{"disposition":{"skepticism":3,"literalism":3,"empathy":3}}`, "The bank profile endpoints have been removed."},
		{"POST", "/v1/default/banks/b1/background", `{"content":"x"}`, "The bank background endpoint has been removed."},
		{"POST", "/v1/default/banks/b1/entities/e1/regenerate", "", "This endpoint is deprecated."},
		{"GET", "/v1/default/banks/b1/document-transfer", "", "Synchronous document export has been removed"},
	} {
		a := do(t, s.Handler(), c.method, c.path, "", c.body)
		var got struct{ Detail string }
		_ = json.Unmarshal([]byte(a.body), &got)
		if a.status != 410 || !strings.HasPrefix(got.Detail, c.prefix) {
			t.Errorf("%s %s: %d %s", c.method, c.path, a.status, a.body)
		}
	}
	a := do(t, s.Handler(), "GET", "/v1/default/banks/my%20bank/document-transfer", "", "")
	if !strings.Contains(a.body, "POST /v1/default/banks/my bank/document-transfer/export, poll GET /v1/default/banks/my bank/operations/{operation_id}, then") {
		t.Fatalf("bank id not in the detail: %s", a.body)
	}
	if a := do(t, s.Handler(), "PUT", "/v1/default/banks/b1/profile", "", `{}`); a.status != 422 {
		t.Fatalf("PUT profile without disposition: %d %s (body validation comes before the 410)", a.status, a.body)
	}
}

func TestAuthOrder(t *testing.T) {
	s := newServer(t, "HINDSIGHT_API_TENANT_EXTENSION="+apikey.APIKeyExtension, "HINDSIGHT_API_TENANT_API_KEY="+testKey)
	err := s.Handle("GET", "/v1/default/banks", func(w http.ResponseWriter, r *http.Request, _ *binding.Bound) {
		if _, err := s.d.Engine.Authenticate(r.Context(), RequestContext(r)); err != nil {
			WriteError(w, err, "GET /v1/default/banks")
			return
		}
		w.WriteHeader(204)
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	const denied = `{"detail":"Authentication failed: Invalid API key"}`
	for _, auth := range []string{"", "Bearer wrong", "wrong", "Bearer " + testKey + "x"} {
		a := do(t, h, "GET", "/v1/default/banks", auth, "")
		if a.status != 401 || a.body != denied || a.header.Get("WWW-Authenticate") != "" {
			t.Fatalf("auth %q: %d %s %v", auth, a.status, a.body, a.header)
		}
		if a := do(t, h, "GET", "/v1/default/banks?limit=abc", auth, ""); a.status != 422 {
			t.Fatalf("auth %q: validation must answer before authentication, got %d", auth, a.status)
		}
		for _, p := range []string{"/health/live", "/version", "/v1/version", "/metrics", "/openapi.json", "/v1/default/banks/b/profile"} {
			if a := do(t, h, "GET", p, auth, ""); a.status != 200 && a.status != 410 {
				t.Fatalf("%s with auth %q: %d %s", p, auth, a.status, a.body)
			}
		}
		if a := do(t, h, "GET", "/health", auth, ""); a.status == 401 {
			t.Fatalf("/health authenticated")
		}
	}
	for _, auth := range []string{"Bearer " + testKey, "bEaReR   " + testKey + " ", testKey, "  " + testKey} {
		if a := do(t, h, "GET", "/v1/default/banks", auth, ""); a.status != 204 {
			t.Fatalf("auth %q: %d %s", auth, a.status, a.body)
		}
	}
}

func TestWriteError(t *testing.T) {
	for _, c := range []struct {
		err    error
		status int
		body   string
	}{
		{&engine.ErrValue{Msg: "bad input"}, 400, `{"detail":"bad input"}`},
		{engine.BankNotFound("b"), 404, `{"detail":"Bank 'b' not found"}`},
		{&apikey.AuthenticationError{Reason: "Invalid API key"}, 401, `{"detail":"Authentication failed: Invalid API key"}`},
		{io.ErrUnexpectedEOF, 500, `{"detail":"unexpected EOF"}`},
	} {
		w := httptest.NewRecorder()
		WriteError(w, c.err, "test")
		if w.Code != c.status || w.Body.String() != c.body {
			t.Errorf("%v: %d %s", c.err, w.Code, w.Body.String())
		}
	}
}
