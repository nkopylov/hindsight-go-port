package apiserver

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/pg0"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/handlers"
	"github.com/nkopylov/hindsight-go-port/internal/llm/agentcli"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
	"github.com/nkopylov/hindsight-go-port/internal/maintenance"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
	"github.com/nkopylov/hindsight-go-port/internal/version"
)

const (
	workerHardExit       = 120 * time.Second
	workerHTTPStopWait   = 5 * time.Second
	workerEngineClose    = 60 * time.Second
	workerCloseGrace     = 5 * time.Second
	workerDefaultHTTPHst = "0.0.0.0"
)

type workerOptions struct {
	workerID       string
	pollIntervalMs int
	httpHost       string
	httpPort       int
}

// parseWorkerFlags reads the worker command line over the configured defaults. --max-retries and
// --log-level are accepted and ignored with a message naming the variable to set instead.
func parseWorkerFlags(args []string, s *config.StaticConfig, stderr io.Writer) (workerOptions, error) {
	o := workerOptions{pollIntervalMs: s.WorkerPollIntervalMs, httpHost: workerDefaultHTTPHst, httpPort: s.WorkerHTTPPort}
	if s.WorkerID != nil {
		o.workerID = *s.WorkerID
	}
	fs := flag.NewFlagSet("hindsight-api worker", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.workerID, "worker-id", o.workerID, "Worker identifier (default: hostname, env: HINDSIGHT_API_WORKER_ID)")
	fs.IntVar(&o.pollIntervalMs, "poll-interval", o.pollIntervalMs, "Poll interval in milliseconds (env: HINDSIGHT_API_WORKER_POLL_INTERVAL_MS)")
	fs.IntVar(&o.httpPort, "http-port", o.httpPort, "HTTP port for metrics/health endpoints (env: HINDSIGHT_API_WORKER_HTTP_PORT)")
	fs.StringVar(&o.httpHost, "http-host", o.httpHost, "HTTP host to bind")
	type retired struct{ flag, env, value string }
	var seen []*retired
	for _, r := range []*retired{{"--max-retries", "HINDSIGHT_API_WORKER_MAX_RETRIES", ""}, {"--log-level", "HINDSIGHT_API_LOG_LEVEL", ""}} {
		fs.Func(strings.TrimPrefix(r.flag, "--"), "Ignored: set "+r.env+" instead", func(v string) error {
			r.value = v
			seen = append(seen, r)
			return nil
		})
	}
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if fs.NArg() > 0 {
		return o, fmt.Errorf("unrecognized arguments: %s", strings.Join(fs.Args(), " "))
	}
	for _, name := range []string{"--max-retries", "--log-level"} {
		for _, r := range seen {
			if r.flag == name {
				_, _ = fmt.Fprintf(stderr, "%s %s is ignored: set %s instead.\n", r.flag, r.value, r.env)
				break
			}
		}
	}
	return o, nil
}

// workerState is what the worker's HTTP app reads from the poller.
type workerState interface {
	IsShutdown() bool
	SecondsSinceLastPoll() (float64, bool)
}

// workerApp serves the worker's health, liveness, metrics and info routes; every route is GET
// only, and the bodies of 404 and 405 are the ones FastAPI gives.
type workerApp struct {
	workerID string
	state    workerState
	started  time.Time
	health   func(ctx context.Context) *pyjson.OrderedMap
	metrics  http.Handler
}

func (a *workerApp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var h func(http.ResponseWriter, *http.Request)
	switch r.URL.Path {
	case "/health", "/health/ready":
		h = a.readiness
	case "/health/live":
		h = a.liveness
	case "/metrics":
		h = a.metrics.ServeHTTP
	case "/":
		h = a.info
	default:
		errmap.WriteJSON(w, http.StatusNotFound, detail("Not Found"))
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		errmap.WriteJSON(w, http.StatusMethodNotAllowed, detail("Method Not Allowed"))
		return
	}
	h(w, r)
}

func detail(msg string) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("detail", msg)
	return m
}

