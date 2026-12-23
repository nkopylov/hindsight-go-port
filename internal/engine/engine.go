// Package engine is the memory service behind the HTTP API. Every public operation starts with
// Authenticate, so a request is refused (401) only after routing and body validation and before
// any bank lookup, the order the reference answers in.
package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/configresolver"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Engine holds the process-wide state the operations share.
type Engine struct {
	Config   *config.Config
	Pool     *pool.Pool
	Names    fq.Names
	Resolver *configresolver.Resolver
	Clock    clock.Clock
	Files    *filestore.Store
	// DefaultBankTemplate applies the server's default bank template to a bank this process has
	// just created; nil when nothing installed it.
	DefaultBankTemplate func(ctx context.Context, rc *RequestContext, bankID string)

	auth apikey.Authenticator
}

// New returns the engine over an open pool; the schema is already verified.
func New(cfg *config.Config, p *pool.Pool, auth apikey.Authenticator, clk clock.Clock) *Engine {
	names := fq.Names{Configured: cfg.Static.DatabaseSchema}
	return &Engine{
		Config:   cfg,
		Pool:     p,
		Names:    names,
		Resolver: configresolver.New(cfg, p, names),
		Clock:    clk,
		Files: filestore.New(p, names, cfg.Static.FileStorageType,
			time.Duration(cfg.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second))),
		auth: auth,
	}
}

// Close releases the pool.
func (e *Engine) Close() {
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

	authenticatedSchema *string
}

// Authenticate checks the caller and returns ctx with its tenant schema; the schema is cached
// on rc, so the authenticator runs once per request.
func (e *Engine) Authenticate(ctx context.Context, rc *RequestContext) (context.Context, error) {
	if rc == nil {
		return ctx, &apikey.AuthenticationError{Reason: "RequestContext is required"}
	}
	if rc.Internal || rc.MCPAuthenticated {
		return ctx, nil
	}
	if rc.authenticatedSchema != nil {
		return fq.WithSchema(ctx, *rc.authenticatedSchema), nil
	}
	schema, err := e.auth.Authenticate(ctx, rc.APIKey)
	if err != nil {
		return ctx, err
	}
	rc.authenticatedSchema = &schema
	return fq.WithSchema(ctx, schema), nil
}

// ErrValidation is an operation refused before any work: the API answers Status with Reason.
type ErrValidation struct {
	Status int
	Reason string
}

func (e *ErrValidation) Error() string { return "Operation validation failed: " + e.Reason }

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
