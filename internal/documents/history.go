package documents

import (
	"context"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// EventKinds are the document event kinds, in declaration order.
var EventKinds = []string{"retain", "append", "reprocess", "retag", "fact_edited", "fact_invalidated",
	"fact_restored", "fact_deleted", "observations_cleared", "consolidation"}

// IDSample is how many observations an event touched and up to 100 of their ids.
type IDSample struct {
	Count int64
	IDs   []string
}

// Event is one change to a document as the history route returns it.
type Event struct {
	DocumentID, Kind          string
	CreatedAt                 time.Time
	Naive                     bool
	OperationID, FactID       *string
	FactsAdded, FactsRemoved  int64
	Created, Updated, Removed IDSample
}

// History is a page of a document's events, newest first; Total counts operations.
type History struct {
	DocumentID string
	Total      int64
	Items      []Event
}

// History reads the document's events back out of the bank's operations.
func (s *Service) History(ctx context.Context, rc *engine.RequestContext, bankID, documentID string, limit int64, offset *big.Int) (*History, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.GetDocumentHistory)
	if err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	if ok, err := s.store.DocumentInScope(ctx, c.Conn, bankID, documentID, scope.Read); err != nil {
		return nil, err
	} else if !ok {
		return nil, &engine.ErrValidation{Status: 404, Reason: "Document not found"}
	}
	table := s.e.Names.Table(ctx, "async_operations")
	match := "result_metadata->'document_events' @> $2::jsonb"
	needle, err := pyjson.Dumps([]any{omap("document_id", documentID)}, pyjson.Options{})
	if err != nil {
		return nil, err
	}
	var total int64
	if err := c.QueryRow(ctx, "SELECT COUNT(*) FROM "+table+" WHERE bank_id = $1 AND "+match, bankID, needle).Scan(&total); err != nil {
		return nil, err
	}
	if offset == nil || !offset.IsInt64() {
		return nil, fmt.Errorf("invalid input for query argument $4: %v (value out of int64 range)", offset)
	}
	rows, err := c.Query(ctx, `
            SELECT operation_id, result_metadata FROM `+table+`
            WHERE bank_id = $1 AND `+match+`
            ORDER BY created_at DESC
            LIMIT $3 OFFSET $4
            `, bankID, needle, limit, offset.Int64())
	if err != nil {
		return nil, err
	}
	recs, err := pg.CollectRecords(rows)
	if err != nil {
		return nil, err
	}
	h := &History{DocumentID: documentID, Total: total, Items: []Event{}}
	for _, r := range recs {
		md, _ := pg.ParseJSON(r.Get("result_metadata")).(*pyjson.OrderedMap)
		if md == nil {
			continue
		}
		evs, _ := md.Get("document_events")
		list, ok := evs.([]any)
		if !ok && truthy(evs) {
			return nil, &ValidationError{Msg: "document_events: not a list"}
		}
		opID := r.Get("operation_id").(uuid.UUID).String()
		for _, raw := range list {
			m, ok := raw.(*pyjson.OrderedMap)
			if !ok {
				return nil, &ValidationError{Msg: "document event: not a dict"}
			}
			if d, _ := m.Get("document_id"); d != documentID {
				continue
			}
			ev, err := s.parseEvent(m, opID)
			if err != nil {
				return nil, err
			}
			h.Items = append(h.Items, ev)
		}
	}
	for i := 1; i < len(h.Items); i++ {
		if h.Items[i].Naive != h.Items[0].Naive {
			return nil, &ValidationError{Msg: "can't compare offset-naive and offset-aware datetimes"}
		}
	}
	sort.SliceStable(h.Items, func(i, j int) bool { return h.Items[i].CreatedAt.After(h.Items[j].CreatedAt) })
	return h, nil
}

func omap(k string, v any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set(k, v)
	return m
}

