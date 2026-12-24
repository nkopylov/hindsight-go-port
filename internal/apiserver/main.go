// Package apiserver is the command hindsight-api, the Hindsight API server. Startup order: configuration, the bind
// probe, then (concurrently) the embedded Postgres and the embedding dimension, the schema, the
// pool with its session settings, the engine and finally the HTTP listener.
package apiserver

import (
	"cmp"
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
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbconn"
	"github.com/nkopylov/hindsight-go-port/internal/db/dburl"
	"github.com/nkopylov/hindsight-go-port/internal/db/pg0"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/decision"
	"github.com/nkopylov/hindsight-go-port/internal/dotenv"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
	"github.com/nkopylov/hindsight-go-port/internal/graphmaint"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/handlers"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/middleware"
	"github.com/nkopylov/hindsight-go-port/internal/jsonlog"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/embed"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kbstore"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/reranker"
	knowledge "github.com/nkopylov/hindsight-go-port/internal/knowledge/service"
	"github.com/nkopylov/hindsight-go-port/internal/llm/agentcli"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
	"github.com/nkopylov/hindsight-go-port/internal/maintenance"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels/refresh"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
	"github.com/nkopylov/hindsight-go-port/internal/rerank"
	storepg "github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
	"github.com/nkopylov/hindsight-go-port/internal/version"
	"github.com/nkopylov/hindsight-go-port/internal/webhooks"
	"github.com/nkopylov/hindsight-go-port/internal/worker"
)

const (
	portInUseGrace     = 5 * time.Second
	portInUseInterval  = 500 * time.Millisecond
	keepAliveTimeout   = 30 * time.Second
	shutdownTimeout    = 5 * time.Second
	envDatabaseURL     = "HINDSIGHT_API_DATABASE_URL"
	envModelInit       = "HINDSIGHT_API_MODEL_INIT_TIMEOUT"
	envClaimPortedOnly = "HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY"
	envSkipTypes       = "HINDSIGHT_GO_WORKER_SKIP_TYPES"
	envDeferJitter     = "HINDSIGHT_GO_WORKER_DEFER_JITTER"
	exitStartup        = 3
	exitPg0Lost        = 4
	pg0WatchInterval   = 2 * time.Second
)

// Main runs the command and exits.
func Main() {
	args := os.Args[1:]
	switch filepath.Base(os.Args[0]) { // the original's other commands, when they are links to this binary
	case "hindsight-local-mcp":
		args = append([]string{"local-mcp"}, args...)
	case "hindsight-worker":
		args = append([]string{"worker"}, args...)
	}
	os.Exit(start(args, os.Environ(), os.Stderr))
}

// start applies the .env of the working directory or above it, which wins over the environment, then runs args.
func start(args, environ []string, stderr io.Writer) int {
	if len(args) > 0 && (args[0] == "check-config" || args[0] == "check-switch") {
		return run(args, environ, stderr)
	}
	if len(args) > 0 && args[0] == "local-mcp" {
		args = args[1:]
		if _, ok := lookup(environ, envDatabaseURL); !ok {
			environ = append(environ, envDatabaseURL+"=pg0://hindsight-mcp")
		}
	}
	setLogger(environ, slog.LevelInfo, stderr)
	environ, err := loadDotenv(environ, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if environ, err = followAllProxy(environ); err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	return run(args, environ, stderr)
}

// followAllProxy makes ALL_PROXY the proxy of the schemes without one of their own: net/http does not read it.
func followAllProxy(environ []string) ([]string, error) {
	all := cmp.Or(lastValue(environ, "all_proxy"), lastValue(environ, "ALL_PROXY"))
	if all == "" {
		return environ, nil
	}
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY"} {
		if cmp.Or(lastValue(environ, k), lastValue(environ, strings.ToLower(k))) != "" {
			continue
		}
		if err := os.Setenv(k, all); err != nil {
			return nil, err
		}
		environ = append(environ[:len(environ):len(environ)], k+"="+all)
	}
	return environ, nil
}

