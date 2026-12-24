// Package metrics records what the server does and serves it at /metrics in the Prometheus text
// format, under the names, labels and buckets of the reference.
package metrics

import (
	"bytes"
	"context"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"runtime"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/common/expfmt"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
)

// ContentType is the media type the reference's /metrics answers with.
const ContentType = "text/plain; version=1.0.0; charset=utf-8"

// The service names target_info carries.
const (
	ServiceAPI    = "hindsight-api"
	ServiceWorker = "hindsight-worker"
)

var (
	httpDurationBuckets      = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}
	operationDurationBuckets = []float64{0.1, 0.25, 0.5, 0.75, 1, 2, 3, 5, 7.5, 10, 15, 20, 30, 60, 120}
	llmDurationBuckets       = []float64{0.1, 0.25, 0.5, 1, 2, 3, 5, 10, 15, 30, 60, 120}
	phaseBuckets             = []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 10}
	// defaultBuckets are OpenTelemetry's, made for milliseconds; the reference uses them for these seconds.
	defaultBuckets = []float64{0, 5, 10, 25, 50, 75, 100, 250, 500, 750, 1000, 2500, 5000, 7500, 10000}
)

// Options are the settings that shape the series.
type Options struct {
	Service       string
	Names         fq.Names
	IncludeTenant bool
	IncludeBankID bool
	// WorkerLabel adds api_worker="0" to every series.
	WorkerLabel      bool
	DiagnosticPhases bool
	// PhaseSampleEvery N records each recall phase with a chance of 1 in N.
	PhaseSampleEvery int
}

// FromConfig is the options of service under st.
func FromConfig(service string, st *config.StaticConfig) Options {
	return Options{Service: service, Names: fq.Names{Configured: st.DatabaseSchema}, IncludeTenant: st.MetricsIncludeTenant,
		IncludeBankID: st.MetricsIncludeBankID, WorkerLabel: service == ServiceAPI && st.MetricsWorkerLabel,
		DiagnosticPhases: st.RecallDiagnosticPhases, PhaseSampleEvery: st.RecallPhaseSampleEvery}
}

// Registry holds the process's metrics. Every Record method accepts a nil Registry and does nothing.
type Registry struct {
	o   Options
	reg *prometheus.Registry

	httpDuration, operationDuration, llmDuration, retainPhaseDuration, recallPhaseDuration *prometheus.HistogramVec
	httpTotal, operationTotal, llmTotal, retainDocuments, retainPhaseCalls, batchFailures  *prometheus.CounterVec
	inputTokens, outputTokens, cachedTokens, thoughtsTokens                                *prometheus.CounterVec
	knowledgeIngestPhaseDuration, knowledgeSearchPhaseDuration                             *prometheus.HistogramVec
	knowledgeIngestPhaseCalls                                                              *prometheus.CounterVec
	httpInProgress                                                                         *prometheus.GaugeVec
	validatorDuration                                                                      *prometheus.HistogramVec
	acquireWait                                                                            prometheus.Histogram
	acquiring                                                                              atomic.Int64
	pool                                                                                   atomic.Pointer[func() PoolStat]
	backlog                                                                                atomic.Pointer[Backlog]
}

var current atomic.Pointer[Registry]

// SetDefault makes r the registry of the code that has no registry passed to it.
func SetDefault(r *Registry) { current.Store(r) }

// Default is the registry of SetDefault, nil without one.
func Default() *Registry { return current.Load() }

// New is a registry with the default settings.
func New() *Registry {
	return NewWith(Options{Service: ServiceAPI, Names: fq.Names{Configured: "public"}, DiagnosticPhases: true, PhaseSampleEvery: 1})
}