func (a *workerApp) readiness(w http.ResponseWriter, r *http.Request) {
	h := a.health(r.Context())
	h.Set("worker_id", a.workerID)
	h.Set("is_shutdown", a.state.IsShutdown())
	status := http.StatusServiceUnavailable
	if v, _ := h.Get("status"); v == "healthy" {
		status = http.StatusOK
	}
	errmap.WriteJSON(w, status, h)
}

func (a *workerApp) liveness(w http.ResponseWriter, _ *http.Request) {
	up := clock.Since(a.started).Seconds()
	if rounded, err := pyfmt.RoundDigits(up, 1); err == nil {
		up = rounded
	}
	m := pyjson.NewOrderedMap()
	m.Set("status", "alive")
	m.Set("version", version.API)
	m.Set("uptime_seconds", up)
	m.Set("worker_id", a.workerID)
	m.Set("is_shutdown", a.state.IsShutdown())
	if age, ok := a.state.SecondsSinceLastPoll(); ok {
		m.Set("seconds_since_last_poll", age)
	} else {
		m.Set("seconds_since_last_poll", nil)
	}
	errmap.WriteJSON(w, http.StatusOK, m)
}

func (a *workerApp) info(w http.ResponseWriter, _ *http.Request) {
	m := pyjson.NewOrderedMap()
	m.Set("service", "hindsight-worker")
	m.Set("worker_id", a.workerID)
	m.Set("is_shutdown", a.state.IsShutdown())
	errmap.WriteJSON(w, http.StatusOK, m)
}

// signalWatch is the two-stage shutdown: the first SIGINT/SIGTERM closes requested and arms an
// exit after hardLimit; the second runs force and exits 1.
type signalWatch struct {
	requested chan struct{}
	done      chan struct{}
	mu        sync.Mutex
	backstop  *time.Timer
}

func exitNow(code int) {
	agentcli.Kill()
	os.Exit(code)
}

func watchSignals(sigs <-chan os.Signal, stdout io.Writer, hardLimit time.Duration, exit func(int), force func()) *signalWatch {
	s := &signalWatch{requested: make(chan struct{}), done: make(chan struct{})}
	go func() {
		first := true
		for {
			select {
			case <-s.done:
				return
			case <-sigs:
			}
			if !first {
				_, _ = fmt.Fprintln(stdout, "\nReceived second signal, forcing immediate exit...")
				force()
				exit(1)
				return
			}
			first = false
			_, _ = fmt.Fprintln(stdout, "\nReceived shutdown signal, initiating graceful shutdown...")
			_, _ = fmt.Fprintln(stdout, "(Press Ctrl+C again to force immediate exit)")
			s.mu.Lock()
			s.backstop = time.AfterFunc(hardLimit, func() {
				slog.Error(fmt.Sprintf("Worker shutdown still running %.0fs after the signal; exiting", hardLimit.Seconds()))
				exit(1)
			})
			s.mu.Unlock()
			close(s.requested)
		}
	}()
	return s
}

// stop ends the watch and disarms the backstop.
func (s *signalWatch) stop() {
	select {
	case <-s.done:
	default:
		close(s.done)
	}
	s.mu.Lock()
	if s.backstop != nil {
		s.backstop.Stop()
	}
	s.mu.Unlock()
}

// closeWithin runs closeFn and gives up after timeout plus grace; it reports whether closeFn
// finished within timeout. closeFn cannot be cancelled, so the grace only decides the warning text.
func closeWithin(closeFn func(), timeout, grace time.Duration) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		closeFn()
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
	}
	suffix := fmt.Sprintf(" or stop within %.0fs of being cancelled", grace.Seconds())
	select {
	case <-done:
		suffix = ""
	case <-time.After(grace):
	}
	slog.Warn(fmt.Sprintf("Engine close did not finish within %.0fs%s; exiting without it", timeout.Seconds(), suffix))
	return false
}

