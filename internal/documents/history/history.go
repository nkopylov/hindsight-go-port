// Package history records document changes onto the async operation that carried them: each
// change is a DocumentEvent appended to the operation's result_metadata.document_events, and the
// stale-observation sweep notes what it removed on an ObservationChanges the caller holds.
package history

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// MaxIDs is the number of ids kept per list on one event; the count stays exact.
const MaxIDs = 100

// Kind is what a change was.
type Kind string

const (
	KindRetain              Kind = "retain"
	KindAppend              Kind = "append"
	KindReprocess           Kind = "reprocess"
	KindRetag               Kind = "retag"
	KindFactEdited          Kind = "fact_edited"
	KindFactInvalidated     Kind = "fact_invalidated"
	KindFactRestored        Kind = "fact_restored"
	KindFactDeleted         Kind = "fact_deleted"
	KindObservationsCleared Kind = "observations_cleared"
	KindConsolidation       Kind = "consolidation"
)

// IDSample is how many observations an event touched and, up to MaxIDs, which.
type IDSample struct {
	Count int
	IDs   []string
}

// SampleOf is the sorted distinct ids, the first MaxIDs of them kept.
func SampleOf(ids []string) IDSample {
	u := slices.Clone(ids)
	slices.Sort(u)
	u = slices.Compact(u)
	return IDSample{Count: len(u), IDs: u[:min(len(u), MaxIDs)]}
}

func (s IDSample) toMap() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("count", int64(s.Count))
	ids := make([]any, len(s.IDs))
	for i, id := range s.IDs {
		ids[i] = id
	}
	m.Set("ids", ids)
	return m
}

// Event is one change to a document and its effect on the facts and observations built from it.
type Event struct {
	DocumentID   string
	Kind         Kind
	CreatedAt    time.Time
	FactID       *string
	FactsAdded   int
	FactsRemoved int

	ObservationsCreated, ObservationsUpdated, ObservationsRemoved IDSample
}

// NewEvent is an event timestamped now by clk.
func NewEvent(clk clock.Clock, documentID string, kind Kind) Event {
	return Event{DocumentID: documentID, Kind: kind, CreatedAt: clk.Now().UTC()}
}

// ToMap is the stored form: the JSON dump of the event without its operation_id.
func (e Event) ToMap() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("document_id", e.DocumentID)
	m.Set("kind", string(e.Kind))
	m.Set("created_at", jsonDatetime(e.CreatedAt))
	if e.FactID != nil {
		m.Set("fact_id", *e.FactID)
	} else {
		m.Set("fact_id", nil)
	}
	m.Set("facts_added", int64(e.FactsAdded))
	m.Set("facts_removed", int64(e.FactsRemoved))
	m.Set("observations_created", e.ObservationsCreated.toMap())
	m.Set("observations_updated", e.ObservationsUpdated.toMap())
	m.Set("observations_removed", e.ObservationsRemoved.toMap())
	return m
}

// jsonDatetime is an aware datetime in JSON mode: isoformat, a zero offset written "Z".
func jsonDatetime(t time.Time) string {
	s := pyfmt.Isoformat(t)
	if _, off := t.Zone(); off == 0 && len(s) > 6 && s[len(s)-6:] == "+00:00" {
		return s[:len(s)-6] + "Z"
	}
	return s
}

// Sources maps observation ids to their source fact ids, in the order the ids were first set.
type Sources struct {
	order []string
	m     map[string][]string
}

// Set records id's sources; a repeated id keeps its place and takes the new sources.
func (s *Sources) Set(id string, sources []string) {
	if s.m == nil {
		s.m = map[string][]string{}
	}
	if _, ok := s.m[id]; !ok {
		s.order = append(s.order, id)
	}
	s.m[id] = sources
}

func (s *Sources) IDs() []string { return slices.Clone(s.order) }

func (s *Sources) Get(id string) ([]string, bool) {
	v, ok := s.m[id]
	return v, ok
}

// ObservationChanges is what the write sites did while an operation was tracked.
type ObservationChanges struct {
	Created, Updated, Removed Sources
	sweptFacts                map[string]struct{}
}

func NewObservationChanges() *ObservationChanges { return &ObservationChanges{} }

// NoteRemoved records a deleted observation and its sources; a nil receiver records nothing.
func (c *ObservationChanges) NoteRemoved(observationID string, sources []string) {
	if c != nil {
		c.Removed.Set(observationID, sources)
	}
}

// NoteSwept records facts handed to the stale-observation sweep; a nil receiver records nothing.
func (c *ObservationChanges) NoteSwept(factIDs ...string) {
	if c == nil {
		return
	}
	if c.sweptFacts == nil {
		c.sweptFacts = map[string]struct{}{}
	}
	for _, f := range factIDs {
		c.sweptFacts[f] = struct{}{}
	}
}

// SweptFactIDs are the swept facts, sorted.
func (c *ObservationChanges) SweptFactIDs() []string {
	out := make([]string, 0, len(c.sweptFacts))
	for f := range c.sweptFacts {
		out = append(out, f)
	}
	slices.Sort(out)
	return out
}

// AppendOperationEvents adds events to the operation's result_metadata.document_events under a
// row lock. Best-effort: a failure is logged, never returned.
func AppendOperationEvents(ctx context.Context, e *engine.Engine, operationID string, events []Event) {
	if operationID == "" || len(events) == 0 {
		return
	}
	if err := appendEvents(ctx, e, operationID, events); err != nil {
		slog.WarnContext(ctx, "Failed to record document history on operation "+operationID, "error", err)
	}
}

func appendEvents(ctx context.Context, e *engine.Engine, operationID string, events []Event) error {
	opID, err := uuid.Parse(operationID)
	if err != nil {
		return err
	}
	c, err := e.Pool.AcquireWithRetry(ctx, time.Duration(e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
	if err != nil {
		return err
	}
	defer c.Release()
	table := e.Names.Table(ctx, "async_operations")
	return c.Transaction(ctx, func(ctx context.Context) error {
		var raw *string
		err := c.QueryRow(ctx, "SELECT result_metadata FROM "+table+" WHERE operation_id = $1 FOR UPDATE", opID).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		metadata := pyjson.NewOrderedMap()
		if raw != nil {
			v, err := pyjson.LoadsString(*raw)
			if err != nil {
				return err
			}
			if m, ok := v.(*pyjson.OrderedMap); ok {
				metadata = m
			} else if pyval.Truthy(v) {
				return fmt.Errorf("result_metadata is %T, not an object", v)
			}
		}
		var list []any
		if prior, _ := metadata.Get("document_events"); pyval.Truthy(prior) {
			l, ok := prior.([]any)
			if !ok {
				return fmt.Errorf("document_events is %T, not a list", prior)
			}
			list = append(list, l...)
		}
		for _, ev := range events {
			list = append(list, ev.ToMap())
		}
		metadata.Set("document_events", list)
		text, err := pyjson.Dumps(metadata, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return err
		}
		_, err = c.Exec(ctx, "UPDATE "+table+" SET result_metadata = $1::jsonb WHERE operation_id = $2", text, opID)
		return err
	})
}