func loadDotenv(environ []string, stderr io.Writer) ([]string, error) {
	environ, f, err := dotenv.Apply(".", environ)
	if err != nil || f == nil {
		return environ, err
	}
	for _, k := range f.Names { // libraries read some variables themselves
		if err := os.Setenv(k, lastValue(environ, k)); err != nil {
			return nil, err
		}
	}
	setLogger(environ, slog.LevelInfo, stderr)
	level := slog.LevelInfo
	if len(f.Overrides) > 0 || len(f.BadLines) > 0 {
		level = slog.LevelWarn
	}
	slog.Log(context.Background(), level, "Read "+f.String())
	return environ, nil
}

func warnIgnored(environ []string) {
	for _, w := range config.Ignored(environ) {
		slog.Warn(w)
	}
}

func loadConfig(environ []string) (*config.Config, error) { return config.Load(environ) }

func run(args, environ []string, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "worker" {
		return runWorker(args[1:], environ, os.Stdout, stderr)
	}
	if len(args) > 0 && args[0] == "check-config" {
		return runCheckConfig(args[1:], environ, os.Stdout, stderr)
	}
	if len(args) > 0 && args[0] == "check-switch" {
		return runCheckSwitch(args[1:], environ, os.Stdout, stderr)
	}
	started := clock.MonoNow()
	cfg, err := loadConfig(environ)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	allow, err := claimFilter(environ, &cfg.Static)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	uniform, err := deferJitter(environ)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	o, err := parseFlags(args, environ, cfg, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "hindsight-api: error: %v\n", err)
		return 2
	}
	setLogger(environ, slogLevel(o.logLevel), stderr)
	slog.Info(fmt.Sprintf("hindsight-go-port %s (Hindsight API %s)", version.Build, version.API))
	warnIgnored(environ)
	if err := waitForPort(o.host, o.port, portInUseGrace, portInUseInterval); err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: cannot bind %s:%d: %v\n", o.host, o.port, err)
		return 1
	}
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
	if o.daemon && lastValue(environ, envDaemonChild) != "1" {
		if err := daemonize(args, environ, &cfg.Static); err != nil {
			_, _ = fmt.Fprintf(stderr, "Error: --daemon: %v\n", err)
			return 1
		}
		return 0
	}
	_, stopDebug, err := startDebug(environ)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %s: %v\n", envDebugAddr, err)
		return 1
	}
	defer stopDebug()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	reg := metrics.NewWith(metrics.FromConfig(metrics.ServiceAPI, &cfg.Static))
	metrics.SetDefault(reg)
	getenv := func(name string) string { return lastValue(environ, name) }
	traced := tracing.Init(&cfg.Static, "hindsight-api", getenv, clk)
	defer tracing.Shutdown()
	eng, emb, ce, pg, err := startEngine(ctx, cfg, environ, auth, clk)
	if err != nil {
		slog.Error("Application startup failed", "error", err)
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return exitStartup
	}
	defer stopPg0(pg)
	defer eng.Close()
	defer measureEngine(ctx, eng, reg)()
	var pgLost <-chan struct{}
	if pg != nil {
		if pgLost, err = pg.Watch(ctx, pg0WatchInterval); err != nil {
			slog.Warn(fmt.Sprintf("Embedded PostgreSQL is not watched: %v", err))
		}
	}
	probeTrace := llmtrace.NewRecorder(&cfg.Static, func() *pool.Pool { return eng.Pool }, eng.Names, clk)
	defer agentcli.Shutdown()
	cfg.Routes.Log()
	eng.Decision.Log()
	providers.VerifyStartup(ctx, cfg, clk, probeTrace)

	srv, err := handlers.New(handlers.Deps{Engine: eng, Config: cfg, Metrics: reg, Started: started, Embeddings: emb, Reranker: ce,
		NewKnowledge: newKnowledge(eng, environ, emb), Plugins: set})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return exitStartup
	}
	h, err := srv.WithMCP(environ, srv.Handler())
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return exitStartup
	}
	if traced {
		h = middleware.Tracing(srv.SpanLabel, h)
	}
	if err := startPlugins(ctx, set, auth, eng, h); err != nil {
		slog.Error("Application startup failed", "error", err)
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return exitStartup
	}
	defer set.Stop(context.WithoutCancel(ctx))
	poller, pollDone, err := startWorker(ctx, eng, &cfg.Static, srv, allow, uniform)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return exitStartup
	}
	maint := maintenance.New(eng)
	maint.Archives = srv.Banks()
	maint.Start(ctx)
	if o.accessLog {
		h = accessLog(h)
	}
	if o.proxies != "" {
		h = middleware.ProxyHeaders(o.proxies, h)
	}
	httpSrv := &http.Server{Handler: dateHeader(clk, h), IdleTimeout: keepAliveTimeout}
	addr := net.JoinHostPort(o.host, strconv.Itoa(o.port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: cannot bind %s:%d: %v\n", o.host, o.port, err)
		return 1
	}
	serveErr := make(chan error, 1)
	go func() {
		if o.sslCertfile != "" || o.sslKeyfile != "" {
			serveErr <- httpSrv.ServeTLS(ln, o.sslCertfile, o.sslKeyfile)
			return
		}
		serveErr <- httpSrv.Serve(ln)
	}()
	scheme := "http"
	if o.sslCertfile != "" {
		scheme = "https"
	}
	slog.Info(fmt.Sprintf("Hindsight API running on %s://%s (Press CTRL+C to quit)", scheme, addr))

	code := 0
	select {
	case err := <-serveErr:
		slog.Error("server stopped", "error", err)
		return 1
	case <-ctx.Done():
	case <-pgLost:
		slog.Error(fmt.Sprintf("Embedded PostgreSQL (name: %s) is no longer running; shutting down", pg.Name))
		code = exitPg0Lost
		stop()
	}
	slog.Info("Shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := httpSrv.Shutdown(sctx); err != nil {
		_ = httpSrv.Close()
	}
	maint.Stop()
	if poller != nil {
		<-pollDone
		poller.Shutdown(time.Duration(cfg.Static.WorkerShutdownDrainSeconds * float64(time.Second)))
	}
	srv.Drain()
	return code
}

