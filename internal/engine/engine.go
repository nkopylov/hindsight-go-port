// Package engine is the memory service behind the HTTP API. Every public operation starts with
// Authenticate, so a request is refused (401) only after routing and body validation and before
// any bank lookup, the order the reference answers in.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/configresolver"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/decision"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// Engine holds the process-wide state the operations share.
type Engine struct {
	Config   *config.Config
	Pool     *pool.Pool
	ReadPool *pool.Pool // where recall reads: the replica, or Pool without one
	Names    fq.Names
	Resolver *configresolver.Resolver
	Clock    clock.Clock
	Files    filestore.Store
	// Defense screens what a retain stores in place of the built-in detector; nil without a plugin.
	Defense plugin.MemoryDefense
	// Validator is asked before callers' operations and told after them; nil without a plugin.
	Validator plugin.OperationValidator
	HookTimer HookTimer
	Decision  decision.Models
	// DefaultBankTemplate applies the server's default bank template to a bank this process has
	// just created; nil when nothing installed it.
	DefaultBankTemplate func(ctx context.Context, rc *RequestContext, bankID string)

	// Provision creates or migrates the schema of a tenant before its first request; nil when the start did.
	Provision func(ctx context.Context, schema string) error

	auth  apikey.Authenticator
	mu    sync.Mutex
	ready map[string]*tenantSchema
}

// tenantSchema is one tenant's schema: requests for it wait while the first one provisions it.
type tenantSchema struct {
	mu   sync.Mutex
	done bool
}

// New returns the engine over an open pool; the schema is already verified.
func New(cfg *config.Config, p *pool.Pool, auth apikey.Authenticator, clk clock.Clock) *Engine {
	names := fq.Names{Configured: cfg.Static.DatabaseSchema}
	return &Engine{
		Config:   cfg,
		Pool:     p,
		ReadPool: p,
		Names:    names,
		Resolver: configresolver.New(cfg, p, names),
		Clock:    clk,
		Files:    filestore.Open(&cfg.Static, p, names),
		auth:     auth,
	}
}

// Close releases the pools.
func (e *Engine) Close() {
	if e.ReadPool != nil && e.ReadPool != e.Pool {
		e.ReadPool.Close()
	}
	if e.Pool != nil {
		e.Pool.Close()
	}
}

// RequestContext is the caller of one request, shared by every engine call the request makes.
type RequestContext struct {
	// APIKey is nil when the request sent no Authorization header.
	APIKey *string
	// Internal marks work the engine runs for itself (worker tasks): no authentication.
	Internal bool
	// MCPAuthenticated marks an MCP request the transport already authenticated.
	MCPAuthenticated bool
	// MCP marks a request to the MCP endpoint. Headers are those a sign-in plugin may see.
	MCP     bool
	Headers map[string]string

	caller *apikey.Caller
}

// Authenticate checks the caller and returns ctx with its tenant schema. It refuses a key limited to some tags, so that
// an operation which does not look at tags is closed to it: use Scoped where it does.
func (e *Engine) Authenticate(ctx context.Context, rc *RequestContext) (context.Context, error) {
	return e.BankWide(ctx, rc, "do this", "", NoBank)
}

// authenticate caches the caller on rc, so the authenticator runs once per request.
func (e *Engine) authenticate(ctx context.Context, rc *RequestContext) (context.Context, error) {
	if rc == nil {
		return ctx, &apikey.AuthenticationError{Reason: "RequestContext is required"}
	}
	if rc.Internal || rc.MCPAuthenticated {
		return ctx, nil
	}
	if rc.caller == nil {
		c, err := e.identify(ctx, rc)
		if err == nil {
			err = e.provision(ctx, c.Schema)
		}
		if err != nil {
			return ctx, err
		}
		rc.caller = &c
	}
	return apikey.WithCaller(fq.WithSchema(ctx, rc.caller.Schema), *rc.caller), nil
}

