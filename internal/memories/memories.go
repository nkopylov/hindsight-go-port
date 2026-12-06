// Package memories is the memory read API: the paged memory list and one memory's detail view.
package memories

import (
	"context"
	"fmt"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// Service runs the memory reads over the engine's pool.
type Service struct {
	e     *engine.Engine
	banks *banks.Service
	store *pg.Store
}

func New(e *engine.Engine, b *banks.Service) *Service {
	return &Service{e: e, banks: b, store: pg.New(e.Names)}
}

func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	return s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

// AsEngineError turns the store's input errors into the 400 the memory routes answer.
func AsEngineError(err error) error {
	switch e := err.(type) {
	case *pg.ValueError:
		return &engine.ErrValue{Msg: e.Msg}
	case *tags.ValueError:
		return &engine.ErrValue{Msg: e.Msg}
	}
	return err
}

// List is a page of the bank's memories, most recently mentioned first unless a time window
// picks another axis.
func (s *Service) List(ctx context.Context, rc *engine.RequestContext, q pg.MemoryListQuery) (*pg.MemoryList, error) {
	ctx, err := s.e.Authenticate(ctx, rc)
	if err != nil {
		return nil, err
	}
	if err := s.banks.RequireBankExists(ctx, q.BankID); err != nil {
		return nil, err
	}
	if q.State != nil && *q.State != "valid" && *q.State != "invalidated" {
		return nil, &engine.ErrValue{Msg: fmt.Sprintf("Invalid state '%s': expected 'valid' or 'invalidated'.", *q.State)}
	}
	if q.EntityID != nil {
		if _, ok := operations.ParseUUID(*q.EntityID); !ok {
			return nil, &engine.ErrValue{Msg: fmt.Sprintf("Invalid entity_id: '%s' is not a valid UUID", *q.EntityID)}
		}
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	page, err := s.store.ListMemoryUnits(ctx, c.Conn, q)
	if err != nil {
		return nil, AsEngineError(err)
	}
	return page, nil
}

// Get is the detail view of a memory of the bank, live or invalidated, or nil when there is none.
// The bank itself is not checked.
func (s *Service) Get(ctx context.Context, rc *engine.RequestContext, bankID, memoryID string) (*pyjson.OrderedMap, error) {
	id, ok := operations.ParseUUID(memoryID)
	if !ok {
		return nil, &engine.ErrValue{Msg: fmt.Sprintf("Invalid memory_id: '%s' is not a valid UUID", memoryID)}
	}
	ctx, err := s.e.Authenticate(ctx, rc)
	if err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return s.store.GetMemoryUnit(ctx, c.Conn, bankID, id.String())
}