// claimFilter is the worker's claim filter: HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY=true narrows it
// to the ported task types, minus the operation types in HINDSIGHT_GO_WORKER_SKIP_TYPES. The worker then shares the queue with another one, so its id must be
// set explicitly: a shared hostname id would hand the other worker's rows back at startup.
func claimFilter(environ []string, st *config.StaticConfig) (*queue.Allow, error) {
	v := ""
	for _, kv := range environ {
		if k, val, ok := strings.Cut(kv, "="); ok && k == envClaimPortedOnly {
			v = val
		}
	}
	on := false
	if v != "" {
		var err error
		if on, err = strconv.ParseBool(v); err != nil {
			return nil, fmt.Errorf("%s=%q is not a boolean", envClaimPortedOnly, v)
		}
	}
	if !on {
		if len(skipTypes(environ)) > 0 {
			return nil, fmt.Errorf("%s needs %s=true", envSkipTypes, envClaimPortedOnly)
		}
		return nil, nil
	}
	if st.WorkerEnabled && (st.WorkerID == nil || *st.WorkerID == "") {
		return nil, fmt.Errorf("%s=true needs HINDSIGHT_API_WORKER_ID set to an id no other worker uses", envClaimPortedOnly)
	}
	a := worker.PortedOnly()
	for _, skip := range skipTypes(environ) {
		i := slices.Index(a.OperationTypes, skip)
		if i < 0 {
			return nil, fmt.Errorf("%s: %q is not an operation type of the ported-only claim (%s)", envSkipTypes, skip,
				strings.Join(worker.PortedOnly().OperationTypes, ", "))
		}
		a.OperationTypes = slices.Delete(a.OperationTypes, i, i+1)
	}
	return a, nil
}

func skipTypes(environ []string) []string {
	var out []string
	for _, kv := range environ {
		if k, val, ok := strings.Cut(kv, "="); ok && k == envSkipTypes {
			out = nil
			for _, t := range strings.Split(val, ",") {
				if t = strings.TrimSpace(t); t != "" {
					out = append(out, t)
				}
			}
		}
	}
	return out
}

// deferJitter is the worker's deferral jitter: HINDSIGHT_GO_WORKER_DEFER_JITTER=false fixes the
// U(0.5, 1.5) factor at 1 (exact profiles); unset or true keeps the random draw (nil).
func deferJitter(environ []string) (worker.Uniform, error) {
	v := ""
	for _, kv := range environ {
		if k, val, ok := strings.Cut(kv, "="); ok && k == envDeferJitter {
			v = val
		}
	}
	if v == "" {
		return nil, nil
	}
	on, err := strconv.ParseBool(v)
	if err != nil {
		return nil, fmt.Errorf("%s=%q is not a boolean", envDeferJitter, v)
	}
	if on {
		return nil, nil
	}
	return worker.NoJitter, nil
}

