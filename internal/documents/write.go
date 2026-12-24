package documents

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/documents/history"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/obscopes"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// DeleteResult is what a document delete removed.
type DeleteResult struct {
	DocumentDeleted    bool
	MemoryUnitsDeleted int64
}

// Delete removes the document with its memories and links (and, with
// LLM_TRACE_DELETE_WITH_DOCUMENT, its LLM request history), invalidates the observations built
// on its facts, then queues consolidation, refreshes of mental models citing the deleted facts,
// and graph maintenance, in that order.
func (s *Service) Delete(ctx context.Context, rc *engine.RequestContext, bankID, documentID string) (*DeleteResult, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.DeleteDocument)
	if err != nil {
		return nil, err
	}
	if err := s.checkWrite(ctx, scope, bankID, documentID); err != nil {
		return nil, err
	}
	deleteTraces := s.e.Config.Static.LLMTraceDeleteWithDocument
	if deleteTraces && s.FlushTraces != nil {
		s.FlushTraces()
	}
	var (
		invalidated int
		unitIDs     []uuid.UUID
		deleted     bool
		orphaned    []string
		res         DeleteResult
	)
	err = pool.Retry(ctx, pool.DefaultMaxRetries, func(ctx context.Context) error {
		invalidated = 0
		c, err := s.acquire(ctx)
		if err != nil {
			return err
		}
		defer c.Release()
		return c.Transaction(ctx, func(ctx context.Context) error {
			rows, err := c.Query(ctx, "SELECT bank_id FROM "+s.e.Names.Table(ctx, "banks")+" WHERE bank_id = $1 FOR NO KEY UPDATE", bankID)
			if err != nil {
				return err
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			if err := s.store.LockDocumentRow(ctx, c.Conn, bankID, documentID); err != nil {
				return err
			}
			var units int64
			if unitIDs, units, err = s.store.DocumentSourceUnits(ctx, c.Conn, bankID, documentID); err != nil {
				return err
			}
			if len(unitIDs) > 0 {
				if invalidated, err = s.store.DeleteStaleObservationsForMemories(ctx, c.Conn, bankID, unitIDs, nil); err != nil {
					return err
				}
				if _, err := s.store.EnqueueRelinkVictims(ctx, c.Conn, bankID, unitIDs, false); err != nil {
					return err
				}
				if _, err := s.store.EnqueueEntityPruneCandidates(ctx, c.Conn, bankID, unitIDs); err != nil {
					return err
				}
			}
			var key *string
			if deleted, key, err = s.store.DeleteDocumentRows(ctx, c.Conn, bankID, documentID, unitIDs); err != nil {
				return err
			}
			if deleted && deleteTraces {
				if err := s.store.DeleteDocumentTraces(ctx, c.Conn, bankID, documentID, unitIDs); err != nil {
					return err
				}
			}
			if len(unitIDs) > 0 {
				n, err := s.store.DeleteStaleObservationsForMemories(ctx, c.Conn, bankID, unitIDs, nil)
				if err != nil {
					return err
				}
				invalidated += n
			}
			orphaned = nil
			if deleted {
				if orphaned, err = s.store.DropDocumentAttachments(ctx, c.Conn, bankID, documentID); err != nil {
					return err
				}
			}
			if deleted && key != nil && *key != "" {
				orphaned = append(orphaned, *key)
			}
			res = DeleteResult{DocumentDeleted: deleted}
			if deleted {
				res.MemoryUnitsDeleted = units
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	s.banks.DeleteFilesQuietly(ctx, orphaned, nil)
	if deleted {
		s.banks.InvalidateStats(ctx, bankID)
	}
	if invalidated > 0 {
		if err := s.consolidateAfter(ctx, rc, bankID, "document deletion", nil); err != nil {
			return nil, err
		}
	}
	if deleted {
		submit.RefreshesForRetractedGrounding(ctx, s.e, rc, bankID)
	}
	if len(unitIDs) > 0 {
		if _, err := submit.GraphMaintenance(ctx, s.e, rc, bankID, nil, true); err != nil {
			slog.WarnContext(ctx, fmt.Sprintf("Failed to submit graph maintenance after document deletion for bank %s: %v", bankID, err))
		}
		_, _ = submit.VectorIndexMaintenance(ctx, s.e, rc, bankID, false)
	}
	return &res, nil
}

// consolidateAfter queues consolidation when the bank has auto-consolidation on and, once queued,
// records events on that operation. Only a config read failure is returned; submit failures are
// logged.
func (s *Service) consolidateAfter(ctx context.Context, rc *engine.RequestContext, bankID, after string, events func() []history.Event) error {
	cfg, err := s.e.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return err
	}
	if !pyval.Truthy(cfg.Get("enable_auto_consolidation")) {
		return nil
	}
	var evs []history.Event
	if events != nil {
		evs = events()
	}
	r, err := submit.Consolidation(ctx, s.e, rc, bankID, submit.ConsolidationOptions{})
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Failed to submit consolidation after %s for bank %s: %v", after, bankID, err))
		return nil
	}
	if len(evs) > 0 {
		history.AppendOperationEvents(ctx, s.e, r.OperationID, evs)
	}
	return nil
}

// Update is the PATCH of a document: Tags replaces the tag set, AddTags/RemoveTags change it
// partially; ObservationScopes rescopes every memory of the document. Nil fields are absent.
type Update struct {
	Tags, AddTags, RemoveTags []string
	ObservationScopes         any
}

// Update applies u to the document and its memories; false when there is no document. Memories
// whose resolved observation scopes move lose their observations and are queued again.
func (s *Service) Update(ctx context.Context, rc *engine.RequestContext, bankID, documentID string, u Update) (bool, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.UpdateDocument)
	if err != nil {
		return false, err
	}
	partial := u.AddTags != nil || u.RemoveTags != nil
	if partial && u.Tags != nil {
		return false, &engine.ErrValidation{Status: 422, Reason: "Send either tags or add_tags/remove_tags, not both"}
	}
	if err := s.checkWrite(ctx, scope, bankID, documentID); err != nil {
		return false, err
	}
	if u.Tags != nil {
		if err := scope.CheckWrite(u.Tags, "an item"); err != nil {
			return false, err
		}
	}
	if u.ObservationScopes != nil {
		if err := obscopes.CheckWrite(scope, u.ObservationScopes); err != nil {
			return false, err
		}
	}
	labelKeys := map[string]bool{}
	if u.Tags != nil || partial {
		cfg, err := s.e.Resolver.Resolve(ctx, bankID, true)
		if err != nil {
			return false, err
		}
		if labelKeys, err = entitylabels.TagKeys(cfg.Get("entity_labels")); err != nil {
			return false, err
		}
	}
	changes := history.NewObservationChanges()
	var result pg.RetagResult
	found := false
	c, err := s.acquire(ctx)
	if err != nil {
		return false, err
	}
	err = c.Transaction(ctx, func(ctx context.Context) error {
		curFound, current, err := s.store.CurrentDocumentTags(ctx, c.Conn, bankID, documentID, true)
		if err != nil {
			return err
		}
		// Under the lock again: a tag that came since the first check must not be dropped by a caller who may not write it.
		if curFound && (u.Tags != nil || partial) {
			if err := scope.CheckWrite(current, "document '"+documentID+"'"); err != nil {
				return err
			}
		}
		tags := u.Tags
		if partial && curFound {
			var kept []string
			for _, t := range current {
				if !slices.Contains(u.RemoveTags, t) {
					kept = append(kept, t)
				}
			}
			tags = append([]string{}, kept...)
			var seen []string
			for _, t := range u.AddTags {
				if slices.Contains(seen, t) {
					continue
				}
				seen = append(seen, t)
				if !slices.Contains(kept, t) {
					tags = append(tags, t)
				}
			}
		}
		if curFound && partial {
			if err := scope.CheckWrite(tags, "document '"+documentID+"'"); err != nil {
				return err
			}
		}
		var currentTags []string
		if curFound {
			currentTags = current
		}
		var retag []string
		if tags != nil && (currentTags == nil || !sameSet(currentTags, tags)) {
			retag = tags
		}
		retagged := func(existing []string) []string {
			if retag == nil {
				return append([]string{}, existing...)
			}
			return entitylabels.RelabelledUnitTags(existing, retag, currentTags, labelKeys)
		}
		rescoped := func(scopes any) (any, string, bool, error) {
			newScopes := u.ObservationScopes
			if newScopes == nil {
				var err error
				if newScopes, err = obscopes.Renamed(scopes, currentTags, orEmpty(retag)); err != nil {
					return nil, "", false, err
				}
			}
			if obscopes.Equal(newScopes, scopes) {
				return nil, "", false, nil
			}
			text, err := pg.ScopesJSON(newScopes)
			return newScopes, text, err == nil, err
		}
		if found, err = s.store.UpdateDocumentTags(ctx, c.Conn, bankID, documentID, tags, u.ObservationScopes); err != nil || !found {
			return err
		}
		if retag != nil || u.ObservationScopes != nil {
			result, err = s.store.RetagDocumentMemories(ctx, c.Conn, bankID, documentID, retag,
				pg.Retagger{Retagged: retagged, Rescoped: rescoped}, changes)
		}
		return err
	})
	c.Release()
	if err != nil || !found {
		return false, asEngineError(err)
	}
	if result.InvalidatedObservations > 0 {
		s.banks.InvalidateStats(ctx, bankID)
	}
	if result.InvalidatedObservations > 0 || result.RequeuedUnits > 0 {
		if err := s.consolidateAfter(ctx, rc, bankID, "document update", func() []history.Event {
			ev := history.NewEvent(s.e.Clock, documentID, history.KindRetag)
			ev.ObservationsRemoved = history.SampleOf(changes.Removed.IDs())
			return []history.Event{ev}
		}); err != nil {
			return false, err
		}
	}
	return true, nil
}

// CheckWrite refuses (404 or 403) a write to a document outside the caller's tags.
func (s *Service) CheckWrite(ctx context.Context, rc *engine.RequestContext, bankID, documentID string) error {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.ReprocessDocument)
	if err != nil {
		return err
	}
	return s.checkWrite(ctx, scope, bankID, documentID)
}

func (s *Service) checkWrite(ctx context.Context, scope engine.Scope, bankID, documentID string) error {
	if !scope.Limited() {
		return nil
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	return s.store.CheckDocumentWrite(ctx, c.Conn, scope, bankID, documentID)
}

func orEmpty(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

func sameSet(a, b []string) bool {
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	for _, x := range b {
		if !slices.Contains(a, x) {
			return false
		}
	}
	return true
}
