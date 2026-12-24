package curation

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/documents/history"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// MaxInvalidateIDs is the most memory ids one bulk invalidate takes.
const MaxInvalidateIDs = 1000

// The statuses a bulk invalidate gives an id.
const (
	StatusInvalidated        = "invalidated"
	StatusAlreadyInvalidated = "already_invalidated"
	StatusNotFound           = "not_found"
	StatusNotCuratable       = "not_curatable"
)

// InvalidateResult is one id's outcome in a bulk invalidate.
type InvalidateResult struct{ MemoryID, Status string }

// InvalidateMany archives many world/experience memories as Update with state 'invalidated' does,
// in one transaction that takes the bank row first. Consolidation and graph maintenance are
// queued once. It returns one result per distinct id, in request order.
func (s *Service) InvalidateMany(ctx context.Context, rc *engine.RequestContext, bankID string, memoryIDs []string, reason *string) ([]InvalidateResult, error) {
	var ids []string
	for _, m := range memoryIDs {
		id, ok := operations.ParseUUID(m)
		if !ok {
			return nil, valueError("Invalid memory_id: '%s' is not a valid UUID", m)
		}
		if s := id.String(); !slices.Contains(ids, s) {
			ids = append(ids, s)
		}
	}
	if len(ids) == 0 {
		return nil, valueError("memory_ids must not be empty.")
	}
	if len(ids) > MaxInvalidateIDs {
		return nil, valueError("At most %d memory_ids per request.", MaxInvalidateIDs)
	}
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.UpdateMemoryUnit)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if err := s.e.Ask(ctx, "memory_update", func(v plugin.OperationValidator) error {
			state := stateInvalidated
			return v.ValidateMemoryUpdate(ctx, &plugin.MemoryUpdateRequest{By: engine.Actor(ctx, rc), Bank: bankID, Memory: id, State: &state})
		}); err != nil {
			return nil, err
		}
	}
	ctx = llm.WithBankID(ctx, &bankID)

	status := map[string]string{}
	documentOf := map[string]*string{}
	changes := history.NewObservationChanges()
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	err = c.Transaction(ctx, func(ctx context.Context) error {
		clear(status)
		clear(documentOf)
		changes = history.NewObservationChanges()
		if _, err := c.Exec(ctx, "SELECT bank_id FROM "+s.e.Names.Table(ctx, "banks")+" WHERE bank_id = $1 FOR NO KEY UPDATE", bankID); err != nil {
			return err
		}
		rows, err := s.store.GetMemories(ctx, c.Conn, bankID, ids)
		if err != nil {
			return err
		}
		live := map[string]int{}
		for i, m := range rows {
			live[m.UnitID] = i
		}
		var toMove []uuid.UUID
		for _, id := range ids {
			var factType string
			var tags []string
			var doc *string
			if i, ok := live[id]; ok {
				factType, doc, tags = rows[i].FactType, rows[i].DocumentID, rows[i].Tags
			} else {
				a, err := s.store.GetArchivedMemory(ctx, c.Conn, bankID, id)
				if err != nil {
					return err
				}
				if a == nil {
					status[id] = StatusNotFound
					continue
				}
				factType, tags = a.FactType, a.Tags
			}
			if !scope.Reads(tags) {
				status[id] = StatusNotFound
				continue
			}
			if err := scope.CheckWrite(tags, "memory '"+id+"'"); err != nil {
				return err
			}
			_, isLive := live[id]
			switch {
			case factType != "experience" && factType != "world":
				status[id] = StatusNotCuratable
			case isLive:
				toMove = append(toMove, uuid.MustParse(id))
				documentOf[id] = doc
			default:
				status[id] = StatusAlreadyInvalidated
			}
		}
		if len(toMove) == 0 {
			return nil
		}
		if _, err := s.store.DeleteStaleObservationsForMemories(ctx, c.Conn, bankID, toMove, changes); err != nil {
			return err
		}
		if _, err := s.store.EnqueueRelinkVictims(ctx, c.Conn, bankID, toMove, false); err != nil {
			return err
		}
		if _, err := s.store.EnqueueEntityPruneCandidates(ctx, c.Conn, bankID, toMove); err != nil {
			return err
		}
		moveIDs := make([]string, len(toMove))
		for i, id := range toMove {
			moveIDs[i] = id.String()
		}
		moved, err := s.store.InvalidateMemories(ctx, c.Conn, bankID, moveIDs, reason)
		if err != nil {
			return err
		}
		if _, err := s.store.DeleteStaleObservationsForMemories(ctx, c.Conn, bankID, toMove, changes); err != nil {
			return err
		}
		for _, id := range moveIDs {
			status[id] = StatusNotFound
			if slices.Contains(moved, id) {
				status[id] = StatusInvalidated
			}
		}
		return nil
	})
	c.Release()
	if err != nil {
		return nil, err
	}

	var invalidated []string
	for _, id := range ids {
		if status[id] == StatusInvalidated {
			invalidated = append(invalidated, id)
		}
	}
	if len(invalidated) > 0 {
		if err := s.followInvalidations(ctx, rc, bankID, invalidated, documentOf, changes); err != nil {
			return nil, err
		}
	}
	out := make([]InvalidateResult, len(ids))
	for i, id := range ids {
		out[i] = InvalidateResult{MemoryID: id, Status: status[id]}
	}
	return out, nil
}

func (s *Service) followInvalidations(ctx context.Context, rc *engine.RequestContext, bankID string, invalidated []string,
	documentOf map[string]*string, changes *history.ObservationChanges) error {
	e := s.e
	var events []history.Event
	for _, id := range invalidated {
		doc := documentOf[id]
		if doc == nil || *doc == "" {
			continue
		}
		var removed []string
		for _, obs := range changes.Removed.IDs() {
			if sources, _ := changes.Removed.Get(obs); slices.Contains(sources, id) {
				removed = append(removed, obs)
			}
		}
		ev := history.NewEvent(e.Clock, *doc, history.KindFactInvalidated)
		factID := id
		ev.FactID = &factID
		ev.ObservationsRemoved = history.SampleOf(removed)
		events = append(events, ev)
	}
	cfg, err := e.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return err
	}
	submitted := false
	if pyval.Truthy(cfg.Get("enable_auto_consolidation")) {
		op, err := submit.Consolidation(ctx, e, rc, bankID, submit.ConsolidationOptions{})
		if err != nil {
			slog.WarnContext(ctx, fmt.Sprintf("Failed to submit consolidation after bulk invalidate in bank %s: %v", bankID, err))
		} else {
			submitted = true
			history.AppendOperationEvents(ctx, e, op.OperationID, events)
		}
	}
	if _, err := submit.GraphMaintenance(ctx, e, rc, bankID, nil, true); err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Failed to submit graph maintenance after bulk invalidate in bank %s: %v", bankID, err))
	}
	submit.RefreshesForRetractedGrounding(ctx, e, rc, bankID)
	for _, id := range invalidated {
		e.Tell(ctx, "memory_update", func(v plugin.OperationValidator) error {
			return v.OnMemoryUpdateComplete(ctx, &plugin.MemoryUpdateResult{By: engine.Actor(ctx, rc), Bank: bankID, Memory: id,
				Action: "invalidate", ConsolidationSubmitted: submitted})
		})
	}
	return nil
}
