package tracing

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/version"
)

// Init turns tracing on when the configuration asks for it, and reports whether it did. defaultService names a
// process whose configuration names none. A failure is logged: tracing never keeps a server from starting.
func Init(s *config.StaticConfig, defaultService string, getenv func(string) string, clk clock.Clock) bool {
	if !s.OtelTracesEnabled {
		return false
	}
	if s.OtelExporterOtlpEndpoint == nil || *s.OtelExporterOtlpEndpoint == "" {
		slog.Warn("OTEL tracing enabled but no endpoint configured. Tracing disabled.")
		return false
	}
	service := defaultService
	if s.OtelServiceName != nil && *s.OtelServiceName != "" {
		service = *s.OtelServiceName
	}
	endpoint := *s.OtelExporterOtlpEndpoint
	if !strings.HasSuffix(endpoint, "/v1/traces") {
		endpoint += "/v1/traces"
	}
	headers := ""
	if s.OtelExporterOtlpHeaders != nil {
		headers = *s.OtelExporterOtlpHeaders
	}
	p, err := newProvider(endpoint, headers, service, s.OtelDeploymentEnvironment, getenv, clk)
	if err != nil {
		slog.Error(fmt.Sprintf("Failed to initialize tracing: %v", err))
		slog.Warn("Continuing without tracing")
		return false
	}
	slog.Info(fmt.Sprintf("Tracing initialized: endpoint=%s, service=%s", endpoint, service))
	if strings.EqualFold(strings.TrimSpace(getenv("OTEL_SDK_DISABLED")), "true") {
		return false
	}
	p.batch.start()
	current.Store(p)
	slog.Info("OpenTelemetry tracing enabled and configured")
	return true
}

// Shutdown turns tracing off and sends the spans still queued, for at most 30 seconds.
func Shutdown() {
	if p := current.Swap(nil); p != nil {
		p.batch.shutdown(shutdownTimeout)
	}
}

func newProvider(endpoint, headers, service, environment string, getenv func(string) string, clk clock.Clock) (*Provider, error) {
	sample, err := sampler(getenv)
	if err != nil {
		return nil, err
	}
	client, err := httpClient(getenv)
	if err != nil {
		return nil, err
	}
	excluded, err := excludedURLs(getenv)
	if err != nil {
		return nil, err
	}
	stop := make(chan struct{})
	exp := &exporter{url: endpoint, client: client, stop: stop, timeout: 10 * time.Second,
		header: exportHeaders(headers, otlpEnv(getenv, "HEADERS"))}
	if v := otlpEnv(getenv, "TIMEOUT"); v != "" {
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && f > 0 && f < math.MaxInt32 {
			exp.timeout = time.Duration(f * float64(time.Second))
		} else {
			slog.Warn(fmt.Sprintf("Invalid timeout value '%s', using default of 10 seconds", v))
		}
	}
	switch v := strings.ToLower(strings.TrimSpace(otlpEnv(getenv, "COMPRESSION"))); v {
	case "", "none":
	case "gzip", "deflate":
		exp.compression = v
		if exp.header.Get("Content-Encoding") == "" {
			exp.header.Set("Content-Encoding", v)
		}
	default:
		slog.Warn("Unsupported compression type: " + v)
	}
	p := &Provider{sample: sample, clock: clk, ids: ids.Default, excluded: excluded,
		resource: resource(service, environment, getenv)}
	p.batch = &batcher{delay: time.Duration(envInt(getenv, "OTEL_BSP_SCHEDULE_DELAY", 5000)) * time.Millisecond,
		maxQueue: envInt(getenv, "OTEL_BSP_MAX_QUEUE_SIZE", 2048), maxBatch: envInt(getenv, "OTEL_BSP_MAX_EXPORT_BATCH_SIZE", 512),
		export: func(spans []*Span) { exp.send(encodeRequest(p.resource, spans)) }, stopNow: func() { close(stop) }}
	if p.batch.maxBatch > p.batch.maxQueue {
		return nil, errors.New("max_export_batch_size must be less than or equal to max_queue_size.") //nolint:staticcheck // the reference's text
	}
	return p, nil
}

// otlpEnv is the exporter's own variable for traces, else the one for all signals.
func otlpEnv(getenv func(string) string, name string) string {
	if v := getenv("OTEL_EXPORTER_OTLP_TRACES_" + name); v != "" {
		return v
	}
	return getenv("OTEL_EXPORTER_OTLP_" + name)
}

func envInt(getenv func(string) string, name string, def int) int {
	v := getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		slog.Warn(fmt.Sprintf("Unable to parse value for %s as a positive integer. Defaulting to %d.", name, def))
		return def
	}
	return n
}