// startWorker starts the worker when HINDSIGHT_API_WORKER_ENABLED; it stops claiming when ctx is
// done, and pollDone closes then.
func startWorker(ctx context.Context, eng *engine.Engine, st *config.StaticConfig, srv *handlers.Server, allow *queue.Allow, uniform worker.Uniform) (*worker.Poller, chan struct{}, error) {
	if !st.WorkerEnabled || srv.RetainEntry() == nil {
		return nil, nil, nil
	}
	workerID, source := "", "HINDSIGHT_API_WORKER_ID"
	if st.WorkerID != nil && *st.WorkerID != "" {
		workerID = *st.WorkerID
	} else {
		host, err := os.Hostname()
		if err != nil {
			return nil, nil, err
		}
		workerID, source = host, "hostname (default)"
	}
	slog.Info(fmt.Sprintf("Worker id: %s (source: %s)", workerID, source))
	p, err := newPoller(eng, srv, workerID, allow, uniform)
	if err != nil {
		return nil, nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = p.Run(ctx)
	}()
	slog.Info(fmt.Sprintf("Worker poller started (worker_id=%s)", workerID))
	return p, done, nil
}

// newPoller is the worker of eng with the executor of srv's services; a non-nil allow narrows
// the claim.
// stressHook is set only by the hsstress build (cmd/hsstress, gate G4.8).
var stressHook func(x *worker.Executor, allow *queue.Allow) (*queue.Allow, func(context.Context, *worker.Task) error)

func newPoller(eng *engine.Engine, srv *handlers.Server, workerID string, allow *queue.Allow, uniform worker.Uniform) (*worker.Poller, error) {
	x := &worker.Executor{Engine: eng, Banks: srv.Banks(), Retain: srv.RetainEntry(), Transfer: srv.Transfer(),
		GraphMaint: &graphmaint.Job{Engine: eng, Store: storepg.New(eng.Names)},
		Webhooks:   webhooks.NewClient(webhooks.ParseAllowlist(eng.Config.Static.WebhookAllowedHosts), nil),
		Audit:      srv.Audit(), Parsers: srv.Parsers()}
	if svc := srv.Sessions(); svc != nil {
		x.SessionSync = svc.RunSync
	}
	allow = wireConsolidation(x, allow, srv.ConsolidationRunner)
	allow = wireRefresh(x, allow, srv.MentalModelRefresh)
	if svc := srv.Knowledge(); svc != nil {
		x.KnowledgeIngest = svc.RunTask
	}
	if srv.Knowledge() == nil || eng.Config.Static.KBEmbeddingsProvider == "local" {
		allow = without(allow, "knowledge_ingest")
	}
	exec := x.Execute
	if stressHook != nil {
		allow, exec = stressHook(x, allow)
	}
	p, err := worker.New(eng, workerID, exec)
	if err != nil {
		return nil, err
	}
	p.Uniform = uniform
	p.OnWallTimeout = x.OnWallTimeout
	if allow != nil {
		p.Allow = allow
		slog.Info("Worker claims only operation types " + strings.Join(allow.OperationTypes, ", "))
	}
	return p, nil
}

// newKnowledge makes the knowledge-bank service; it loads nothing and asks nothing before its first use.
func newKnowledge(eng *engine.Engine, environ []string, emb *embeddings.Client) func(*banks.Service, *operations.Service) *knowledge.Service {
	st := &eng.Config.Static
	return func(b *banks.Service, o *operations.Service) *knowledge.Service {
		d := knowledge.Deps{Engine: eng, Banks: b, Operations: o, Files: eng.Files, Media: knowledge.FileMedia(st),
			Store:    kbstore.New(eng.Pool, eng.Names, time.Duration(st.DBPoolSlowAcquireThresholdSeconds*float64(time.Second))),
			Embedder: func() (kb.Embedder, error) { return embed.New(st, environ, emb) }}
		if r := reranker.New(st); r != nil {
			d.Reranker = r
		}
		return knowledge.New(d)
	}
}