// runWorker is `hindsight-api worker`: the poller with its own small HTTP server, no API routes
// and no migrations, and the recovery cap from HINDSIGHT_API_WORKER_MAX_RETRIES.
func runWorker(args, environ []string, stdout, stderr io.Writer) int {
	started := clock.MonoNow()
	cfg, err := loadConfig(environ)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	o, err := parseWorkerFlags(args, &cfg.Static, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "hindsight-api worker: error: %v\n", err)
		return 2
	}
	setLogger(environ, slogLevel(cfg.Static.LogLevel), stderr)
	warnIgnored(environ)
	filterCfg := cfg.Static
	filterCfg.WorkerEnabled = true
	filterCfg.WorkerID = &o.workerID
	allow, err := claimFilter(environ, &filterCfg)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	uniform, err := deferJitter(environ)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	workerID, source := o.workerID, "HINDSIGHT_API_WORKER_ID/--worker-id"
	if workerID == "" {
		if workerID, err = os.Hostname(); err != nil {
			_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		source = "hostname (default)"
	}
	slog.Info(fmt.Sprintf("Worker id: %s (source: %s)", workerID, source))
	printWorkerBanner(stdout, &cfg.Static, workerID, o)

	auth, set, err := loadPlugins(environ, cfg)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	clk, err := clock.FromEnv()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	_, err = filestore.Check(&cfg.Static, environ)
	if err := errors.Join(append(checkModels(cfg, allow), err)...); err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return exitStartup
	}

	var (
		pgMu sync.Mutex
		pg   *pg0.Instance
	)
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigs)
	watch := watchSignals(sigs, stdout, workerHardExit, exitNow, func() {
		pgMu.Lock()
		defer pgMu.Unlock()
		stopPg0(pg)
	})
	defer watch.stop()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-watch.requested:
			cancel()
		case <-ctx.Done():
		}
	}()

	cfg.Static.RunMigrationsOnStartup = false
	reg := metrics.NewWith(metrics.FromConfig(metrics.ServiceWorker, &cfg.Static))
	getenv := func(name string) string { return lastValue(environ, name) }
	tracing.Init(&cfg.Static, "hindsight-worker", getenv, clk)
	defer tracing.Shutdown()
	eng, emb, ce, started0, err := startEngine(ctx, cfg, environ, auth, clk)
	if err != nil {
		slog.Error("Worker startup failed", "error", err)
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return exitStartup
	}
	pgMu.Lock()
	pg = started0
	pgMu.Unlock()
	defer func() {
		pgMu.Lock()
		defer pgMu.Unlock()
		stopPg0(pg)
		pg = nil
	}()
	engClosed := false
	defer func() {
		if !engClosed {
			closeWithin(eng.Close, workerEngineClose, workerCloseGrace)
		}
	}()
	defer measureEngine(ctx, eng, reg)()
	probeTrace := llmtrace.NewRecorder(&cfg.Static, func() *pool.Pool { return eng.Pool }, eng.Names, clk)
	defer agentcli.Shutdown()
	cfg.Routes.Log()
	eng.Decision.Log()
	providers.VerifyStartup(ctx, cfg, clk, probeTrace)
	metrics.SetDefault(reg) // after the check call, which the original's worker does not count
	_, _ = fmt.Fprintf(stdout, "Database connected: %s\n", cfg.Static.DatabaseURL)
	if apikey.PerUser(auth) {
		_, _ = fmt.Fprintln(stdout, "Tenant extension loaded - schemas will be discovered dynamically on each poll")
	} else {
		_, _ = fmt.Fprintf(stdout, "No tenant extension configured, using schema: %s\n", cfg.Static.DatabaseSchema)
	}

	srv, err := handlers.New(handlers.Deps{Engine: eng, Config: cfg, Metrics: reg, Started: started, Embeddings: emb, Reranker: ce,
		NewKnowledge: newKnowledge(eng, environ, emb), Plugins: set})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return exitStartup
	}
	if err := startPlugins(ctx, set, auth, eng, srv.Handler()); err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return exitStartup
	}
	defer set.Stop(context.WithoutCancel(ctx))
	poller, err := newPoller(eng, srv, workerID, allow, uniform)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return exitStartup
	}
	poller.PollInterval = time.Duration(o.pollIntervalMs) * time.Millisecond
	poller.SetMaxRetries(cfg.Static.WorkerMaxRetries)
	maint := maintenance.New(eng)
	maint.Archives = srv.Banks()
	maint.Start(ctx)

	app := &workerApp{workerID: workerID, state: poller, started: started, health: eng.HealthCheck, metrics: reg}
	addr := net.JoinHostPort(o.httpHost, strconv.Itoa(o.httpPort))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: cannot bind %s: %v\n", addr, err)
		return 1
	}
	httpSrv := &http.Server{Handler: dateHeader(clk, app), IdleTimeout: keepAliveTimeout}
	httpDone := make(chan struct{})
	go func() {
		defer close(httpDone)
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("worker HTTP server stopped", "error", err)
		}
	}()
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		_ = poller.Run(ctx)
	}()
	slog.Info(fmt.Sprintf("Worker poller started (worker_id=%s)", workerID))
	_, _ = fmt.Fprintf(stdout, "Worker started. Metrics available at http://%s:%d/metrics\n", o.httpHost, o.httpPort)

	<-ctx.Done()
	_, _ = fmt.Fprintln(stdout, "Shutting down HTTP server...")
	go func() {
		sctx, scancel := context.WithTimeout(context.Background(), workerHTTPStopWait)
		defer scancel()
		if err := httpSrv.Shutdown(sctx); err != nil {
			_ = httpSrv.Close()
		}
	}()
	_, _ = fmt.Fprintln(stdout, "Waiting for poller to finish...")
	<-pollDone
	poller.Shutdown(time.Duration(cfg.Static.WorkerShutdownDrainSeconds * float64(time.Second)))
	select {
	case <-httpDone:
	case <-time.After(workerHTTPStopWait):
		_ = httpSrv.Close()
	}
	maint.Stop()
	srv.Drain()
	engClosed = true
	closeWithin(eng.Close, workerEngineClose, workerCloseGrace)
	tracing.Shutdown()
	_, _ = fmt.Fprintln(stdout, "Worker shutdown complete")
	return 0
}