// NewWith is a registry with every instrument registered.
func NewWith(o Options) *Registry {
	r := &Registry{o: o, reg: prometheus.NewRegistry()}
	var top prometheus.Registerer = r.reg
	if o.WorkerLabel {
		top = prometheus.WrapRegistererWith(prometheus.Labels{"api_worker": "0"}, top)
	}
	reg := prometheus.WrapRegistererWith(prometheus.Labels{"otel_scope_name": "hindsight_api.metrics",
		"otel_scope_schema_url": "", "otel_scope_version": ""}, top)
	labels := func(names ...string) []string {
		if o.IncludeTenant {
			names = append(names, "tenant")
		}
		return names
	}
	bankLabels := func(names ...string) []string {
		names = labels(names...)
		if o.IncludeBankID {
			names = append(names, "bank_id")
		}
		return names
	}
	histogram := func(name, help string, buckets []float64, labels []string) *prometheus.HistogramVec {
		v := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: name, Help: help, Buckets: buckets}, labels)
		reg.MustRegister(v)
		return v
	}
	counter := func(name, help string, labels []string) *prometheus.CounterVec {
		v := prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, labels)
		reg.MustRegister(v)
		return v
	}

	operation := bankLabels("operation", "source", "success", "budget", "max_tokens")
	r.operationDuration = histogram("hindsight_operation_duration_seconds", "Duration of Hindsight operations in seconds",
		operationDurationBuckets, operation)
	r.operationTotal = counter("hindsight_operation_operations_total", "Total number of operations executed", operation)

	llm := labels("provider", "model", "scope", "success")
	r.llmDuration = histogram("hindsight_llm_duration_seconds", "Duration of LLM API calls in seconds", llmDurationBuckets, llm)
	r.llmTotal = counter("hindsight_llm_calls_total", "Total number of LLM API calls", llm)
	tokens := labels("provider", "model", "scope", "success", "token_bucket")
	r.inputTokens = counter("hindsight_llm_tokens_input_tokens_total", "Number of input tokens for LLM calls", tokens)
	r.outputTokens = counter("hindsight_llm_tokens_output_tokens_total", "Number of output tokens from LLM calls", tokens)
	r.cachedTokens = counter("hindsight_llm_tokens_cached_input_tokens_total",
		"Number of cached input tokens (billed at cached rate) for LLM calls", tokens)
	r.thoughtsTokens = counter("hindsight_llm_tokens_thoughts_tokens_total",
		"Number of reasoning/thinking tokens emitted by the model (billed as output but not surfaced in candidates)", tokens)

	r.retainDocuments = counter("hindsight_retain_documents_total",
		"Documents processed by retain, labelled by extraction outcome (facts/no_facts)", bankLabels("outcome"))
	retainPhase := labels("phase", "store")
	r.retainPhaseDuration = histogram("hindsight_retain_phase_duration_seconds",
		"Time attributed to one phase of a retain (phases overlap under concurrency)", defaultBuckets, retainPhase)
	r.retainPhaseCalls = counter("hindsight_retain_phase_calls_total",
		"Number of times a retain phase ran -- the round-trip count per phase", retainPhase)
	r.recallPhaseDuration = histogram("hindsight_recall_phase_duration_seconds",
		"Time attributed to one phase of a recall (diagnostic phases are subsets, not siblings)", phaseBuckets,
		labels("phase", "diagnostic"))
	r.validatorDuration = histogram("hindsight_validator_phase_duration_seconds",
		"Time in an operation-validator hook, which runs outside the operation's own timer", defaultBuckets, labels("operation", "hook"))
	r.knowledgeIngestPhaseDuration = histogram("hindsight_knowledge_ingest_phase_duration_seconds",
		"Time attributed to one phase of a knowledge-bank ingest batch", defaultBuckets, retainPhase)
	r.knowledgeIngestPhaseCalls = counter("hindsight_knowledge_ingest_phase_calls_total",
		"Number of times a knowledge-ingest phase ran -- the round-trip count per phase", retainPhase)
	r.knowledgeSearchPhaseDuration = histogram("hindsight_knowledge_search_phase_duration_seconds",
		"Time attributed to one phase of a knowledge-bank search (store.* are parts of store.search)", phaseBuckets, retainPhase)
	r.batchFailures = counter("hindsight_consolidation_batch_failures_calls_total",
		"Consolidation LLM batch calls that failed, by failure class -- including those whose facts adaptive bisection later rescued",
		labels("failure_class", "error_type"))

	request := labels("method", "endpoint", "status_code", "status_class")
	r.httpDuration = histogram("hindsight_http_duration_seconds", "Duration of HTTP requests in seconds", httpDurationBuckets, request)
	r.httpTotal = counter("hindsight_http_requests_total", "Total number of HTTP requests", request)
	r.httpInProgress = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "hindsight_http_requests_in_progress_requests", Help: "Number of HTTP requests in progress",
	}, []string{"method", "endpoint"})
	r.acquireWait = prometheus.NewHistogram(prometheus.HistogramOpts{Name: "hindsight_db_pool_acquire_wait_seconds",
		Help: "Time spent waiting to acquire a pooled database connection", Buckets: defaultBuckets})
	reg.MustRegister(r.httpInProgress, r.acquireWait, newProcess(), newGauges(r))

	target := prometheus.NewGauge(prometheus.GaugeOpts{Name: "target_info", Help: "Target metadata",
		ConstLabels: prometheus.Labels{"service_name": o.Service, "service_version": "1.0.0"}})
	target.Set(1)
	top.MustRegister(target)
	if runtime.GOOS == "linux" {
		top.MustRegister(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	}
	return r
}

