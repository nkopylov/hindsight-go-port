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
	"github.com/nkopylov/hindsight-go-port/plugin"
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
	ctx, scope, err := s.e.Scoped(ctx, rc, q.BankID, plugin.ListMemoryUnits)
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
	q.Groups = scope.Narrow(q.Groups)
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
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.GetMemoryUnit)
	if err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	u, err := s.store.GetMemoryUnit(ctx, c.Conn, bankID, id.String())
	if err != nil || !visible(u, scope) {
		return nil, err
	}
	return u, nil
}

// visible is whether there is a unit u and the caller may see it: one outside the key's tags reads as missing.
func visible(u *pyjson.OrderedMap, scope engine.Scope) bool {
	if u == nil || !scope.Limited() {
		return u != nil
	}
	v, _ := u.Get("tags")
	t, ok := v.([]string)
	if list, isAny := v.([]any); isAny {
		ok = true
		for _, x := range list {
			tag, _ := x.(string)
			t = append(t, tag)
		}
	}
	return ok && scope.Reads(t)
}

// Lookup is GetMany's answer: each found unit keyed by its id, and the ids not returned.
type Lookup struct {
	Items   *pyjson.OrderedMap
	Missing []string
}

// GetMany reads several memory units of the bank by id, each rendered as Get renders one. A
// malformed id fails the call; duplicates are read once.
func (s *Service) GetMany(ctx context.Context, rc *engine.RequestContext, bankID string, memoryIDs []string) (*Lookup, error) {
	var unitIDs []string
	seen := map[string]bool{}
	for _, raw := range memoryIDs {
		id, ok := operations.ParseUUID(raw)
		if !ok {
			return nil, &engine.ErrValue{Msg: fmt.Sprintf("Invalid memory_id: '%s' is not a valid UUID", raw)}
		}
		if !seen[id.String()] {
			seen[id.String()] = true
			unitIDs = append(unitIDs, id.String())
		}
	}
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.GetMemoryUnit)
	if err != nil {
		return nil, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	out := &Lookup{Items: pyjson.NewOrderedMap(), Missing: []string{}}
	for _, id := range unitIDs {
		u, err := s.store.GetMemoryUnit(ctx, c.Conn, bankID, id)
		if err != nil {
			return nil, err
		}
		if !visible(u, scope) {
			out.Missing = append(out.Missing, id)
		} else {
			out.Items.Set(id, u)
		}
	}
	return out, nil
}