// parseEvent validates one stored event the way the DocumentEvent model does, with operation_id
// set to the row's.
func (s *Service) parseEvent(m *pyjson.OrderedMap, opID string) (Event, error) {
	ev := Event{OperationID: &opID, Created: IDSample{IDs: []string{}}, Updated: IDSample{IDs: []string{}}, Removed: IDSample{IDs: []string{}}}
	ev.DocumentID, _ = get(m, "document_id").(string)
	kind, ok := get(m, "kind").(string)
	if !ok || !contains(EventKinds, kind) {
		return ev, &ValidationError{Msg: fmt.Sprintf("kind: invalid value %v", get(m, "kind"))}
	}
	ev.Kind = kind
	switch v := get(m, "created_at").(type) {
	case nil:
		if _, present := m.Get("created_at"); present {
			return ev, &ValidationError{Msg: "created_at: None"}
		}
		ev.CreatedAt = s.e.Clock.Now().UTC()
	case string:
		t, naive, err := parsePydanticDatetime(v)
		if err != nil {
			return ev, &ValidationError{Msg: "created_at: " + err.Error()}
		}
		ev.CreatedAt, ev.Naive = t, naive
	default:
		return ev, &ValidationError{Msg: fmt.Sprintf("created_at: invalid value %v", v)}
	}
	switch v := get(m, "fact_id").(type) {
	case nil:
	case string:
		ev.FactID = &v
	default:
		return ev, &ValidationError{Msg: "fact_id: not a string"}
	}
	var err error
	if ev.FactsAdded, err = intField(m, "facts_added", "facts_added"); err != nil {
		return ev, err
	}
	if ev.FactsRemoved, err = intField(m, "facts_removed", "facts_removed"); err != nil {
		return ev, err
	}
	for _, f := range []struct {
		key string
		dst *IDSample
	}{{"observations_created", &ev.Created}, {"observations_updated", &ev.Updated}, {"observations_removed", &ev.Removed}} {
		v, present := m.Get(f.key)
		if !present {
			continue
		}
		sm, ok := v.(*pyjson.OrderedMap)
		if !ok {
			return ev, &ValidationError{Msg: f.key + ": not a dict"}
		}
		if f.dst.Count, err = intField(sm, "count", f.key+".count"); err != nil {
			return ev, err
		}
		if ids, present := sm.Get("ids"); present {
			xs, ok := ids.([]any)
			if !ok {
				return ev, &ValidationError{Msg: f.key + ".ids: not a list"}
			}
			for _, x := range xs {
				s, ok := x.(string)
				if !ok {
					return ev, &ValidationError{Msg: f.key + ".ids: not a string"}
				}
				f.dst.IDs = append(f.dst.IDs, s)
			}
		}
	}
	return ev, nil
}

func get(m *pyjson.OrderedMap, k string) any {
	v, _ := m.Get(k)
	return v
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// intField is an int field with a default of 0 when absent: ints, bools and integral floats.
func intField(m *pyjson.OrderedMap, key, field string) (int64, error) {
	v, present := m.Get(key)
	if !present {
		return 0, nil
	}
	switch x := v.(type) {
	case int64:
		return x, nil
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case float64:
		if x == float64(int64(x)) {
			return int64(x), nil
		}
	}
	return 0, &ValidationError{Msg: fmt.Sprintf("%s: invalid value %v", field, v)}
}

var datetimeRe = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})[T t](\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,6}))?(Z|z|[+-]\d{2}:\d{2})?$`)

// parsePydanticDatetime reads the RFC 3339 forms stored document events use: a zero offset is
// UTC; without an offset the value is naive.
func parsePydanticDatetime(s string) (time.Time, bool, error) {
	g := datetimeRe.FindStringSubmatch(s)
	if g == nil {
		return time.Time{}, false, fmt.Errorf("invalid datetime %q", s)
	}
	n := func(x string) int { v, _ := strconv.Atoi(x); return v }
	frac := g[7]
	for len(frac) < 6 && frac != "" {
		frac += "0"
	}
	loc, naive := time.UTC, true
	if z := g[8]; z != "" {
		naive = false
		if z != "Z" && z != "z" {
			off := (n(z[1:3])*60 + n(z[4:6])) * 60
			if z[0] == '-' {
				off = -off
			}
			if off != 0 {
				loc = time.FixedZone("", off)
			}
		}
	}
	t := time.Date(n(g[1]), time.Month(n(g[2])), n(g[3]), n(g[4]), n(g[5]), n(g[6]), n(frac)*1000, loc)
	if t.Month() != time.Month(n(g[2])) || t.Day() != n(g[3]) || n(g[4]) > 23 || n(g[5]) > 59 || n(g[6]) > 59 {
		return time.Time{}, false, fmt.Errorf("invalid datetime %q", s)
	}
	return t, naive, nil
}
