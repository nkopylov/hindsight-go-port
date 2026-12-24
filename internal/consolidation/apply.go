package consolidation

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/documents/history"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// WriteStore is the store surface of a batch's write transaction.
type WriteStore interface {
	FoldStore
	LockConsolidationWriteSet(ctx context.Context, c *tx.Conn, bankID string, factIDs, observationIDs []string) error
	MemoriesChangedSince(ctx context.Context, c *tx.Conn, bankID string, readAt []pg.ReadAt) ([]string, error)
	GetMemories(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string) ([]pg.StoredMemory, error)
	DeleteObservation(ctx context.Context, c *tx.Conn, bankID, observationID string) error
	DeleteObservationHistory(ctx context.Context, c *tx.Conn, bankID, observationID string) error
	LockObservationTags(ctx context.Context, c *tx.Conn, bankID, observationID string) ([]string, bool, error)
	RewriteObservation(ctx context.Context, c *tx.Conn, ts pg.TextSearch, observationID, text string, embedding *string, sourceIDs, tagList []string, b pg.TemporalBounds) (bool, error)
	AppendObservationHistory(ctx context.Context, c *tx.Conn, bankID, observationID string, snap pg.ObservationHistorySnapshot, maxEntries int) error
	InsertObservation(ctx context.Context, c *tx.Conn, ts pg.TextSearch, bankID string, o pg.NewObservation) (string, error)
	MarkConsolidated(ctx context.Context, c *tx.Conn, bankID string, unitIDs []uuid.UUID, when *time.Time, failed bool) error
}

// FactResult is what a batch did with one of its facts: Action is "created", "updated",
// "merged" (folded into a twin), "multiple" (more than one, with the counts) or "skipped" with a
// Reason.
type FactResult struct {
	Action                   string
	Reason                   string
	Created, Updated, Merged int64
}

// Map is the result as the job's statistics read it.
func (r FactResult) Map() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("action", r.Action)
	switch r.Action {
	case "multiple":
		m.Set("created", r.Created)
		m.Set("updated", r.Updated)
		m.Set("merged", r.Merged)
		m.Set("total_actions", r.Created+r.Updated+r.Merged)
	case "skipped":
		m.Set("reason", r.Reason)
	}
	return m
}

// BatchOutcome is a processed batch: one result per fact in batch order, the observations it
// deleted, and whether its LLM call failed (the caller then bisects).
type BatchOutcome struct {
	Results []FactResult
	Deleted int
	Failed  bool
}

// Process runs one batch end to end: Prepare, then every write the response decided and the
// consolidated_at stamps of markConsolidatedIDs in one transaction.
func (p *Pass) Process(ctx context.Context, memories []Memory, obsTagsOverride, markConsolidatedIDs []string) (*BatchOutcome, error) {
	return p.ProcessReaskable(ctx, memories, obsTagsOverride, markConsolidatedIDs, nil)
}

// ProcessReaskable is Process that leaves unstamped the facts of reaskable the response did not
// address: the caller asks about them again, and that pass stamps them or marks them failed.
func (p *Pass) ProcessReaskable(ctx context.Context, memories []Memory, obsTagsOverride, markConsolidatedIDs []string,
	reaskable map[string]bool) (*BatchOutcome, error) {
	factIDs := make([]string, len(memories))
	for i, m := range memories {
		factIDs[i] = m.ID
	}
	llm.RecordSourceMemoryIDs(ctx, factIDs)
	prepared, err := p.Prepare(ctx, memories, obsTagsOverride)
	if err != nil {
		return nil, err
	}
	return p.apply(ctx, memories, prepared, markConsolidatedIDs, reaskable)
}

type mergedAway struct {
	gone     pg.StoredMemory
	targetID *string
}

// Apply writes a prepared batch in one transaction: the write-set locks, the bank check, the
// stale-read discard, deletes, updates with their history and folds, creates or their folds,
// the merged-away evidence and the stamps.
func (p *Pass) Apply(ctx context.Context, memories []Memory, prep *Prepared, markConsolidatedIDs []string) (*BatchOutcome, error) {
	return p.apply(ctx, memories, prep, markConsolidatedIDs, nil)
}

