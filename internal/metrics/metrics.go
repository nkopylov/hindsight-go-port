// Package metrics is the Prometheus registry served at /metrics: per-route HTTP request counts,
// durations and in-flight requests under the route template.
package metrics

import (
	"bytes"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/common/expfmt"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

// ContentType is the media type the reference's /metrics answers with.
const ContentType = "text/plain; version=1.0.0; charset=utf-8"

var httpDurationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0}

// Registry holds the server's metrics.
type Registry struct {
	reg        *prometheus.Registry
	duration   *prometheus.HistogramVec
	total      *prometheus.CounterVec
	inProgress *prometheus.GaugeVec
}

// New returns a registry with the HTTP instruments registered.
func New() *Registry {
	r := &Registry{
		reg: prometheus.NewRegistry(),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "hindsight_http_duration_seconds", Help: "Duration of HTTP requests in seconds", Buckets: httpDurationBuckets,
		}, []string{"method", "endpoint", "status_code", "status_class"}),
		total: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "hindsight_http_requests_total", Help: "Total number of HTTP requests",
		}, []string{"method", "endpoint", "status_code", "status_class"}),
		inProgress: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "hindsight_http_requests_in_progress", Help: "Number of HTTP requests in progress",
		}, []string{"method", "endpoint"}),
	}
	r.reg.MustRegister(r.duration, r.total, r.inProgress)
	return r
}

// Begin counts a request in progress; the returned call records its status and duration.
func (r *Registry) Begin(method, endpoint string) func(status int) {
	start := clock.MonoNow()
	g := r.inProgress.WithLabelValues(method, endpoint)
	g.Inc()
	return func(status int) {
		code := strconv.Itoa(status)
		class := strconv.Itoa(status/100) + "xx"
		r.duration.WithLabelValues(method, endpoint, code, class).Observe(clock.Since(start).Seconds())
		r.total.WithLabelValues(method, endpoint, code, class).Inc()
		g.Dec()
	}
}

// ServeHTTP writes the exposition in the Prometheus text format.
func (r *Registry) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	body, err := r.Render()
	if err != nil {
		slog.Error("render metrics", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", ContentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body)
}

// Render returns the exposition text.
func (r *Registry) Render() ([]byte, error) {
	families, err := r.reg.Gather()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := expfmt.NewEncoder(&buf, expfmt.NewFormat(expfmt.TypeTextPlain))
	for _, f := range families {
		if err := enc.Encode(f); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}
