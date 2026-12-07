package drivertest

import (
	"context"
	"fmt"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entities"
)

const (
	entityResolver = "entity_resolver."
	pgLinks        = "memories.pg.links."
)

// entityState is the driver's resolver and its pending stats: one per engine, kept across steps
// as the reference keeps them on its engine's resolver.
type entityState struct {
	r     *entities.Resolver
	stats entities.Stats
}

var (
	entityMu     sync.Mutex
	entityStates = map[*engine.Engine]*entityState{}
)

func entityStateOf(e *Env) *entityState {
	entityMu.Lock()
	defer entityMu.Unlock()
	s := entityStates[e.Engine]
	if s == nil {
		s = &entityState{r: entities.NewResolver(e.Engine)}
		entityStates[e.Engine] = s
	}
	return s
}

type resolvedJSON struct {
	EntityID      string `json:"entity_id"`
	CanonicalName string `json:"canonical_name"`
	EntityKind    string `json:"entity_kind"`
}

func resolvedOut(rs []entities.Resolved) []resolvedJSON {
	out := make([]resolvedJSON, len(rs))
	for i, r := range rs {
		out[i] = resolvedJSON{r.EntityID, r.CanonicalName, r.EntityKind}
	}
	return out
}

func entityFlag(m map[string]any, key string) bool {
	b, ok := m[key].(bool)
	return !ok || b
}

func entityOf(v any) entities.Entity {
	m, _ := v.(map[string]any)
	text, _ := m["text"].(string)
	typ, ok := m["type"].(string)
	if !ok {
		typ = entities.DefaultType
	}
	return entities.Entity{Text: text, Type: typ, Resolve: entityFlag(m, "resolve")}
}

func (a args) labels(k string) (*entitylabels.Config, error) {
	v, ok := a[k]
	if !ok || v == nil {
		return nil, nil
	}
	if l, ok := v.([]any); ok && len(l) == 0 {
		return nil, nil
	}
	return entitylabels.Parse(pyValue(v))
}

func (a args) mentions(k string) []entities.Mention {
	l, _ := a[k].([]any)
	out := make([]entities.Mention, len(l))
	for i, v := range l {
		m, _ := v.(map[string]any)
		out[i] = entities.Mention{Entity: entityOf(m), EventDate: zoned(m["event_date"])}
		near, _ := m["nearby_entities"].([]any)
		for _, n := range near {
			out[i].Nearby = append(out[i].Nearby, entityOf(n))
		}
	}
	return out
}

func zonedList(l []any) []*pyiso.Zoned {
	out := make([]*pyiso.Zoned, len(l))
	for i, v := range l {
		out[i] = zoned(v)
	}
	return out
}

func init() {
	Register(entityResolver+"resolve_entities_batch", func(ctx context.Context, e *Env, raw map[string]any) (any, error) {
		a, s := args(raw), entityStateOf(e)
		labels, err := a.labels("entity_labels")
		if err != nil {
			return nil, err
		}
		return withConn(ctx, e, func(c *tx.Conn) (any, error) {
			rs, err := s.r.ResolveEntitiesBatch(ctx, c, a.str("bank_id"), a.mentions("entities_data"), labels, &s.stats)
			return resolvedOut(rs), err
		})
	})
	Register(entityResolver+"reassert_entities_batch", func(ctx context.Context, e *Env, raw map[string]any) (any, error) {
		a, s := args(raw), entityStateOf(e)
		items, err := typedList(a["resolved_entities"], "retain.types.ResolvedEntity")
		if err != nil {
			return nil, err
		}
		rs := make([]entities.Resolved, len(items))
		for i, t := range items {
			f := args(t.Fields)
			kind := f.str("entity_kind")
			if kind == "" {
				kind = entities.KindRegular
			}
			rs[i] = entities.Resolved{EntityID: f.str("entity_id"), CanonicalName: f.str("canonical_name"), EntityKind: kind}
		}
		return withConn(ctx, e, func(c *tx.Conn) (any, error) {
			return nil, s.r.ReassertEntitiesBatch(ctx, c, a.str("bank_id"), rs)
		})
	})
	Register(entityResolver+"link_units_to_entities_batch", func(ctx context.Context, e *Env, raw map[string]any) (any, error) {
		a, s := args(raw), entityStateOf(e)
		l, _ := a["unit_entity_pairs"].([]any)
		pairs := make([]entities.UnitEntity, len(l))
		for i, v := range l {
			t, _ := v.([]any)
			if len(t) < 2 {
				return nil, fmt.Errorf("unit_entity_pairs[%d]: want (unit_id, entity_id[, event_date])", i)
			}
			u, _ := t[0].(string)
			id, _ := t[1].(string)
			pairs[i] = entities.UnitEntity{UnitID: u, EntityID: id}
			if len(t) >= 3 {
				pairs[i].EventDate = zoned(t[2])
			}
		}
		return nil, s.r.LinkUnitsToEntitiesBatch(ctx, e.Conn, pairs, &s.stats)
	})
	Register(entityResolver+"flush_pending_stats", func(ctx context.Context, e *Env, _ map[string]any) (any, error) {
		s := entityStateOf(e)
		return withConn(ctx, e, func(c *tx.Conn) (any, error) { return nil, s.r.FlushPendingStats(ctx, c, &s.stats) })
	})
	Register(entityResolver+"discard_pending_stats", func(_ context.Context, e *Env, _ map[string]any) (any, error) {
		entityStateOf(e).stats.Discard()
		return nil, nil
	})
	Register(entityResolver+"forget_pending_mentions", func(_ context.Context, e *Env, raw map[string]any) (any, error) {
		entityStateOf(e).stats.ForgetMentions(args(raw).strs("entity_ids"))
		return nil, nil
	})
	Register(pgLinks+"resolve_entities_only", func(ctx context.Context, e *Env, raw map[string]any) (any, error) {
		a, s := args(raw), entityStateOf(e)
		labels, err := a.labels("entity_labels")
		if err != nil {
			return nil, err
		}
		dl, _ := a["fact_dates"].([]any)
		ll, _ := a["llm_entities"].([]any)
		perFact := make([][]entities.Entity, len(ll))
		for i, v := range ll {
			el, _ := v.([]any)
			perFact[i] = []entities.Entity{}
			for _, x := range el {
				perFact[i] = append(perFact[i], entityOf(x))
			}
		}
		return withConn(ctx, e, func(c *tx.Conn) (any, error) {
			res, err := s.r.ResolveEntitiesOnly(ctx, c, a.str("bank_id"), a.strs("unit_ids"), zonedList(dl), perFact, labels, &s.stats)
			if err != nil {
				return nil, err
			}
			toUnit := make([][]any, len(res.EntityToUnit))
			for i, ref := range res.EntityToUnit {
				var d any
				if ref.FactDate != nil {
					d = ref.FactDate.Isoformat()
				}
				toUnit[i] = []any{ref.UnitID, ref.LocalIdx, d}
			}
			return map[string]any{"resolved_entities": resolvedOut(res.Resolved), "entity_to_unit": toUnit,
				"unit_to_entity_ids": res.UnitToEntityIDs}, nil
		})
	})
}