func (p *Pass) apply(ctx context.Context, memories []Memory, prep *Prepared, markConsolidatedIDs []string, reaskable map[string]bool) (*BatchOutcome, error) {
	created, updated, merged := map[string]bool{}, map[string]bool{}, map[string]bool{}
	honored := make(map[string]bool, len(prep.HonoredSkips))
	for _, id := range prep.HonoredSkips {
		honored[id] = true
	}
	var chatter map[string]bool
	if prep.Triage != nil {
		chatter = prep.Triage.Chatter
	}
	deleted := 0
	var stampIDs []string
	if !prep.LLM.Failed {
		stampIDs = markConsolidatedIDs
	}
	deletes, updates, creates := prep.Deletes, prep.Updates, prep.Creates
	if len(deletes) > 0 || len(updates) > 0 || len(creates) > 0 || len(stampIDs) > 0 {
		err := p.inTransaction(ctx, func(ctx context.Context, c *tx.Conn) error {
			var touched []string
			for _, d := range deletes {
				touched = append(touched, d.ObservationID)
			}
			for _, d := range deletes {
				if d.MergedInto != nil {
					touched = append(touched, *d.MergedInto)
				}
			}
			for _, u := range updates {
				touched = append(touched, u.Update.ObservationID)
			}
			for _, u := range updates {
				if u.Dedup != nil && u.Dedup.BestID != "" {
					touched = append(touched, u.Dedup.BestID)
				}
			}
			for _, cr := range creates {
				if cr.Dedup != nil && cr.Dedup.BestID != "" {
					touched = append(touched, cr.Dedup.BestID)
				}
			}
			observationIDs := []string{}
			for _, id := range touched {
				if id != "" {
					observationIDs = append(observationIDs, id)
				}
			}
			factIDs := make([]string, len(memories))
			for i, m := range memories {
				factIDs[i] = m.ID
			}
			if err := p.Writes.LockConsolidationWriteSet(ctx, c, p.BankID, factIDs, observationIDs); err != nil {
				return err
			}
			if p.AssertBankAlive != nil {
				if err := p.AssertBankAlive(ctx, c, p.BankID); err != nil {
					return err
				}
			}
			changed, err := p.sourcesChangedSinceRead(ctx, c, memories)
			if err != nil {
				return err
			}
			if len(changed) > 0 {
				slog.InfoContext(ctx, fmt.Sprintf("[CONSOLIDATION] bank=%s discarding batch of %d: %d source fact(s) edited since read, e.g. %s",
					p.BankID, len(memories), len(changed), changed[0]))
				deletes, updates, creates, stampIDs = nil, nil, nil, nil
			}

			var mergedAways []mergedAway
			for _, d := range deletes {
				if d.IsMerge {
					gone, err := p.Writes.GetMemories(ctx, c, p.BankID, []string{d.ObservationID})
					if err != nil {
						return err
					}
					if len(gone) > 0 {
						mergedAways = append(mergedAways, mergedAway{gone: gone[0], targetID: d.MergedInto})
					}
				}
				if err := p.executeDelete(ctx, c, d.ObservationID); err != nil {
					return err
				}
				deleted++
			}

			for _, u := range updates {
				writeStart := clock.MonoNow()
				ok, err := p.applyUpdate(ctx, c, prep.Config, u)
				p.Perf.since("db_write", writeStart)
				if err != nil {
					return err
				}
				if !ok {
					continue
				}
				for _, m := range u.SourceMems {
					updated[m.ID] = true
				}
				if u.Dedup != nil {
					folded, err := ApplyDedupUpdateFold(ctx, c, p.Writes, prep.Config.TextSearch, p.BankID, prep.Config.DedupThreshold,
						*u.Dedup, u.Update.ObservationID, u.Update.Text, p.executeDelete)
					if err != nil {
						return err
					}
					if folded {
						for _, m := range u.SourceMems {
							merged[m.ID] = true
						}
					}
				}
			}

			for _, cr := range creates {
				if cr.Dedup != nil {
					into, live, err := ApplyDedupCreateFold(ctx, c, p.Writes, prep.Config.TextSearch, p.BankID, *cr.Dedup,
						cr.SourceMemoryIDs, cr.Agg.TemporalBounds)
					if err != nil {
						return err
					}
					if into != "" {
						noteWritten(p.Changes, into, live, false)
						slog.InfoContext(ctx, fmt.Sprintf("[CONSOLIDATION] dedup-merged observation CREATE into %s (cosine>=%.2f)",
							prefix8(into), prep.Config.DedupThreshold))
						for _, m := range cr.SourceMems {
							merged[m.ID] = true
						}
						continue
					}
				}
				writeStart := clock.MonoNow()
				ok, err := p.applyCreate(ctx, c, prep.Config, cr)
				p.Perf.since("db_write", writeStart)
				if err != nil {
					return err
				}
				if ok {
					for _, m := range cr.SourceMems {
						created[m.ID] = true
					}
				}
			}

			for _, m := range mergedAways {
				if err := p.foldDeletedEvidence(ctx, c, prep.Config.TextSearch, m); err != nil {
					return err
				}
			}

			if len(reaskable) > 0 {
				kept := stampIDs[:0:0]
				for _, id := range stampIDs {
					if !reaskable[id] || created[id] || updated[id] || merged[id] || honored[id] || chatter[id] {
						kept = append(kept, id)
					}
				}
				stampIDs = kept
			}
			if len(stampIDs) > 0 {
				uids := make([]uuid.UUID, len(stampIDs))
				for i, s := range stampIDs {
					id, err := uuid.Parse(s)
					if err != nil {
						return &pg.ValueError{Msg: "badly formed hexadecimal UUID string"}
					}
					uids[i] = id
				}
				now := p.now()
				if err := p.Writes.MarkConsolidated(ctx, c, p.BankID, uids, &now, false); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	out := &BatchOutcome{Results: make([]FactResult, len(memories)), Deleted: deleted, Failed: prep.LLM.Failed}
	b2i := func(b bool) int64 {
		if b {
			return 1
		}
		return 0
	}
	for i, m := range memories {
		c, u, g := b2i(created[m.ID]), b2i(updated[m.ID]), b2i(merged[m.ID])
		switch {
		case c+u+g > 1:
			out.Results[i] = FactResult{Action: "multiple", Created: c, Updated: u, Merged: g}
		case c == 1:
			out.Results[i] = FactResult{Action: "created"}
		case u == 1:
			out.Results[i] = FactResult{Action: "updated"}
		case g == 1:
			out.Results[i] = FactResult{Action: "merged"}
		case chatter[m.ID]:
			out.Results[i] = FactResult{Action: "skipped", Reason: "triage_chatter"}
		case honored[m.ID]:
			out.Results[i] = FactResult{Action: "skipped", Reason: "llm_skipped"}
		default:
			out.Results[i] = FactResult{Action: "skipped", Reason: "no_durable_knowledge"}
		}
	}
	return out, nil
}

func (p *Pass) inTransaction(ctx context.Context, f func(ctx context.Context, c *tx.Conn) error) error {
	if p.transact != nil {
		return p.transact(ctx, f)
	}
	c, release, err := p.Acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	return c.Transaction(ctx, func(ctx context.Context) error { return f(ctx, c) })
}

func (p *Pass) now() time.Time {
	if p.Clock == nil {
		return clock.Real{}.Now().UTC()
	}
	return p.Clock.Now().UTC()
}

func (p *Pass) sourcesChangedSinceRead(ctx context.Context, c *tx.Conn, memories []Memory) ([]string, error) {
	var readAt []pg.ReadAt
	for _, m := range memories {
		if m.UpdatedAt != nil {
			readAt = append(readAt, pg.ReadAt{ID: m.ID, UpdatedAt: *m.UpdatedAt})
		}
	}
	if len(readAt) == 0 {
		return nil, nil
	}
	return p.Writes.MemoriesChangedSince(ctx, c, p.BankID, readAt)
}

// executeDelete deletes an observation and its history rows.
func (p *Pass) executeDelete(ctx context.Context, c *tx.Conn, observationID string) error {
	if p.Changes != nil {
		gone, err := p.Writes.GetMemories(ctx, c, p.BankID, []string{observationID})
		if err != nil {
			return err
		}
		sources := []string{}
		if len(gone) > 0 {
			sources = gone[0].SourceMemoryIDs
		}
		p.Changes.NoteRemoved(observationID, sources)
	}
	if err := p.Writes.DeleteObservation(ctx, c, p.BankID, observationID); err != nil {
		return err
	}
	if err := p.Writes.DeleteObservationHistory(ctx, c, p.BankID, observationID); err != nil {
		return err
	}
	slog.DebugContext(ctx, "Deleted observation "+observationID)
	return nil
}

// applyUpdate rewrites one observation from a prepared update; false when it was skipped
// because its sources or the observation are gone.
func (p *Pass) applyUpdate(ctx context.Context, c *tx.Conn, cfg *Config, u *PreparedUpdate) (bool, error) {
	obsID := u.Update.ObservationID
	live, err := p.Writes.FilterLiveSourceMemories(ctx, c, p.BankID, u.SourceMemoryIDs)
	if err != nil {
		return false, err
	}
	if len(live) == 0 {
		slog.DebugContext(ctx, fmt.Sprintf("Update skipped: all %d source memories for observation %s were deleted concurrently",
			len(u.SourceMemoryIDs), obsID))
		return false, nil
	}
	currentTags, ok, err := p.Writes.LockObservationTags(ctx, c, p.BankID, obsID)
	if err != nil {
		return false, err
	}
	if !ok {
		slog.DebugContext(ctx, fmt.Sprintf("Update skipped: observation %s no longer exists", obsID))
		return false, nil
	}
	text := u.Model.Text
	snap := pg.ObservationHistorySnapshot{PreviousText: &text, PreviousTags: currentTags,
		PreviousOccurredStart: isoPtr(u.Model.OccurredStart), PreviousOccurredEnd: isoPtr(u.Model.OccurredEnd),
		PreviousMentionedAt: isoPtr(u.Model.MentionedAt), NewSourceMemoryIDs: live}

	seen := map[string]bool{}
	sourceIDs := []string{}
	for _, s := range append(append([]string{}, u.ModelSourceFactIDs...), live...) {
		id, err := uuid.Parse(s)
		if err != nil {
			return false, &pg.ValueError{Msg: "badly formed hexadecimal UUID string"}
		}
		if k := id.String(); !seen[k] {
			seen[k] = true
			sourceIDs = append(sourceIDs, k)
		}
	}
	tagSet := map[string]bool{}
	for _, t := range currentTags {
		tagSet[t] = true
	}
	for _, t := range u.SourceFactTags {
		tagSet[t] = true
	}
	mergedTags := make([]string, 0, len(tagSet))
	for t := range tagSet {
		mergedTags = append(mergedTags, t)
	}
	sort.Strings(mergedTags)

	var emb *string
	if u.Embedding != "" {
		e := u.Embedding
		emb = &e
	}
	rewritten, err := p.Writes.RewriteObservation(ctx, c, cfg.TextSearch, obsID, u.Update.Text, emb, sourceIDs, mergedTags, pgBounds(u.SourceBounds))
	if err != nil {
		return false, err
	}
	if !rewritten {
		slog.DebugContext(ctx, fmt.Sprintf("Update skipped: observation %s no longer exists (deleted/invalidated concurrently); not appending history", obsID))
		return false, nil
	}
	if cfg.HistoryEnabled {
		if err := p.Writes.AppendObservationHistory(ctx, c, p.BankID, obsID, snap, cfg.HistoryMaxEntries); err != nil {
			return false, err
		}
	}
	llm.RecordCreatedMemoryIDs(ctx, []string{obsID})
	noteWritten(p.Changes, obsID, sourceIDs, false)
	slog.DebugContext(ctx, fmt.Sprintf("Updated observation %s from %d source memories", obsID, len(u.SourceMemoryIDs)))
	return true, nil
}

// applyCreate inserts one observation from a prepared create; false when all its sources are gone.
func (p *Pass) applyCreate(ctx context.Context, c *tx.Conn, cfg *Config, cr *PreparedCreate) (bool, error) {
	now := p.now()
	eventDate, mentionedAt := dtTime(cr.Agg.EventDate), dtTime(cr.Agg.MentionedAt)
	if eventDate == nil {
		eventDate = &now
	}
	if mentionedAt == nil {
		mentionedAt = &now
	}
	tagList := cr.SourceFactTags
	if tagList == nil {
		tagList = []string{}
	}
	observationID := ids.NewUUID()
	live, err := p.Writes.FilterLiveSourceMemories(ctx, c, p.BankID, cr.SourceMemoryIDs)
	if err != nil {
		return false, err
	}
	if len(live) == 0 {
		slog.DebugContext(ctx, fmt.Sprintf("Create skipped: all %d source memories were deleted concurrently", len(cr.SourceMemoryIDs)))
		return false, nil
	}
	seen := map[string]bool{}
	sources := []string{}
	for _, s := range live {
		if !seen[s] {
			seen[s] = true
			sources = append(sources, s)
		}
	}
	var emb *string
	if cr.Embedding != "" {
		e := cr.Embedding
		emb = &e
	}
	newID, err := p.Writes.InsertObservation(ctx, c, cfg.TextSearch, p.BankID, pg.NewObservation{ID: observationID, Text: cr.Text,
		Embedding: emb, SourceMemoryIDs: sources, Tags: tagList, EventDate: eventDate, OccurredStart: dtTime(cr.Agg.OccurredStart),
		OccurredEnd: dtTime(cr.Agg.OccurredEnd), MentionedAt: mentionedAt})
	if err != nil {
		return false, err
	}
	r, _ := pyfmt.Repr(stringsAny(tagList))
	slog.DebugContext(ctx, fmt.Sprintf("Created observation %s from %d memories (tags: %s)", observationID, len(sources), r))
	if newID != "" {
		llm.RecordCreatedMemoryIDs(ctx, []string{newID})
		noteWritten(p.Changes, newID, cr.SourceMemoryIDs, true)
	}
	slog.DebugContext(ctx, fmt.Sprintf("Created observation from %d source memories", len(cr.SourceMemoryIDs)))
	return true, nil
}

// foldDeletedEvidence moves a merged-away observation's live sources onto its merge target, or
// requeues them when there is no target observation to take them.
func (p *Pass) foldDeletedEvidence(ctx context.Context, c *tx.Conn, ts pg.TextSearch, m mergedAway) error {
	live, err := p.Writes.FilterLiveSourceMemories(ctx, c, p.BankID, m.gone.SourceMemoryIDs)
	if err != nil || len(live) == 0 {
		return err
	}
	if m.targetID != nil {
		target, err := p.Writes.GetMemories(ctx, c, p.BankID, []string{*m.targetID})
		if err != nil {
			return err
		}
		if len(target) > 0 && target[0].FactType == "observation" {
			b := pg.TemporalBounds{EventDate: m.gone.EventDate, OccurredStart: m.gone.OccurredStart,
				OccurredEnd: m.gone.OccurredEnd, MentionedAt: m.gone.MentionedAt}
			folded, err := p.Writes.FoldSourcesIntoObservation(ctx, c, ts, *m.targetID, target[0].Text, target[0].Text, live, b)
			if err != nil || folded {
				return err
			}
		}
	}
	uids := make([]uuid.UUID, len(live))
	for i, s := range live {
		id, err := uuid.Parse(s)
		if err != nil {
			return &pg.ValueError{Msg: "badly formed hexadecimal UUID string"}
		}
		uids[i] = id
	}
	return p.Writes.MarkConsolidated(ctx, c, p.BankID, uids, nil, false)
}

func noteWritten(c *history.ObservationChanges, observationID string, sources []string, created bool) {
	if c == nil {
		return
	}
	s := append([]string{}, sources...)
	if created {
		c.Created.Set(observationID, s)
	} else {
		c.Updated.Set(observationID, s)
	}
}

func isoPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := pyfmt.Isoformat(t.UTC())
	return &s
}
