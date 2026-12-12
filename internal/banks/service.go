// Package banks is the bank lifecycle: lazy creation, profile, update, listing, deletion and
// clearing, the per-process bank caches, and the guard that keeps background jobs out of deleted
// banks.
package banks

import (
	"context"
	"errors"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/configresolver"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// Service runs the bank operations over the engine's pool and configuration.
type Service struct {
	e     *engine.Engine
	store *pg.Store

	// Info caches the bank rows read on every request: profile, config and kind.
	Info *InfoCache
	// Aliases caches alias resolution; bank deletion evicts the bank's freed aliases.
	Aliases *TTLCache

	// SubmitVectorIndexMaintenance, when set, is asked to reconcile a bank's vector indexes after
	// its memories were cleared; failures are its own to log.
	SubmitVectorIndexMaintenance func(ctx context.Context, rc *engine.RequestContext, bankID string)
	// SubmitConsolidation, when set, queues a consolidation run after a clear invalidated
	// observations; its error is logged, never returned.
	SubmitConsolidation func(ctx context.Context, rc *engine.RequestContext, bankID string) error
}

// New returns the service and makes its config cache the resolver's.
func New(e *engine.Engine) *Service {
	st := &e.Config.Static
	s := &Service{
		e:       e,
		store:   pg.New(e.Names),
		Info:    &InfoCache{c: NewTTLCache(st.BankInfoCacheTTLSeconds, st.BankInfoCacheMaxEntries), names: e.Names},
		Aliases: NewTTLCache(st.BankAliasCacheTTLSeconds, st.BankAliasCacheMaxEntries),
	}
	if e.Resolver != nil && e.Resolver.Cache == nil {
		e.Resolver.Cache = configCache{s.Info}
	}
	return s
}

// acquire retries only the acquire itself and logs a slow one.
func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	return s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

// asEngineError maps the resolver's and the store's errors onto the engine's: a ValueError is
// invalid input (400), an OperationError keeps its status.
// AsEngineError maps a config validation or store error to the engine error the routes answer
// with (OperationError: its status; ValueError: 400); other errors pass through.
func AsEngineError(err error) error { return asEngineError(err) }

func asEngineError(err error) error {
	var oe *configresolver.OperationError
	if errors.As(err, &oe) {
		return &engine.ErrValidation{Status: oe.Status, Reason: oe.Reason}
	}
	var pe *pyval.Exception
	if errors.As(err, &pe) && pe.Class == "ValueError" {
		return &engine.ErrValue{Msg: pe.Msg}
	}
	var se *pg.ValueError
	if errors.As(err, &se) {
		return &engine.ErrValue{Msg: se.Msg}
	}
	return err
}