func (r *Registry) values(ctx context.Context, vals ...string) []string {
	if r.o.IncludeTenant {
		vals = append(vals, r.o.Names.Schema(ctx))
	}
	return vals
}

func (r *Registry) bankValues(ctx context.Context, bankID string, vals ...string) []string {
	vals = r.values(ctx, vals...)
	if r.o.IncludeBankID {
		vals = append(vals, bankID)
	}
	return vals
}

// Begin counts a request in progress; the returned call records its status and duration.
func (r *Registry) Begin(method, endpoint string) func(ctx context.Context, status int) {
	start := clock.MonoNow()
	g := r.httpInProgress.WithLabelValues(method, endpoint)
	g.Inc()
	return func(ctx context.Context, status int) {
		vals := r.values(ctx, method, endpoint, strconv.Itoa(status), strconv.Itoa(status/100)+"xx")
		r.httpDuration.WithLabelValues(vals...).Observe(clock.Since(start).Seconds())
		r.httpTotal.WithLabelValues(vals...).Inc()
		g.Dec()
	}
}

// LLMCall is one attempt at a provider that was answered or is about to be retried.
type LLMCall struct {
	Provider, Model, Scope                                  string
	Duration                                                time.Duration
	InputTokens, OutputTokens, CachedTokens, ThoughtsTokens int64
	Success                                                 bool
}

// RecordLLMCall counts one LLM call, its duration and its tokens.
func (r *Registry) RecordLLMCall(ctx context.Context, c LLMCall) {
	if r == nil {
		return
	}
	success := strconv.FormatBool(c.Success)
	vals := r.values(ctx, c.Provider, c.Model, c.Scope, success)
	r.llmDuration.WithLabelValues(vals...).Observe(c.Duration.Seconds())
	r.llmTotal.WithLabelValues(vals...).Inc()
	for _, t := range []struct {
		vec *prometheus.CounterVec
		n   int64
	}{{r.inputTokens, c.InputTokens}, {r.outputTokens, c.OutputTokens}, {r.cachedTokens, c.CachedTokens}, {r.thoughtsTokens, c.ThoughtsTokens}} {
		if t.n > 0 {
			t.vec.WithLabelValues(r.values(ctx, c.Provider, c.Model, c.Scope, success, tokenBucket(t.n))...).Add(float64(t.n))
		}
	}
}

func tokenBucket(n int64) string {
	switch {
	case n < 100:
		return "0-100"
	case n < 500:
		return "100-500"
	case n < 1000:
		return "500-1k"
	case n < 5000:
		return "1k-5k"
	case n < 10000:
		return "5k-10k"
	case n < 50000:
		return "10k-50k"
	}
	return "50k+"
}

// RecordRetainDocument counts one retained document by whether it has memory units.
func (r *Registry) RecordRetainDocument(ctx context.Context, bankID string, units int) {
	if r == nil {
		return
	}
	outcome := "facts"
	if units == 0 {
		outcome = "no_facts"
	}
	r.retainDocuments.WithLabelValues(r.bankValues(ctx, bankID, outcome)...).Inc()
}

// RecordRecallPhase records one phase of a recall. A diagnostic phase is a part of another one.
func (r *Registry) RecordRecallPhase(ctx context.Context, phase string, d time.Duration, diagnostic bool) {
	if r == nil || diagnostic && !r.o.DiagnosticPhases ||
		r.o.PhaseSampleEvery > 1 && rand.IntN(r.o.PhaseSampleEvery) != 0 {
		return
	}
	r.recallPhaseDuration.WithLabelValues(r.values(ctx, phase, strconv.FormatBool(diagnostic))...).Observe(d.Seconds())
}

// RecordValidatorPhase records one hook of the operation validator; phase is pre, post or other.
func (r *Registry) RecordValidatorPhase(ctx context.Context, operation, phase string, d time.Duration) {
	if r == nil {
		return
	}
	r.validatorDuration.WithLabelValues(r.values(ctx, operation, phase)...).Observe(d.Seconds())
}

// RecordConsolidationBatchFailure counts one failed LLM call of a consolidation batch.
func (r *Registry) RecordConsolidationBatchFailure(ctx context.Context, failureClass, errorType string) {
	if r == nil {
		return
	}
	r.batchFailures.WithLabelValues(r.values(ctx, failureClass, errorType)...).Inc()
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
