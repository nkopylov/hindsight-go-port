// Package handlers are the route handlers of the API and the assembly of the HTTP stack around
// them: router, documentation routes, middleware.
package handlers

import (
	"context"
	"errors"
	"fmt"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/audit"
	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/docs"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/middleware"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/router"
	knowledge "github.com/nkopylov/hindsight-go-port/internal/knowledge/service"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels/refresh"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/parsers"
	"github.com/nkopylov/hindsight-go-port/internal/plugins"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/rerank"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// Deps is what the handlers need.
type Deps struct {
	Engine  *engine.Engine
	Config  *config.Config
	Metrics *metrics.Registry
	// Started is the process start on the monotonic clock (clock.MonoNow), for the uptime.
	Started time.Time
	// BankBefore runs on every API route with a bank_id path parameter before anything is read:
	// bank alias resolution, and on memory-bank routes the knowledge-bank refusal. Nil uses the
	// bank service's when the engine has a pool.
	BankBefore func(r *http.Request, params map[string]string, memoryBankRoute bool) error
	// Embeddings is the process's initialized client; nil builds one from the config.
	Embeddings *embeddings.Client
	// Reranker is the process's initialized reranker; nil builds one from the config.
	Reranker *rerank.CrossEncoder
	// NewKnowledge makes the knowledge-bank service over the server's banks and operations; without it their
	// routes answer as with HINDSIGHT_API_ENABLE_KB=false.
	NewKnowledge func(*banks.Service, *operations.Service) *knowledge.Service
	// Plugins add routes and MCP tools; nil without any.
	Plugins *plugins.Set
}

// Server is the router with every implemented route registered.
type Server struct {
	rt    *router.Router
	d     Deps
	banks *banks.Service
	ops   *operations.Service
	audit *audit.Logger
	// drains run on Drain, before the pool closes.
	drains  []func()
	trace   *llmtrace.Recorder
	retain  *retainer
	parsers *parsers.Registry
	// reranker, recallSvc, reflectSvc and refresh are built on first use.
	reranker   *rerank.CrossEncoder
	recallSvc  *pipeline.Service
	reflectSvc *reflect.Service
	refresh    *refresh.Service
	knowledge  *knowledge.Service
}

// New builds the router for the configured base path and registers the routes.
func New(d Deps) (*Server, error) {
	base := d.Config.Static.BasePath
	rt, err := router.New(httpapi.Routes, base)
	if err != nil {
		return nil, err
	}
	if err := docs.Register(rt, base); err != nil {
		return nil, err
	}
	s := &Server{rt: rt, d: d}
	if d.Engine != nil && d.Engine.Pool != nil {
		s.banks = banks.New(d.Engine)
		s.ops = operations.New(d.Engine, s.banks)
		s.audit = audit.NewLogger(d.Engine)
		if s.d.BankBefore == nil {
			s.d.BankBefore = s.bankBefore
		}
	}
	if d.NewKnowledge != nil {
		s.knowledge = d.NewKnowledge(s.banks, s.ops)
	}
	for _, reg := range []func() error{s.registerMonitoring, s.registerGone, s.registerBanks, s.registerAliases, s.registerBankConfig, s.registerFlagOff, s.registerOperations} {
		if err := reg(); err != nil {
			return nil, err
		}
	}
	for _, reg := range registrars {
		if err := reg(s); err != nil {
			return nil, err
		}
	}
	if d.Plugins != nil && d.Plugins.HTTP != nil {
		rt.Fallback = pluginRoutes(d.Plugins.HTTP)
	}
	return s, nil
}

// registrars are route groups that add themselves from their own file's init, so parallel route
// work does not edit New.
var registrars []func(*Server) error

// Knowledge is the server's knowledge-bank service, or nil.
func (s *Server) Knowledge() *knowledge.Service { return s.knowledge }

// Handler is the full HTTP stack: middleware around the router.
func (s *Server) Handler() http.Handler {
	return withRequestContext(s.d.Config.Static.ExtensionPassthroughHeaders, middleware.Stack(s.rt, s.d.Config.Static.GzipMinSize, s.d.Metrics, withCaller(s.d.Engine)))
}

// SpanLabel is the template of the route a request hits, for its span.
func (s *Server) SpanLabel(r *http.Request) string { return s.rt.SpanLabel(r) }

// Drain waits (bounded) for the audit log writes still running; call before the pool closes.
func (s *Server) Drain() {
	for _, d := range s.drains {
		d()
	}
	if s.audit != nil {
		s.audit.Drain()
	}
}

// Handle registers h for the route declared with method and path; binding (and BankBefore on
// bank routes) runs first.
func (s *Server) Handle(method, path string, h func(http.ResponseWriter, *http.Request, *binding.Bound)) error {
	return s.handleWith(method, path, nil, h)
}

// memoryBankPath prefixes every route the knowledge-bank refusal applies to.
const memoryBankPath = "/v1/default/banks/{bank_id}"

// handleWith is Handle with a hook run on each of the route's dependencies.
func (s *Server) handleWith(method, path string, dep binding.Hook, h func(http.ResponseWriter, *http.Request, *binding.Bound)) error {
	return s.handleOptions(method, path, binding.Options{Dependency: dep}, h)
}

func (s *Server) handleOptions(method, path string, opts binding.Options, h func(http.ResponseWriter, *http.Request, *binding.Bound)) error {
	idx := -1
	for i := range httpapi.Routes {
		r := &httpapi.Routes[i]
		if r.Path == path && slices.Contains(r.Methods, method) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("no route %s %s", method, path)
	}
	rt := &httpapi.Routes[idx]
	if before := s.d.BankBefore; before != nil && rt.Kind == "UnknownParamsRoute" && slices.Contains(rt.PathParams, "bank_id") {
		memoryBank := strings.HasPrefix(rt.Path, memoryBankPath)
		opts.Before = func(r *http.Request, params map[string]string) error { return before(r, params, memoryBank) }
	}
	if op := rt.Precheck; op != "" {
		before := opts.Before
		opts.Before = func(r *http.Request, params map[string]string) error {
			if before != nil {
				if err := before(r, params); err != nil {
					return err
				}
			}
			if op == string(plugin.PrecheckDryRunExtract) && !s.d.Config.Static.EnableDryRunExtract {
				return nil // the route answers 404
			}
			return httpError(s.d.Engine.Precheck(r.Context(), RequestContext(r), params["bank_id"], plugin.PrecheckOperation(op), r.ContentLength))
		}
	}
	bh, err := binding.Handle(idx, opts, s.withAudit(method, path, h))
	if err != nil {
		return err
	}
	return s.rt.Handle(method, path, bh)
}

// httpError is a refusal as the answer it gets where no route is there to write it.
func httpError(err error) error {
	var ov *engine.ErrValidation
	var ae *apikey.AuthenticationError
	switch {
	case errors.As(err, &ov):
		return errmap.New(ov.Status, ov.Reason)
	case errors.As(err, &ae):
		return errmap.New(http.StatusUnauthorized, ae.Error())
	}
	return err
}

type rcHolder struct {
	rc      *engine.RequestContext
	headers map[string]string
}

type rcKey struct{}

func withRequestContext(headers []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), rcKey{}, &rcHolder{headers: apikey.PassHeaders(r.Header, headers)})))
	})
}