// wireConsolidation sets x's consolidation runner when the claim admits consolidation. A runner
// that cannot be built drops consolidation from a narrowed claim, so the other worker keeps it.
func wireConsolidation(x *worker.Executor, allow *queue.Allow, build func() (*consolidation.Runner, error)) *queue.Allow {
	if allow != nil && !slices.Contains(allow.OperationTypes, "consolidation") {
		return allow
	}
	r, err := build()
	if err == nil {
		x.Consolidation = r
		return allow
	}
	slog.Warn(fmt.Sprintf("Consolidation is not available on this worker: %v", err))
	return without(allow, "consolidation")
}

// wireRefresh is wireConsolidation for the mental-model refresher and refresh_mental_model.
func wireRefresh(x *worker.Executor, allow *queue.Allow, build func() (*refresh.Service, error)) *queue.Allow {
	if allow != nil && !slices.Contains(allow.OperationTypes, "refresh_mental_model") {
		return allow
	}
	svc, err := build()
	if err == nil {
		x.RefreshMentalModel = x.RefreshWith(svc)
		return allow
	}
	slog.Warn(fmt.Sprintf("Mental model refresh is not available on this worker: %v", err))
	return without(allow, "refresh_mental_model")
}

// without is a narrowed claim minus typ; an unfiltered one (nil) stays.
func without(allow *queue.Allow, typ string) *queue.Allow {
	if allow != nil {
		allow.OperationTypes = slices.DeleteFunc(slices.Clone(allow.OperationTypes), func(t string) bool { return t == typ })
	}
	return allow
}

// startEngine brings up the embedded Postgres, the embeddings client and the reranker concurrently
// under the model-init timeout, then the schema, the pool and the engine.
func startEngine(ctx context.Context, cfg *config.Config, environ []string, auth apikey.Authenticator, clk clock.Clock) (*engine.Engine, *embeddings.Client, *rerank.CrossEncoder, *pg0.Instance, error) {
	s := &cfg.Static
	dbconn.UseCommand(cfg.DatabasePasswordCommand)
	supabase, _ := auth.(*apikey.Supabase)
	if supabase != nil {
		if err := supabase.Start(ctx); err != nil {
			return nil, nil, nil, nil, err
		}
	}
	dm, err := decision.FromConfig(s)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	timeout := time.Duration(s.ModelInitTimeout * float64(time.Second))
	ictx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var (
		wg      sync.WaitGroup
		uri     string
		started *pg0.Instance
		emb     *embeddings.Client
		ce      *rerank.CrossEncoder
		pgErr   error
		dimErr  error
		ceErr   error
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		// Not under the init timeout: a start cut off halfway could leave a postmaster nobody stops.
		uri, started, pgErr = pg0.Resolve(ctx, s.DatabaseURL)
	}()
	go func() {
		defer wg.Done()
		emb, dimErr = embeddings.Open(ictx, s, environ)
	}()
	go func() {
		defer wg.Done()
		if ce, ceErr = rerank.ForRecall(s, cfg.Bank.EnableReranking, dm.Recall); ceErr == nil {
			ceErr = ce.Initialize(ictx)
		}
	}()
	wg.Wait()
	if err := errors.Join(pgErr, dimErr, ceErr, ictx.Err()); err != nil {
		stopPg0(started)
		if errors.Is(ictx.Err(), context.DeadlineExceeded) {
			return nil, nil, nil, nil, &startupError{msg: fmt.Sprintf("Model/connection initialization did not complete within %gs. "+
				"A model load (embeddings/cross-encoder) is likely blocked — e.g. an offline model download or an "+
				"unreachable embeddings/reranker provider. Increase %s if the first-time model download legitimately "+
				"needs more time.", s.ModelInitTimeout, envModelInit)}
		}
		return nil, nil, nil, nil, err
	}
	opts := schema.OptionsFromConfig(s, emb.Dimension())
	if opts.RunMigrations {
		if _, ok := auth.(*apikey.Plugin); !ok { // startPlugins asks a plugin, which first has to start
			for _, t := range auth.Tenants() {
				if !slices.Contains(opts.Schemas, t.Schema) {
					opts.Schemas = append(opts.Schemas, t.Schema)
				}
			}
		}
		if supabase != nil {
			var err error
			if opts.Schemas, err = userSchemas(ctx, supabase, schema.URL(s, uri), opts.Schemas); err != nil {
				stopPg0(started)
				return nil, nil, nil, nil, err
			}
		}
	}
	actions, err := schema.Startup(ctx, schema.URL(s, uri), opts)
	if err != nil {
		stopPg0(started)
		return nil, nil, nil, nil, err
	}
	slog.Info(fmt.Sprintf("Schema startup: %v (dimension %d, %s)", actions, emb.Dimension(), emb.ModelID()))
	p, err := pool.Open(ctx, pool.OptionsFromConfig(s, uri, emb.ModelID()))
	if err != nil {
		stopPg0(started)
		return nil, nil, nil, nil, err
	}
	var replica *pool.Pool
	if u := s.ReadDatabaseURL; u != nil && *u != "" {
		slog.Info(fmt.Sprintf("Opening read backend against %s for recall queries", dburl.Mask(*u)))
		if replica, err = pool.Open(ctx, pool.ReadOptionsFromConfig(s, *u, emb.ModelID())); err != nil {
			p.Close()
			stopPg0(started)
			return nil, nil, nil, nil, fmt.Errorf("read replica (HINDSIGHT_API_READ_DATABASE_URL): %w", err)
		}
	}
	if supabase != nil {
		supabase.Follow(func(ctx context.Context) ([]string, error) {
			c, err := p.Acquire(ctx)
			if err != nil {
				return nil, err
			}
			defer c.Release()
			return supabase.Schemas(ctx, c)
		})
	}
	eng := engine.New(cfg, p, auth, clk)
	if replica != nil {
		eng.ReadPool = replica
	}
	eng.Decision = dm
	eng.Provision = func(ctx context.Context, name string) error {
		o := opts
		o.Schemas, o.RunMigrations = []string{name}, true
		_, err := schema.Startup(ctx, schema.URL(s, uri), o)
		return err
	}
	return eng, emb, ce, started, nil
}

