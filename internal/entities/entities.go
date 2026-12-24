// Package entities is the entity read API: the entity list, one entity's detail and the
// co-occurrence graph, each optionally confined to the memories a tag filter lets through.
package entities

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// Service runs the entity endpoints over the engine's pool.
type Service struct {
	e     *engine.Engine
	banks *banks.Service
	store *pg.Store
}

func New(e *engine.Engine, b *banks.Service) *Service {
	return &Service{e: e, banks: b, store: pg.New(e.Names)}
}

// Filter is a request's tag filter; Groups may still hold fuzzy leaves.
type Filter struct {
	Tags   []string
	Match  tags.Match
	Groups []tags.Group
}

func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	return s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

// ResolveFuzzyTagGroups rewrites the fuzzy leaves of groups against the bank's tag vocabulary;
// groups without one come back unchanged. A bank with more than tags.MaxVocabulary distinct tags,
// or an exact leaf with too many expansions, is refused with 422.
func (s *Service) ResolveFuzzyTagGroups(ctx context.Context, bankID string, groups []tags.Group) ([]tags.Group, error) {
	if len(groups) == 0 || !tags.NeedsResolution(groups) {
		return groups, nil
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	page, err := s.store.ListTags(ctx, c.Conn, bankID, "", tags.MaxVocabulary, 0, nil)
	c.Release()
	if err != nil {
		return nil, err
	}
	if page.Total > tags.MaxVocabulary {
		return nil, &engine.ErrValidation{Status: 422, Reason: fmt.Sprintf(
			"Bank has %d distinct tags, above the %d that fuzzy tag matching can resolve against. Use resolve='exact'.",
			page.Total, tags.MaxVocabulary)}
	}
	vocabulary := make([]string, len(page.Items))
	for i, it := range page.Items {
		vocabulary[i] = it.Tag
	}
	out, err := tags.ResolveGroups(groups, vocabulary)
	var re *tags.ResolutionError
	if errors.As(err, &re) {
		return nil, &engine.ErrValidation{Status: 422, Reason: re.Msg}
	}
	return out, err
}

func (s *Service) storeFilter(ctx context.Context, bankID string, f Filter) (pg.TagFilter, error) {
	groups, err := s.ResolveFuzzyTagGroups(ctx, bankID, f.Groups)
	return pg.TagFilter{Tags: f.Tags, Match: f.Match, Groups: groups}, err
}

// List is a page of the bank's entities, most mentioned first.
func (s *Service) List(ctx context.Context, rc *engine.RequestContext, bankID, search string, f Filter, limit int64, offset *big.Int) (*pg.EntityList, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.ListEntities)
	if err != nil {
		return nil, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return nil, err
	}
	sf, err := s.storeFilter(ctx, bankID, f)
	if err != nil {
		return nil, err
	}
	sf.Groups = scope.Narrow(sf.Groups)
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return s.store.ListEntities(ctx, c.Conn, bankID, search, sf, limit, offset)
}

// Graph is the bank's entity co-occurrence graph.
func (s *Service) Graph(ctx context.Context, rc *engine.RequestContext, bankID string, limit int64, minCount *big.Int, f Filter) (*pg.EntityGraph, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.GetEntityGraph)
	if err != nil {
		return nil, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return nil, err
	}
	sf, err := s.storeFilter(ctx, bankID, f)
	if err != nil {
		return nil, err
	}
	sf.Groups = scope.Narrow(sf.Groups)
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return s.store.EntityGraph(ctx, c.Conn, bankID, limit, minCount, sf)
}

// Get is one entity, or nil when the bank has none with that id (or, under a tag filter, no
// matching memory mentions it). An id that is not a UUID is invalid input.
func (s *Service) Get(ctx context.Context, rc *engine.RequestContext, bankID, entityID string, f Filter) (*pg.EntityDetail, error) {
	id, ok := operations.ParseUUID(entityID)
	if !ok {
		return nil, &engine.ErrValue{Msg: fmt.Sprintf("Invalid entity_id: '%s' is not a valid UUID", entityID)}
	}
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.GetEntity)
	if err != nil {
		return nil, err
	}
	sf, err := s.storeFilter(ctx, bankID, f)
	if err != nil {
		return nil, err
	}
	sf.Groups = scope.Narrow(sf.Groups)
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return s.store.GetEntityDetail(ctx, c.Conn, bankID, id, sf)
}