// withCaller binds an authenticated caller's schema to the request, for the audit log, traces and metrics around the
// handler. A refused caller goes on: the handler answers 401 when it is its turn.
func withCaller(e *engine.Engine) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ctx, _, err := e.Scoped(r.Context(), RequestContext(r), "", engine.NoBank); err == nil {
				r = middleware.WithCaller(ctx, r)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequestContext is the request's caller, made once per request from its Authorization header.
func RequestContext(r *http.Request) *engine.RequestContext {
	h, _ := r.Context().Value(rcKey{}).(*rcHolder)
	if h != nil && h.rc != nil {
		return h.rc
	}
	rc := &engine.RequestContext{}
	if k, ok := middleware.APIKey(r.Context()); ok {
		rc.APIKey = &k
	}
	if h != nil {
		rc.Headers = h.headers
		h.rc = rc
	}
	return rc
}

// WriteError answers an engine error the way every route does: invalid input 400, a refused
// operation its own status, failed authentication 401, an HTTP error as is, anything else
// through the catch-all (where names the route for the log).
func WriteError(w http.ResponseWriter, err error, where string) {
	var ve *engine.ErrValue
	var ov *engine.ErrValidation
	var ae *apikey.AuthenticationError
	var he *errmap.HTTPError
	switch {
	case errors.As(err, &ve):
		errmap.Write(w, errmap.New(http.StatusBadRequest, ve.Msg))
	case errors.As(err, &ov):
		errmap.Write(w, errmap.New(ov.Status, ov.Reason))
	case errors.As(err, &ae):
		errmap.Write(w, errmap.New(http.StatusUnauthorized, ae.Error()))
	case errors.As(err, &he):
		errmap.Write(w, he)
	default:
		errmap.Write(w, errmap.Internal(err, where))
	}
}

// writeModel answers 200 with a response model.
func writeModel(w http.ResponseWriter, v apiresp.Appender) { writeModelStatus(w, http.StatusOK, v) }

func writeModelStatus(w http.ResponseWriter, status int, v apiresp.Appender) {
	b, err := apiresp.Marshal(v)
	if err != nil {
		errmap.WriteEscaped(w, err)
		return
	}
	errmap.WriteBody(w, status, "application/json", b)
}
