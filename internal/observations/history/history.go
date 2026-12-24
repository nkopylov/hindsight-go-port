// Package history is an observation's change history with each change's source facts resolved.
package history

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// Service reads observation histories over the engine's pool.
type Service struct {
	e     *engine.Engine
	store *pg.Store
}

func New(e *engine.Engine) *Service {
	return &Service{e: e, store: pg.New(e.Names)}
}

func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	return s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

// asList iterates a truthy JSON value and returns [] for a falsy one; a non-iterable value is an error.
func asList(v any) ([]any, error) {
	if !pyval.Truthy(v) {
		return []any{}, nil
	}
	return pyval.Iter(v)
}

func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyval.Repr(v)
}

type entry struct {
	fields *pyjson.OrderedMap
	newIDs []string
}

// Get is the history of the bank's live memory, oldest change first: nil when there is no such
// live memory, empty when it is not an observation or has no recorded change.
func (s *Service) Get(ctx context.Context, rc *engine.RequestContext, bankID, memoryID string) ([]any, error) {
	id, ok := operations.ParseUUID(memoryID)
	if !ok {
		return nil, &engine.ErrValue{Msg: fmt.Sprintf("Invalid memory_id: '%s' is not a valid UUID", memoryID)}
	}
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.GetObservationHistory)
	if err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	if ok, err := s.store.MemoryInScope(ctx, c.Conn, bankID, id.String(), scope.Read); err != nil || !ok {
		return nil, err
	}
	head, err := s.store.ObservationHead(ctx, c.Conn, bankID, id)
	if err != nil || head == nil {
		return nil, err
	}
	if head.FactType != "observation" {
		return []any{}, nil
	}
	rows, err := c.Query(ctx, fmt.Sprintf(`
                SELECT content, changed_at
                FROM %s
                WHERE observation_id = $1
                ORDER BY changed_at ASC, id ASC
                `, s.e.Names.Table(ctx, "observation_history")), id)
	if err != nil {
		return nil, err
	}
	recs, err := pg.CollectRecords(rows)
	if err != nil {
		return nil, err
	}
	if len(recs) == 0 {
		return []any{}, nil
	}

	entries := make([]entry, len(recs))
	for i, r := range recs {
		content := pg.ParseJSON(r.Get("content"))
		if !pyval.Truthy(content) {
			content = pyjson.NewOrderedMap()
		}
		if _, err := pyval.Get(content, "", nil); err != nil {
			return nil, err
		}
		m := content.(*pyjson.OrderedMap)
		get := func(k string) any { v, _ := m.Get(k); return v }
		prevTags, err := asList(get("previous_tags"))
		if err != nil {
			return nil, err
		}
		rawNew, err := asList(get("new_source_memory_ids"))
		if err != nil {
			return nil, err
		}
		newIDs := make([]string, len(rawNew))
		newAny := make([]any, len(rawNew))
		for j, x := range rawNew {
			newIDs[j] = pyStr(x)
			newAny[j] = newIDs[j]
		}
		f := pyjson.NewOrderedMap()
		f.Set("previous_text", get("previous_text"))
		f.Set("previous_tags", prevTags)
		f.Set("previous_occurred_start", get("previous_occurred_start"))
		f.Set("previous_occurred_end", get("previous_occurred_end"))
		f.Set("previous_mentioned_at", get("previous_mentioned_at"))
		f.Set("changed_at", pg.Iso(r.Get("changed_at")))
		f.Set("new_source_memory_ids", newAny)
		entries[i] = entry{fields: f, newIDs: newIDs}
	}

	var lookup []uuid.UUID
	seen := map[uuid.UUID]bool{}
	add := func(s string) {
		if u, ok := operations.ParseUUID(s); ok && !seen[u] {
			seen[u] = true
			lookup = append(lookup, u)
		}
	}
	for _, sid := range head.SourceMemoryIDs {
		add(sid)
	}
	for _, e := range entries {
		for _, sid := range e.newIDs {
			add(sid)
		}
	}
	sourceMap := map[string]*pyjson.OrderedMap{}
	if len(lookup) > 0 {
		facts, err := s.store.SourceFactSummaries(ctx, c.Conn, lookup)
		if err != nil {
			return nil, err
		}
		for _, f := range facts {
			m := pyjson.NewOrderedMap()
			m.Set("id", f.ID)
			m.Set("text", f.Text)
			m.Set("type", f.FactType)
			var context any
			if f.Context != nil && *f.Context != "" {
				context = *f.Context
			}
			m.Set("context", context)
			sourceMap[f.ID] = m
		}
	}

	out := make([]any, len(entries))
	cumulative := head.SourceMemoryIDs
	for i := len(entries) - 1; i >= 0; i-- {
		isNew := map[string]bool{}
		for _, sid := range entries[i].newIDs {
			isNew[sid] = true
		}
		facts := make([]any, len(cumulative))
		for j, sid := range cumulative {
			f := pyjson.NewOrderedMap()
			if known, ok := sourceMap[sid]; ok {
				for k, v := range known.All() {
					f.Set(k, v)
				}
			} else {
				f.Set("id", sid)
				f.Set("text", nil)
				f.Set("type", nil)
				f.Set("context", nil)
			}
			f.Set("is_new", isNew[sid])
			facts[j] = f
		}
		entries[i].fields.Set("source_facts", facts)
		out[i] = entries[i].fields
		var prior []string
		for _, sid := range cumulative {
			if !isNew[sid] {
				prior = append(prior, sid)
			}
		}
		cumulative = prior
	}
	return out, nil
}
