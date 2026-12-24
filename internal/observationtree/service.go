package observationtree

import (
	"context"
	"maps"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entities"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// EntityPage is how many observations' entities one query resolves.
var EntityPage = 5000

// Service builds a bank's observation tree from the store, one build per bank at a time.
type Service struct {
	e        *engine.Engine
	banks    *banks.Service
	entities *entities.Service
	store    *pg.Store

	mu    sync.Mutex
	locks map[string]*bankLock
}

type bankLock struct {
	sem  chan struct{}
	refs int
}

func New(e *engine.Engine, b *banks.Service) *Service {
	return &Service{e: e, banks: b, entities: entities.New(e, b), store: pg.New(e.Names), locks: map[string]*bankLock{}}
}

// lock waits for the bank's build slot; a waiter whose ctx ends leaves the queue.
func (s *Service) lock(ctx context.Context, key string) (func(), error) {
	s.mu.Lock()
	l := s.locks[key]
	if l == nil {
		l = &bankLock{sem: make(chan struct{}, 1)}
		s.locks[key] = l
	}
	l.refs++
	s.mu.Unlock()
	drop := func() {
		s.mu.Lock()
		if l.refs--; l.refs == 0 {
			delete(s.locks, key)
		}
		s.mu.Unlock()
	}
	select {
	case l.sem <- struct{}{}:
		return func() { <-l.sem; drop() }, nil
	case <-ctx.Done():
		drop()
		return nil, ctx.Err()
	}
}

// Tree is the tree of the bank's observations that f lets through (Groups may hold fuzzy
// leaves), titled with the bank id and shown in the bank's default_timezone.
func (s *Service) Tree(ctx context.Context, rc *engine.RequestContext, bankID string, f entities.Filter) (*Folder, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.ListMemoryUnits)
	if err != nil {
		return nil, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return nil, err
	}
	groups, err := s.entities.ResolveFuzzyTagGroups(ctx, bankID, f.Groups)
	if err != nil {
		return nil, err
	}
	groups = scope.Narrow(groups)
	unlock, err := s.lock(ctx, s.e.Names.Schema(ctx)+"/"+bankID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	c, err := s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
	if err != nil {
		return nil, err
	}
	units, err := s.store.ScanAllMemories(ctx, c.Conn, bankID, []string{"observation"}, pg.TagFilter{Tags: f.Tags, Match: f.Match, Groups: groups})
	if err != nil {
		c.Release()
		return nil, err
	}
	ids := make([]string, len(units))
	for i, u := range units {
		ids[i] = u.Get("id").(uuid.UUID).String()
	}
	entityMap := map[string][]pg.RecallEntity{}
	for start := 0; start < len(ids); start += EntityPage {
		page, err := s.store.RecallEntityMap(ctx, c.Conn, ids[start:min(start+EntityPage, len(ids))])
		if err != nil {
			c.Release()
			return nil, err
		}
		maps.Copy(entityMap, page)
	}
	c.Release()
	obs := make([]Observation, len(units))
	for i, u := range units {
		o := Observation{ID: ids[i], Text: u.Get("text").(string), ProofCount: 1, Entities: []string{},
			OccurredStart: utcTime(u.Get("occurred_start")), OccurredEnd: utcTime(u.Get("occurred_end")),
			MentionedAt: utcTime(u.Get("mentioned_at")), UpdatedAt: utcTime(u.Get("updated_at")), Tags: stringArray(u.Get("tags"))}
		if n, ok := u.Get("proof_count").(int64); ok && n != 0 {
			o.ProofCount = int(n)
		}
		for _, e := range entityMap[ids[i]] {
			o.Entities = append(o.Entities, e.CanonicalName)
		}
		obs[i] = o
	}
	resolved, err := s.e.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return nil, err
	}
	tz := time.UTC
	if name, _ := resolved.Get("default_timezone").(string); name != "" {
		if tz, err = time.LoadLocation(name); err != nil {
			return nil, err
		}
	}
	return BuildContext(ctx, obs, bankID, tz)
}

func utcTime(v any) *time.Time {
	t, ok := v.(time.Time)
	if !ok {
		return nil
	}
	t = t.UTC()
	return &t
}

func stringArray(v any) []string {
	xs, _ := v.([]any)
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