// exportHeaders are the headers of every export: the setting's "k=v,k2=v2" over the exporter's own variable.
func exportHeaders(setting, env string) http.Header {
	h := http.Header{"Content-Type": {"application/x-protobuf"}, "User-Agent": {"OTel-OTLP-Exporter-Hindsight-Go/" + version.API}}
	for _, pair := range strings.Split(env, ",") {
		if k, v, ok := strings.Cut(pair, "="); ok {
			h.Set(strings.TrimSpace(unquote(k)), strings.TrimSpace(unquote(v)))
		}
	}
	for _, pair := range strings.Split(setting, ",") {
		if k, v, ok := strings.Cut(pair, "="); ok {
			h.Set(strings.TrimSpace(k), strings.TrimSpace(v))
		}
	}
	return h
}

func unquote(s string) string {
	if u, err := url.PathUnescape(s); err == nil {
		return u
	}
	return s
}

func resource(service, environment string, getenv func(string) string) []Attr {
	attrs := []Attr{Str("telemetry.sdk.language", "go"), Str("telemetry.sdk.name", "hindsight-go-port"),
		Str("telemetry.sdk.version", version.API), Str("service.instance.id", ids.NewUUID().String())}
	set := func(k, v string) {
		for i := range attrs {
			if attrs[i].key == k {
				attrs[i].str = v
				return
			}
		}
		attrs = append(attrs, Str(k, v))
	}
	if env := getenv("OTEL_RESOURCE_ATTRIBUTES"); env != "" {
		for _, item := range strings.Split(env, ",") {
			k, v, ok := strings.Cut(item, "=")
			if !ok {
				slog.Warn("Invalid key value resource attribute pair " + item)
				continue
			}
			set(strings.TrimSpace(k), unquote(strings.TrimSpace(v)))
		}
	}
	set("service.name", service)
	set("service.version", version.API)
	set("deployment.environment.name", environment)
	return attrs
}

// sampler reads OTEL_TRACES_SAMPLER; the parent-based ones, the default included, keep the parent's decision.
func sampler(getenv func(string) string) (func(SpanContext, [16]byte) bool, error) {
	name := strings.ToLower(getenv("OTEL_TRACES_SAMPLER"))
	base, parentBased := strings.CutPrefix(name, "parentbased_")
	var root func([16]byte) bool
	switch base {
	case "always_on":
		root = func([16]byte) bool { return true }
	case "always_off":
		root = func([16]byte) bool { return false }
	case "traceidratio":
		rate, err := strconv.ParseFloat(strings.TrimSpace(getenv("OTEL_TRACES_SAMPLER_ARG")), 64)
		if err != nil {
			slog.Warn("Could not convert TRACES_SAMPLER_ARG to float. Using default rate 1.0.")
			rate = 1
		}
		if !(rate >= 0 && rate <= 1) {
			return nil, errors.New("Probability must be in range [0.0, 1.0].") //nolint:staticcheck // the reference's text
		}
		root = ratio(rate)
	default:
		if name != "" {
			slog.Warn("Couldn't recognize sampler " + name + ".")
		}
		root, parentBased = func([16]byte) bool { return true }, true
	}
	return func(parent SpanContext, traceID [16]byte) bool {
		if parentBased && parent.Valid() {
			return parent.Flags&flagSampled != 0
		}
		return root(traceID)
	}, nil
}

// ratio samples the traces whose low 64 id bits are below rate·2^64.
func ratio(rate float64) func([16]byte) bool {
	bound, _ := new(big.Float).SetMantExp(big.NewFloat(rate), 64).Int(nil)
	if !bound.IsUint64() {
		return func([16]byte) bool { return true }
	}
	limit := bound.Uint64()
	return func(id [16]byte) bool { return low64(id) < limit }
}

func httpClient(getenv func(string) string) (*http.Client, error) {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if f := otlpEnv(getenv, "CERTIFICATE"); f != "" {
		pem, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no certificate in %s", f)
		}
		t.TLSClientConfig.RootCAs = pool
	}
	if cert := otlpEnv(getenv, "CLIENT_CERTIFICATE"); cert != "" {
		key := otlpEnv(getenv, "CLIENT_KEY")
		if key == "" {
			key = cert
		}
		c, err := tls.LoadX509KeyPair(cert, key)
		if err != nil {
			return nil, err
		}
		t.TLSClientConfig.Certificates = []tls.Certificate{c}
	}
	return &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

// excludedURLs matches the request URLs that get no server span: a comma-separated list of patterns, by default the
// health check and the metrics.
func excludedURLs(getenv func(string) string) (func(string) bool, error) {
	list := getenv("OTEL_PYTHON_FASTAPI_EXCLUDED_URLS")
	if list == "" {
		list = "health,metrics"
	}
	var parts []string
	for _, p := range strings.Split(list, ",") {
		parts = append(parts, strings.TrimSpace(p))
	}
	re, err := regexp.Compile(strings.Join(parts, "|"))
	if err != nil {
		return nil, err
	}
	return re.MatchString, nil
}