func printWorkerBanner(w io.Writer, s *config.StaticConfig, workerID string, o workerOptions) {
	_, _ = fmt.Fprintf(w, "Starting Hindsight Worker: %s\n", workerID)
	_, _ = fmt.Fprintf(w, "  Poll interval: %dms\n", o.pollIntervalMs)
	_, _ = fmt.Fprintf(w, "  Max retries: %d\n", s.WorkerMaxRetries)
	_, _ = fmt.Fprintf(w, "  Max slots: %d\n", s.WorkerMaxSlots)
	var parts []string
	reserved := 0
	for _, t := range config.WorkerSlotTypes() {
		if n, ok := s.WorkerSlotReservations[t]; ok {
			parts = append(parts, fmt.Sprintf("%s=%d", t, n))
			reserved += n
		}
	}
	reservations := "none"
	if len(parts) > 0 {
		reservations = strings.Join(parts, ", ")
	}
	_, _ = fmt.Fprintf(w, "  Slot reservations: %s\n", reservations)
	_, _ = fmt.Fprintf(w, "  Shared pool: %d\n", max(0, s.WorkerMaxSlots-reserved))
	if s.OperationRetentionDays == 0 {
		_, _ = fmt.Fprintln(w, "  Operation retention: disabled (terminal rows and payloads are kept)")
	} else {
		_, _ = fmt.Fprintf(w, "  Operation retention: %d days (terminal rows, payloads, and metadata)\n", s.OperationRetentionDays)
		_, _ = fmt.Fprintf(w, "  Operation cleanup batch: %d rows/schema/cycle\n", s.OperationCleanupBatchSize)
	}
	_, _ = fmt.Fprintf(w, "  HTTP server: %s:%d\n", o.httpHost, o.httpPort)
	_, _ = fmt.Fprintln(w)
}