func userSchemas(ctx context.Context, s *apikey.Supabase, url string, names []string) ([]string, error) {
	conn, err := dbconn.Connect(ctx, url)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	return s.Schemas(ctx, conn, names...)
}

type startupError struct{ msg string }

func (e *startupError) Error() string { return e.msg }

func stopPg0(in *pg0.Instance) {
	if in == nil {
		return
	}
	if err := in.Stop(context.Background()); err != nil {
		slog.Error(fmt.Sprintf("Error stopping pg0: %v", err))
		return
	}
	slog.Info("pg0 stopped.")
}

// dateHeader stamps responses with the harness clock; with the real clock net/http does it.
func dateHeader(c clock.Clock, next http.Handler) http.Handler {
	if _, ok := c.(clock.Real); ok {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", c.Now().UTC().Format(http.TimeFormat))
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		slog.Info(fmt.Sprintf("%s - \"%s %s %s\" %d", r.RemoteAddr, r.Method, r.RequestURI, r.Proto, rec.status))
	})
}

// setLogger logs text to stderr, or JSON lines to stdout under HINDSIGHT_API_LOG_FORMAT=json. It reads the
// environment itself: the first lines come before the configuration is loaded.
func setLogger(environ []string, level slog.Level, stderr io.Writer) {
	var h slog.Handler = slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level})
	if strings.ToLower(lastValue(environ, "HINDSIGHT_API_LOG_FORMAT")) == "json" {
		var fields []string
		for f := range strings.SplitSeq(lastValue(environ, "HINDSIGHT_API_LOG_JSON_FIELDS"), ",") {
			if f = strings.TrimSpace(f); f != "" {
				fields = append(fields, f)
			}
		}
		h = jsonlog.New(os.Stdout, level, fields)
	}
	slog.SetDefault(slog.New(h))
}

func slogLevel(level string) slog.Level {
	switch level {
	case "critical":
		return slog.LevelError + 4
	case "error":
		return slog.LevelError
	case "warning":
		return slog.LevelWarn
	case "debug", "trace":
		return slog.LevelDebug
	}
	return slog.LevelInfo
}
