package history

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
)

// Merge records o's notes after c's, as if they had been noted on c in that order.
func (c *ObservationChanges) Merge(o *ObservationChanges) {
	if c == nil || o == nil {
		return
	}
	for _, pair := range []struct{ to, from *Sources }{{&c.Created, &o.Created}, {&c.Updated, &o.Updated}, {&c.Removed, &o.Removed}} {
		for _, id := range pair.from.order {
			pair.to.Set(id, pair.from.m[id])
		}
	}
	for f := range o.sweptFacts {
		c.NoteSwept(f)
	}
}

// SourceFactIDs are the distinct source facts of every noted observation, sorted.
func (c *ObservationChanges) SourceFactIDs() []string {
	var out []string
	for _, s := range []*Sources{&c.Created, &c.Updated, &c.Removed} {
		for _, id := range s.order {
			out = append(out, s.m[id]...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// ByDocument is one consolidation event per document an observation stands on, given the
// document of each fact; documents in the order their first observation was noted.
func (c *ObservationChanges) ByDocument(clk clock.Clock, factDocument map[string]string) []Event {
	var order []string
	perDoc := map[string]*ObservationChanges{}
	for kind, s := range []*Sources{&c.Created, &c.Updated, &c.Removed} {
		for _, obsID := range s.order {
			sources := s.m[obsID]
			var docs []string
			for _, f := range sources {
				if d, ok := factDocument[f]; ok {
					docs = append(docs, d)
				}
			}
			slices.Sort(docs)
			for _, d := range slices.Compact(docs) {
				pc := perDoc[d]
				if pc == nil {
					pc = NewObservationChanges()
					perDoc[d] = pc
					order = append(order, d)
				}
				[]*Sources{&pc.Created, &pc.Updated, &pc.Removed}[kind].Set(obsID, sources)
			}
		}
	}
	events := make([]Event, len(order))
	for i, d := range order {
		pc := perDoc[d]
		ev := NewEvent(clk, d, KindConsolidation)
		ev.ObservationsCreated = SampleOf(pc.Created.order)
		ev.ObservationsUpdated = SampleOf(pc.Updated.order)
		ev.ObservationsRemoved = SampleOf(pc.Removed.order)
		events[i] = ev
	}
	return events
}

// RecordConsolidationEvents files a consolidation run's observation writes under the documents
// their sources came from, on the run's operation. documents maps fact ids (sorted) to their
// document ids, leaving out facts without one. Best-effort: failures are logged.
func RecordConsolidationEvents(ctx context.Context, e *engine.Engine, bankID, operationID string, c *ObservationChanges,
	documents func(ctx context.Context, unitIDs []string) (map[string]string, error)) {
	if c == nil {
		return
	}
	factIDs := c.SourceFactIDs()
	if operationID == "" || len(factIDs) == 0 {
		return
	}
	factDocument, err := documents(ctx, factIDs)
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Failed to resolve documents for consolidation history in bank %s", bankID), "error", err)
		return
	}
	AppendOperationEvents(ctx, e, operationID, c.ByDocument(e.Clock, factDocument))
}