func (e *Engine) identify(ctx context.Context, rc *RequestContext) (apikey.Caller, error) {
	if p, ok := e.auth.(*apikey.Plugin); ok {
		return p.AuthenticateRequest(ctx, apikey.Request{APIKey: rc.APIKey, Headers: rc.Headers, MCP: rc.MCP})
	}
	return e.auth.Authenticate(ctx, rc.APIKey)
}

// Tenants are the schemas whose background work this deployment does.
func (e *Engine) Tenants() []apikey.Tenant { return e.auth.Tenants() }

func (e *Engine) provision(ctx context.Context, schema string) error {
	if e.Provision == nil || schema == e.Names.Configured {
		return nil
	}
	e.mu.Lock()
	if e.ready == nil {
		e.ready = map[string]*tenantSchema{}
	}
	t := e.ready[schema]
	if t == nil {
		t = &tenantSchema{}
		e.ready[schema] = t
	}
	e.mu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done {
		return nil
	}
	if err := e.Provision(context.WithoutCancel(ctx), schema); err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Schema initialization failed for %s: %v", schema, err))
		return &apikey.AuthenticationError{Reason: "Failed to initialize tenant: " + err.Error()}
	}
	t.done = true
	return nil
}

// ErrValidation is an operation refused before any work: the API answers Status with Reason.
type ErrValidation struct {
	Status int
	Reason string
}

func (e *ErrValidation) Error() string { return "Operation validation failed: " + e.Reason }

// StatusCode tells the worker that a refusal with 401 or 403 stays one, so the task is not tried again.
func (e *ErrValidation) StatusCode() int { return e.Status }

// ErrValue is invalid input found by the engine: the API answers 400 with Msg.
type ErrValue struct{ Msg string }

func (e *ErrValue) Error() string   { return e.Msg }
func (e *ErrValue) PyClass() string { return "ValueError" }

// ErrNotFound is an engine lookup that found nothing; each route answers its own 404 text.
var ErrNotFound = errors.New("engine: not found")

// BankNotFound is the 404 for a bank that does not exist.
func BankNotFound(bankID string) error {
	return &ErrValidation{Status: 404, Reason: fmt.Sprintf("Bank '%s' not found", bankID)}
}

// HealthCheck is the readiness payload: database reachability, the time a connection took to
// acquire and the pool's occupancy. A failure is reported in the payload, never returned.
func (e *Engine) HealthCheck(ctx context.Context) *pyjson.OrderedMap {
	h := pyjson.NewOrderedMap()
	if e.Pool == nil {
		h.Set("status", "unhealthy")
		h.Set("reason", "not_initialized")
		return h
	}
	start := clock.MonoNow()
	conn, err := e.Pool.Acquire(ctx)
	if err != nil {
		return unhealthy(err)
	}
	acquireMs := float64(clock.Since(start).Nanoseconds()) / 1e6
	var result int
	err = conn.QueryRow(ctx, "SELECT 1").Scan(&result)
	conn.Release()
	if err != nil {
		return unhealthy(err)
	}
	ok := result == 1
	h.Set("status", pick(ok, "healthy", "unhealthy"))
	h.Set("database", pick(ok, "connected", "unexpected response"))
	rounded, err := pyfmt.RoundDigits(acquireMs, 1)
	if err != nil {
		rounded = acquireMs
	}
	h.Set("db_acquire_ms", rounded)
	st := e.Pool.Stat()
	h.Set("db_pool_waiting", 0)
	h.Set("db_pool_in_use", int(st.AcquiredConns()))
	h.Set("db_pool_max", int(st.MaxConns()))
	h.Set("db_pool_idle", int(st.IdleConns()))
	return h
}

func unhealthy(err error) *pyjson.OrderedMap {
	h := pyjson.NewOrderedMap()
	h.Set("status", "unhealthy")
	h.Set("database", "error")
	h.Set("error", err.Error())
	return h
}

func pick(ok bool, yes, no string) string {
	if ok {
		return yes
	}
	return no
}
