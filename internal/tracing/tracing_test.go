package tracing_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/harness/otlprecv"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
)

const (
	remoteTrace = "0af7651916cd43dd8448eb211c80319c"
	remoteSpan  = "b7ad6b7169203331"
	traceparent = "00-" + remoteTrace + "-" + remoteSpan + "-01"
)

func byName(t *testing.T, spans []otlprecv.Span) map[string]otlprecv.Span {
	t.Helper()
	m := map[string]otlprecv.Span{}
	for _, s := range spans {
		if _, ok := m[s.Name]; ok {
			t.Fatalf("two spans named %s", s.Name)
		}
		m[s.Name] = s
	}
	return m
}

func logs(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func none(string) string { return "" }

func TestInitWithoutSettings(t *testing.T) {
	out := logs(t)
	endpoint := "http://127.0.0.1:1"
	if tracing.Init(&config.StaticConfig{OtelExporterOtlpEndpoint: &endpoint}, "x", none, clock.Real{}) || out.Len() > 0 {
		t.Errorf("off by default: %s", out)
	}
	if tracing.Init(&config.StaticConfig{OtelTracesEnabled: true}, "x", none, clock.Real{}) ||
		!strings.Contains(out.String(), "OTEL tracing enabled but no endpoint configured. Tracing disabled.") {
		t.Errorf("without an endpoint: %s", out)
	}
	bad := func(k string) string {
		return map[string]string{"OTEL_EXPORTER_OTLP_CERTIFICATE": "/does/not/exist"}[k]
	}
	if tracing.Init(&config.StaticConfig{OtelTracesEnabled: true, OtelExporterOtlpEndpoint: &endpoint}, "x", bad, clock.Real{}) ||
		!strings.Contains(out.String(), "Continuing without tracing") {
		t.Errorf("a failure must only be logged: %s", out)
	}
	if tracing.Enabled() {
		t.Error("enabled")
	}
	tracing.Shutdown() // without Init a no-op
}

func TestSpanTree(t *testing.T) {
	finish := otlprecv.On(t, map[string]string{"OTEL_RESOURCE_ATTRIBUTES": "team=memory%20x,service.name=ignored"})
	ctx, op := tracing.StartOperation(context.Background(), "retain", "bank-a")
	traceID := tracing.TraceID(ctx)
	leaf := tracing.StartLeaf(ctx, "leaf")
	leaf.SetInt("n", 3)
	leaf.SetInt("n", 4)
	leaf.SetStatus(tracing.StatusError, "first")
	leaf.SetStatus(tracing.StatusOK, "not kept")
	leaf.SetStatus(tracing.StatusError, "OK is final")
	leaf.End()
	leaf.SetStr("late", "x")
	_, child := tracing.Start(ctx, "child")
	child.AddEvent("e", tracing.Str("k", "v\xff"))
	child.Finish(errors.New("boom"))
	tracing.RecordFinished(ctx, "call", 2*time.Second, func(s *tracing.Span) { s.SetBool("b", true) })
	op.Finish(context.Canceled)
	op.End()

	spans := finish()
	if len(spans) != 4 {
		t.Fatalf("%d spans", len(spans))
	}
	m := byName(t, spans)
	root := m["hindsight.retain"]
	if root.TraceID != traceID || root.ParentID != "" || root.Kind != 1 || root.StatusCode != 0 || len(root.Events) != 0 ||
		root.Attrs["hindsight.operation"] != "retain" || root.Attrs["hindsight.bank_id"] != "bank-a" || root.Scope != "hindsight_api.tracing" {
		t.Errorf("root: %+v", root)
	}
	for _, name := range []string{"leaf", "child", "call"} {
		if s := m[name]; s.ParentID != root.SpanID || s.TraceID != traceID {
			t.Errorf("%s is not a child of the operation: %+v", name, s)
		}
	}
	if s := m["leaf"]; s.Attrs["n"] != int64(4) || s.StatusCode != 1 || s.StatusMessage != "" || s.Attrs["late"] != nil {
		t.Errorf("leaf: %+v", s)
	}
	c := m["child"]
	if c.StatusCode != 2 || c.StatusMessage != "Exception: boom" || len(c.Events) != 2 || c.Events[0].Attrs["k"] != "v\uFFFD" ||
		c.Events[1].Name != "exception" || c.Events[1].Attrs["exception.message"] != "boom" {
		t.Errorf("child: %+v", c)
	}
	if s := m["call"]; s.End-s.Start != uint64(2*time.Second) || s.Attrs["b"] != true {
		t.Errorf("call: %+v", s)
	}
	r := root.Resource
	if r["service.name"] != "hindsight-api" || r["service.version"] != "1.4.1" || r["deployment.environment.name"] != "test" || r["team"] != "memory x" {
		t.Errorf("resource: %v", r)
	}
}

// Every span of a bank's operation names the bank; an explicit one stays.
func TestBankAttribute(t *testing.T) {
	finish := otlprecv.On(t, nil)
	bank := "bank-a"
	bound := llm.WithBankID(context.Background(), &bank)
	_, a := tracing.Start(bound, "bound")
	a.End()
	_, b := tracing.Start(bound, "explicit")
	b.SetStr("hindsight.bank_id", "other")
	b.End()
	_, c := tracing.Start(context.Background(), "unbound")
	c.End()
	m := byName(t, finish())
	if m["bound"].Attrs["hindsight.bank_id"] != "bank-a" || m["explicit"].Attrs["hindsight.bank_id"] != "other" || m["unbound"].Attrs["hindsight.bank_id"] != nil {
		t.Errorf("%+v", m)
	}
}

func TestIncomingContext(t *testing.T) {
	finish := otlprecv.On(t, nil)
	for name, h := range map[string]http.Header{
		"remote":     {"Traceparent": {traceparent}, "Tracestate": {"a=1 , b=2"}},
		"not kept":   {"Traceparent": {traceparent}, "Tracestate": {"a=1,a=2"}},
		"none":       {},
		"malformed":  {"Traceparent": {"00-" + remoteTrace + "-zz-01"}},
		"zero":       {"Traceparent": {"00-" + strings.Repeat("0", 32) + "-" + remoteSpan + "-01"}},
		"version ff": {"Traceparent": {"ff" + traceparent[2:]}},
	} {
		ctx, s := tracing.StartServer(context.Background(), h, "http://h/v1/x")
		s.SetName(name)
		if want := name == "remote" || name == "not kept"; (tracing.TraceID(ctx) == remoteTrace) != want {
			t.Errorf("%s: trace %s", name, tracing.TraceID(ctx))
		}
		s.End()
	}
	unsampled, s := tracing.StartServer(context.Background(), http.Header{"Traceparent": {traceparent[:len(traceparent)-2] + "00"}}, "http://h/v1/x")
	if _, child := tracing.Start(unsampled, "child"); s.Recording() || child.Recording() || tracing.TraceID(unsampled) != remoteTrace {
		t.Error("the caller's decision not to sample must hold for the whole trace, which keeps its id")
	}
	for _, url := range []string{"http://h/health", "http://h/metrics"} {
		if ctx, s := tracing.StartServer(context.Background(), http.Header{"Traceparent": {traceparent}}, url); s != nil || tracing.TraceID(ctx) != "" {
			t.Errorf("%s is traced", url)
		}
	}
	m := byName(t, finish())
	if len(m) != 6 {
		t.Fatalf("%d spans", len(m))
	}
	if r := m["remote"]; r.ParentID != remoteSpan || r.TraceState != "a=1,b=2" || r.Kind != 2 || r.Flags != 0x300 {
		t.Errorf("remote: %+v", r)
	}
	if s := m["not kept"].TraceState; s != "" {
		t.Errorf("tracestate with a duplicate: %q", s)
	}
}

func TestExcludedURLsAreConfigurable(t *testing.T) {
	otlprecv.On(t, map[string]string{"OTEL_PYTHON_FASTAPI_EXCLUDED_URLS": "nothing, v1/secret"})
	if _, s := tracing.StartServer(context.Background(), nil, "http://h/health"); s == nil {
		t.Error("the default list still holds")
	}
	if _, s := tracing.StartServer(context.Background(), nil, "http://h/v1/secret/x"); s != nil {
		t.Error("the list is not used")
	}
}

func TestTaskHandoff(t *testing.T) {
	payload := pyjson.NewOrderedMap()
	tracing.InjectTask(context.Background(), payload)
	if payload.Len() != 0 {
		t.Fatal("tracing is off, yet the payload grew")
	}
	otlprecv.On(t, nil)
	tracing.InjectTask(context.Background(), payload)
	if payload.Len() != 0 {
		t.Fatal("no span, yet the payload grew")
	}
	ctx, s := tracing.StartServer(context.Background(), http.Header{"Traceparent": {traceparent}, "Tracestate": {"a=1"}}, "u")
	defer s.End()
	tracing.InjectTask(ctx, payload)
	text, err := pyjson.Dumps(payload, pyjson.Options{})
	if err != nil || !strings.HasPrefix(text, `{"_traceparent": {"traceparent": "00-`+remoteTrace+"-") || !strings.HasSuffix(text, `-01", "tracestate": "a=1"}}`) {
		t.Fatalf("%s %v", text, err)
	}
	stored, err := pyjson.Loads([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	if got := tracing.TraceID(tracing.ExtractTask(context.Background(), stored.(*pyjson.OrderedMap))); got != remoteTrace {
		t.Errorf("restored trace %q", got)
	}
	for _, v := range []any{nil, "not-a-carrier"} {
		p := pyjson.NewOrderedMap()
		p.Set("_traceparent", v)
		if tracing.TraceID(tracing.ExtractTask(context.Background(), p)) != "" {
			t.Errorf("%v gave a context", v)
		}
	}
}

func TestSamplers(t *testing.T) {
	remote := http.Header{"Traceparent": {traceparent}}
	for _, c := range []struct {
		name, arg    string
		root, remote bool
	}{
		{"", "", true, true},
		{"unknown", "", true, true},
		{"always_on", "", true, true},
		{"always_off", "", false, false},
		{"parentbased_always_off", "", false, true},
		{"traceidratio", "0", false, false},
		{"parentbased_traceidratio", "0", false, true},
		{"traceidratio", "1", true, true},
		{"traceidratio", "x", true, true},
		// 8448eb211c80319c is 0.5167 of 2^64
		{"traceidratio", "0.51", false, false},
	} {
		t.Run(c.name+c.arg, func(t *testing.T) {
			otlprecv.On(t, map[string]string{"OTEL_TRACES_SAMPLER": c.name, "OTEL_TRACES_SAMPLER_ARG": c.arg})
			if _, s := tracing.Start(context.Background(), "x"); c.arg != "0.51" && s.Recording() != c.root {
				t.Errorf("root sampled: %v", s.Recording())
			}
			if _, s := tracing.StartServer(context.Background(), remote, "u"); s.Recording() != c.remote {
				t.Errorf("remote child sampled: %v", s.Recording())
			}
		})
	}
}

func TestExportRequest(t *testing.T) {
	c := &otlprecv.Receiver{}
	srv := httptest.NewServer(c)
	defer srv.Close()
	headers := "Authorization=Basic Zm9vOmJhcg==, x-team = memory,ignored"
	s := &config.StaticConfig{OtelTracesEnabled: true, OtelExporterOtlpEndpoint: &srv.URL, OtelExporterOtlpHeaders: &headers}
	for _, compression := range []string{"", "gzip", "deflate"} {
		env := map[string]string{"OTEL_EXPORTER_OTLP_COMPRESSION": compression, "OTEL_EXPORTER_OTLP_HEADERS": "x-team=env,x-env=a%20b"}
		if !tracing.Init(s, "x", func(k string) string { return env[k] }, clock.Real{}) {
			t.Fatal("off")
		}
		_, span := tracing.Start(context.Background(), "x")
		span.End()
		tracing.Shutdown()
		rs := c.Requests()
		r := rs[len(rs)-1]
		if r.Path != "/v1/traces" || r.Spans != 1 || r.Header.Get("Authorization") != "Basic Zm9vOmJhcg==" || r.Header.Get("X-Team") != "memory" ||
			r.Header.Get("X-Env") != "a b" || r.Header.Get("Content-Type") != "application/x-protobuf" || r.Header.Get("Content-Encoding") != compression {
			t.Errorf("%q: %+v", compression, r)
		}
	}
}

// Spans are never waited for: neither a collector that is down nor one that hangs slows the work or the caller.
func TestBrokenCollector(t *testing.T) {
	hang := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-hang }))
	defer slow.Close()
	defer close(hang)
	for _, endpoint := range []string{"http://127.0.0.1:1", slow.URL} {
		out := logs(t)
		env := map[string]string{"OTEL_BSP_SCHEDULE_DELAY": "1", "OTEL_BSP_MAX_QUEUE_SIZE": "10", "OTEL_BSP_MAX_EXPORT_BATCH_SIZE": "5", "OTEL_EXPORTER_OTLP_TIMEOUT": "0.3"}
		if !tracing.Init(&config.StaticConfig{OtelTracesEnabled: true, OtelExporterOtlpEndpoint: &endpoint}, "x", func(k string) string { return env[k] }, clock.Real{}) {
			t.Fatal("off")
		}
		start := clock.MonoNow()
		for range 1000 {
			_, s := tracing.Start(context.Background(), "x")
			s.End()
		}
		if d := clock.Since(start); d > 250*time.Millisecond {
			t.Errorf("%s: 1000 spans took %s", endpoint, d)
		}
		tracing.Shutdown()
		if d := clock.Since(start); d > 5*time.Second {
			t.Errorf("%s: shutdown took %s", endpoint, d)
		}
		if n := strings.Count(out.String(), "Queue full, dropping Span."); n != 1 {
			t.Errorf("%s: %d warnings of a full queue\n%s", endpoint, n, out)
		}
		if !strings.Contains(out.String(), "Failed to export spans batch") {
			t.Errorf("%s: no word of the failure: %s", endpoint, out)
		}
	}
}

