package otlprecv

import (
	"net/http/httptest"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
)

// On turns tracing on for a test, with a collector behind it and env as the OTEL_* variables. finish turns it off and
// returns the spans. Tracing is one per process: such tests do not run in parallel.
func On(t testing.TB, env map[string]string) (finish func() []Span) {
	t.Helper()
	c := &Receiver{}
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	s := &config.StaticConfig{OtelTracesEnabled: true, OtelExporterOtlpEndpoint: &srv.URL, OtelDeploymentEnvironment: "test"}
	if !tracing.Init(s, "hindsight-api", func(k string) string { return env[k] }, clock.Real{}) {
		t.Fatal("tracing did not turn on")
	}
	t.Cleanup(tracing.Shutdown)
	return func() []Span {
		t.Helper()
		tracing.Shutdown()
		spans, err := c.Spans()
		if err != nil {
			t.Fatal(err)
		}
		return spans
	}
}