func TestExportRetries(t *testing.T) {
	var tries atomic.Int32
	c := &otlprecv.Receiver{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tries.Add(1) == 1 {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		c.ServeHTTP(w, r)
	}))
	defer srv.Close()
	logs(t)
	tracing.Init(&config.StaticConfig{OtelTracesEnabled: true, OtelExporterOtlpEndpoint: &srv.URL}, "x", none, clock.Real{})
	_, s := tracing.Start(context.Background(), "x")
	s.End()
	tracing.Shutdown()
	if spans, _ := c.Spans(); len(spans) != 1 || tries.Load() != 2 {
		t.Errorf("%d spans after %d tries", len(spans), tries.Load())
	}
}

// A full batch leaves at once, before the delay is over.
func TestFullBatchIsSent(t *testing.T) {
	c := &otlprecv.Receiver{}
	srv := httptest.NewServer(c)
	defer srv.Close()
	env := map[string]string{"OTEL_BSP_SCHEDULE_DELAY": "3600000", "OTEL_BSP_MAX_EXPORT_BATCH_SIZE": "3"}
	tracing.Init(&config.StaticConfig{OtelTracesEnabled: true, OtelExporterOtlpEndpoint: &srv.URL}, "x", func(k string) string { return env[k] }, clock.Real{})
	defer tracing.Shutdown()
	for range 7 {
		_, s := tracing.Start(context.Background(), "x")
		s.End()
	}
	for range 200 {
		if spans, _ := c.Spans(); len(spans) == 6 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("the full batches did not arrive")
}

// offPath is what a recall, a model call and a queued task do on the way when tracing is off.
func offPath(ctx context.Context, payload *pyjson.OrderedMap) {
	c, op := tracing.StartOperation(ctx, "retain", "bank")
	c, s := tracing.Start(c, "hindsight.recall")
	s.SetStr("hindsight.query", "q")
	s.SetInt("hindsight.max_tokens", 4096)
	leaf := tracing.StartLeaf(c, "hindsight.recall_fusion")
	if leaf.Recording() {
		panic("recording")
	}
	leaf.SetInt("hindsight.merged_count", 100)
	leaf.End()
	_ = tracing.TraceID(c)
	tracing.InjectTask(c, payload)
	c = tracing.ExtractTask(c, payload)
	s.SetStatus(tracing.StatusOK, "")
	s.End()
	op.Finish(nil)
	_ = c
}

func TestNoAllocationsWhenOff(t *testing.T) {
	ctx, payload := context.Background(), pyjson.NewOrderedMap()
	if n := testing.AllocsPerRun(1000, func() { offPath(ctx, payload) }); n != 0 {
		t.Errorf("%v allocations with tracing off", n)
	}
}

func BenchmarkOff(b *testing.B) {
	ctx, payload := context.Background(), pyjson.NewOrderedMap()
	b.ReportAllocs()
	for b.Loop() {
		offPath(ctx, payload)
	}
}

func BenchmarkOn(b *testing.B) {
	otlprecv.On(b, nil)
	slog.SetDefault(slog.New(slog.DiscardHandler))
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		c, s := tracing.Start(ctx, "hindsight.recall")
		s.SetStr("hindsight.query", "q")
		leaf := tracing.StartLeaf(c, "hindsight.recall_fusion")
		leaf.End()
		s.End()
	}
}
