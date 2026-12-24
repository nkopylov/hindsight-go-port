// Package curation corrects single memories: it edits a fact's fields, moves it to the archive of
// invalidated memories and back, and queues the consolidation, relinking and refreshes that follow.
package curation

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/documents/history"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/memories"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/embed"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entities"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
	"github.com/nkopylov/hindsight-go-port/internal/retain/links"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

const (
	stateValid       = "valid"
	stateInvalidated = "invalidated"
)

// Embed embeds document texts.
type Embed func(ctx context.Context, texts []string) ([][]float64, error)

// Service curates the memories of the engine's banks.
type Service struct {
	e        *engine.Engine
	mem      *memories.Service
	store    *pg.Store
	resolver *entities.Resolver
	embed    Embed
}

func New(e *engine.Engine, b *banks.Service, embed Embed) *Service {
	return &Service{e: e, mem: memories.New(e, b), store: pg.New(e.Names), resolver: entities.NewResolver(e), embed: embed}
}

// Update is one curation request; a nil field is left as it is. "" clears Context and the dates.
// Entities replaces the memory's entities (empty, not nil, detaches them all); ExactEntities takes
// their names literally instead of resolving them against the bank.
type Update struct {
	Text, Context                           *string
	OccurredStart, OccurredEnd, MentionedAt *string
	FactType                                *string
	Entities                                []string
	ExactEntities                           bool
	State, Reason                           *string
}

func (u Update) edits() bool {
	return u.Text != nil || u.Context != nil || u.OccurredStart != nil || u.OccurredEnd != nil || u.MentionedAt != nil ||
		u.FactType != nil || u.Entities != nil
}

// fields are the values a memory's embedded text is built from.
type fields struct {
	text                                    string
	occurredStart, occurredEnd, mentionedAt *pyiso.Zoned
	names                                   []string
}

type editPlan struct {
	fields
	context    *string
	factType   string
	eventDate  *time.Time
	resolution *entities.Resolution // nil: the entities stay
	entityIDs  []string
	embedding  string
}

type revertPlan struct {
	fields
	embedding string
}

func valueError(format string, args ...any) error {
	return &engine.ErrValue{Msg: fmt.Sprintf(format, args...)}
}

func zoned(t *time.Time) *pyiso.Zoned {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &pyiso.Zoned{DateTime: pyiso.DateTime{Year: u.Year(), Month: int(u.Month()), Day: u.Day(), Hour: u.Hour(),
		Minute: u.Minute(), Second: u.Second(), Microsecond: u.Nanosecond() / 1000, Aware: true}}
}

func instant(z *pyiso.Zoned) *time.Time {
	if z == nil {
		return nil
	}
	t := z.Time()
	return &t
}

// editDate is the date an edit asks for: cur when v is nil, none for "", a naive one read as UTC.
func editDate(v *string, cur *time.Time) (*pyiso.Zoned, error) {
	if v == nil {
		return zoned(cur), nil
	}
	if *v == "" {
		return nil, nil
	}
	d, err := pyiso.FromISOFormat(*v)
	if err != nil {
		return nil, valueError("%s", err.Error())
	}
	if pyiso.IsPlaceholderDate(d) {
		return nil, valueError("Date year %d is a placeholder, not a date; send '' to clear it.", d.Year)
	}
	d.Aware = true
	return &pyiso.Zoned{DateTime: d}, nil
}

// entityNames are the stripped, non-blank names, case-insensitive repeats dropped.
func entityNames(names []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, n := range names {
		n = pyfmt.Strip(n)
		if l := pyfmt.Lower(n); n != "" && !seen[l] {
			seen[l] = true
			out = append(out, n)
		}
	}
	return out
}

func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	return s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

func (s *Service) reembed(ctx context.Context, f fields) (string, error) {
	vecs, err := s.embed(ctx, []string{embed.AugmentText(extract.ExtractedFact{FactText: f.text, Entities: f.names,
		OccurredStart: f.occurredStart, OccurredEnd: f.occurredEnd, MentionedAt: f.mentionedAt})})
	if err != nil {
		return "", err
	}
	v := make([]float32, len(vecs[0]))
	for i, x := range vecs[0] {
		v[i] = float32(x)
	}
	return embed.ToPgvector(v), nil
}

func (s *Service) load(ctx context.Context, c *tx.Conn, bankID, unitID string) (live *pg.StoredMemory, archived *pg.ArchivedMemory, err error) {
	rows, err := s.store.GetMemories(ctx, c, bankID, []string{unitID})
	if err != nil {
		return nil, nil, err
	}
	if len(rows) > 0 {
		return &rows[0], nil, nil
	}
	archived, err = s.store.GetArchivedMemory(ctx, c, bankID, unitID)
	return nil, archived, err
}

func (s *Service) linkedNames(ctx context.Context, c *tx.Conn, unitID string) ([]string, error) {
	m, err := s.store.RecallEntityMap(ctx, c, []string{unitID})
	if err != nil {
		return nil, err
	}
	names := make([]string, len(m[unitID]))
	for i, e := range m[unitID] {
		names[i] = e.CanonicalName
	}
	return names, nil
}

// run is the state of one Update call.
type run struct {
	scope    engine.Scope
	s        *Service
	bankID   string
	memoryID string // as the caller wrote it
	id       uuid.UUID
	u        Update
	names    []string // nil: the entities stay
	labels   *entitylabels.Config

	edit       *editPlan
	revert     *revertPlan
	invalidate bool
	relabel    bool
	stats      entities.Stats
	resolved   bool // entities may have been created outside the write transaction

	documentID  *string
	edited      bool
	action      history.Kind
	consolidate bool
	relabeled   bool
	submitted   bool // a consolidation was queued
	changes     *history.ObservationChanges
}

// Update applies u to a world or experience fact and returns its detail view, or nil when the bank
// has no such memory, live or archived. Entities and embeddings are made before the one write
// transaction, so a slow embedder holds no connection.
func (s *Service) Update(ctx context.Context, rc *engine.RequestContext, bankID, memoryID string, u Update) (*pyjson.OrderedMap, error) {
	id, ok := operations.ParseUUID(memoryID)
	if !ok {
		return nil, valueError("Invalid memory_id: '%s' is not a valid UUID", memoryID)
	}
	if u.State != nil && *u.State != stateValid && *u.State != stateInvalidated {
		return nil, valueError("Invalid state '%s': expected 'valid' or 'invalidated'.", *u.State)
	}
	if u.Text != nil && pyfmt.Strip(*u.Text) == "" {
		return nil, valueError("text must not be empty.")
	}
	if u.FactType != nil && *u.FactType != "world" && *u.FactType != "experience" {
		return nil, valueError("Invalid fact_type '%s': expected 'world' or 'experience'.", *u.FactType)
	}
	r := &run{s: s, bankID: bankID, memoryID: memoryID, id: id, u: u, changes: history.NewObservationChanges()}
	if u.Entities != nil {
		r.names = entityNames(u.Entities)
	}
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.UpdateMemoryUnit)
	if err != nil {
		return nil, err
	}
	if err := s.e.Ask(ctx, "memory_update", func(v plugin.OperationValidator) error {
		return v.ValidateMemoryUpdate(ctx, &plugin.MemoryUpdateRequest{By: engine.Actor(ctx, rc), Bank: bankID, Memory: memoryID,
			Text: u.Text, State: u.State, EditsFields: u.edits()})
	}); err != nil {
		return nil, err
	}
	ctx = llm.WithBankID(ctx, &bankID)
	if r.names != nil {
		cfg, err := s.e.Resolver.Resolve(ctx, bankID, true)
		if err != nil {
			return nil, err
		}
		if v := cfg.Get("entity_labels"); pyval.Truthy(v) {
			if r.labels, err = entitylabels.Parse(v); err != nil {
				return nil, err
			}
		}
	}
	r.scope = scope
	found, err := r.plan(ctx)
	if err != nil || !found {
		return nil, err
	}
	if r.edit != nil {
		if r.edit.embedding, err = s.reembed(ctx, r.edit.fields); err != nil {
			return nil, err
		}
	}
	if r.revert != nil {
		if r.revert.embedding, err = s.reembed(ctx, r.revert.fields); err != nil {
			return nil, err
		}
	}
	found, err = r.write(ctx)
	if r.resolved && (!r.edited || err != nil) {
		if _, serr := submit.GraphMaintenance(ctx, s.e, rc, bankID, nil, true); serr != nil {
			slog.WarnContext(ctx, fmt.Sprintf("Failed to submit orphan-entity cleanup after a failed edit in bank %s: %v", bankID, serr))
		}
	}
	if err != nil || !found {
		return nil, err
	}
	if r.consolidate {
		if err := r.follow(ctx, rc); err != nil {
			return nil, err
		}
	}
	r.tell(ctx, rc)
	return s.mem.Get(ctx, rc, bankID, memoryID)
}

// plan reads the memory, resolves the new entities and decides what to write; false when there is
// no such memory. Entities it creates are committed at once.
func (r *run) plan(ctx context.Context) (bool, error) {
	s := r.s
	c, err := s.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer c.Release()
	if err := s.store.CheckMemoryWrite(ctx, c.Conn, r.scope, r.bankID, r.id.String()); err != nil {
		return false, err
	}
	live, archived, err := s.load(ctx, c.Conn, r.bankID, r.id.String())
	if err != nil || live == nil && archived == nil {
		return false, err
	}
	factType := ""
	if live != nil {
		factType = live.FactType
	} else {
		factType = archived.FactType
	}
	if factType != "experience" && factType != "world" {
		return false, valueError("Memory '%s' is a %s; only world/experience facts can be "+
			"curated. Observations are derived and regenerate from their sources.", r.memoryID, factType)
	}
	if r.u.edits() {
		if live == nil {
			return false, valueError("Cannot edit an invalidated memory; revert it to 'valid' first.")
		}
		if r.edit, err = r.planEdit(ctx, c.Conn, live); err != nil {
			return false, err
		}
	}
	if r.u.State == nil {
		return true, nil
	}
	switch {
	case *r.u.State == stateInvalidated && live != nil:
		r.invalidate = true
	case *r.u.State == stateInvalidated && r.u.Reason != nil:
		r.relabel = true
	case *r.u.State == stateValid && archived != nil:
		names, err := s.store.EntityNamesByID(ctx, c.Conn, r.bankID, archived.EntityIDs)
		if err != nil {
			return false, err
		}
		r.revert = &revertPlan{fields: fields{text: archived.Text, occurredStart: zoned(archived.OccurredStart),
			occurredEnd: zoned(archived.OccurredEnd), mentionedAt: zoned(archived.MentionedAt), names: names}}
	}
	return true, nil
}

func (r *run) planEdit(ctx context.Context, c *tx.Conn, live *pg.StoredMemory) (*editPlan, error) {
	u, s := r.u, r.s
	p := &editPlan{fields: fields{text: live.Text}, context: live.Context, factType: live.FactType, eventDate: live.EventDate}
	if u.Text != nil {
		p.text = *u.Text
	}
	if u.Context != nil {
		p.context = nil
		if *u.Context != "" {
			p.context = u.Context
		}
	}
	if u.FactType != nil {
		p.factType = *u.FactType
	}
	var err error
	if p.occurredStart, err = editDate(u.OccurredStart, live.OccurredStart); err != nil {
		return nil, err
	}
	if p.occurredEnd, err = editDate(u.OccurredEnd, live.OccurredEnd); err != nil {
		return nil, err
	}
	if p.mentionedAt, err = editDate(u.MentionedAt, live.MentionedAt); err != nil {
		return nil, err
	}
	date := p.occurredStart
	if date == nil {
		date = p.mentionedAt
	}
	if u.OccurredStart != nil || u.MentionedAt != nil {
		p.eventDate = instant(date)
	}
	if r.names == nil {
		p.names, err = s.linkedNames(ctx, c, r.id.String())
		return p, err
	}
	wanted := make([]entities.Entity, len(r.names))
	for i, n := range r.names {
		wanted[i] = entities.Entity{Text: n, Type: entities.DefaultType, Resolve: !u.ExactEntities}
	}
	r.resolved = true
	if p.resolution, err = s.resolver.ResolveEntitiesOnly(ctx, c, r.bankID, []string{r.id.String()}, []*pyiso.Zoned{date},
		[][]entities.Entity{wanted}, r.labels, &r.stats); err != nil {
		return nil, err
	}
	p.entityIDs = p.resolution.UnitToEntityIDs[r.id.String()]
	p.names, err = s.store.EntityNamesByID(ctx, c, r.bankID, p.entityIDs)
	return p, err
}

func (r *run) textSearch() pg.TextSearch {
	st := &r.s.e.Config.Static
	return pg.TextSearch{Extension: st.TextSearchExtension, NativeLanguage: st.TextSearchExtensionNativeLanguage}
}

// write makes every visible change in one transaction, against the memory as it is now; false when
// it is gone.
func (r *run) write(ctx context.Context) (bool, error) {
	s := r.s
	c, err := s.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer c.Release()
	found := false
	err = c.Transaction(ctx, func(ctx context.Context) error {
		if r.invalidate {
			if _, err := c.Exec(ctx, "SELECT bank_id FROM "+s.e.Names.Table(ctx, "banks")+" WHERE bank_id = $1 FOR NO KEY UPDATE", r.bankID); err != nil {
				return err
			}
		}
		live, archived, err := s.load(ctx, c.Conn, r.bankID, r.id.String())
		if err != nil || live == nil && archived == nil {
			return err
		}
		found = true
		if live != nil {
			r.documentID = live.DocumentID
		} else {
			r.documentID = archived.DocumentID
		}
		if r.edit != nil && live != nil {
			if err := r.writeEdit(ctx, c.Conn); err != nil {
				return err
			}
		}
		switch {
		case r.invalidate && live != nil:
			return r.writeInvalidation(ctx, c.Conn)
		case r.relabel && archived != nil:
			r.relabeled = true
			return s.store.SetInvalidationReason(ctx, c.Conn, r.bankID, r.id.String(), *r.u.Reason)
		case r.revert != nil && archived != nil:
			return r.writeRevert(ctx, c.Conn)
		}
		return nil
	})
	return found, err
}

func (r *run) sweep(ctx context.Context, c *tx.Conn) error {
	_, err := r.s.store.DeleteStaleObservationsForMemories(ctx, c, r.bankID, []uuid.UUID{r.id}, r.changes)
	return err
}

// writeEdit sweeps the memory's observations before it takes the memory's row for the entity
// release, and again after the edit for an observation inserted meanwhile.
func (r *run) writeEdit(ctx context.Context, c *tx.Conn) error {
	s, p := r.s, r.edit
	unitID := r.id.String()
	if err := r.sweep(ctx, c); err != nil {
		return err
	}
	if p.resolution != nil {
		if _, err := s.store.EnqueueEntityPruneCandidates(ctx, c, r.bankID, []uuid.UUID{r.id}); err != nil {
			return err
		}
		if err := s.store.ClearUnitEntities(ctx, c, unitID); err != nil {
			return err
		}
		if len(p.entityIDs) > 0 {
			if err := r.linkEntities(ctx, c); err != nil {
				return err
			}
		}
	} else {
		names, err := s.linkedNames(ctx, c, unitID)
		if err != nil {
			return err
		}
		if !slices.Equal(names, p.names) {
			p.names = names
			if p.embedding, err = s.reembed(ctx, p.fields); err != nil {
				return err
			}
		}
	}
	if _, err := s.store.EnqueueRelinkVictims(ctx, c, r.bankID, []uuid.UUID{r.id}, true); err != nil {
		return err
	}
	if err := s.store.ApplyEdit(ctx, c, r.bankID, r.id, pg.MemoryEdit{Text: p.text, Context: p.context, FactType: p.factType,
		OccurredStart: instant(p.occurredStart), OccurredEnd: instant(p.occurredEnd), EventDate: p.eventDate,
		MentionedAt: instant(p.mentionedAt), Embedding: p.embedding}, r.textSearch()); err != nil {
		return err
	}
	if err := r.sweep(ctx, c); err != nil {
		return err
	}
	r.edited, r.consolidate, r.action = true, true, history.KindFactEdited
	return nil
}

func (r *run) linkEntities(ctx context.Context, c *tx.Conn) error {
	p, res := r.edit, r.s.resolver
	if err := res.ReassertEntitiesBatch(ctx, c, r.bankID, p.resolution.Resolved); err != nil {
		return err
	}
	date := p.occurredStart
	if date == nil {
		date = p.mentionedAt
	}
	postings := make([]entities.UnitEntity, len(p.entityIDs))
	for i, id := range p.entityIDs {
		postings[i] = entities.UnitEntity{UnitID: r.id.String(), EntityID: id, EventDate: date}
	}
	if err := res.LinkUnitsToEntitiesBatch(ctx, c, postings, &r.stats); err != nil {
		return err
	}
	return res.FlushPendingStats(ctx, c, &r.stats)
}

func (r *run) writeInvalidation(ctx context.Context, c *tx.Conn) error {
	s, ids := r.s, []uuid.UUID{r.id}
	if err := r.sweep(ctx, c); err != nil {
		return err
	}
	if _, err := s.store.EnqueueRelinkVictims(ctx, c, r.bankID, ids, false); err != nil {
		return err
	}
	if _, err := s.store.EnqueueEntityPruneCandidates(ctx, c, r.bankID, ids); err != nil {
		return err
	}
	if _, err := s.store.InvalidateMemory(ctx, c, r.bankID, r.id.String(), r.u.Reason); err != nil {
		return err
	}
	if err := r.sweep(ctx, c); err != nil {
		return err
	}
	r.consolidate, r.action = true, history.KindFactInvalidated
	return nil
}

func (r *run) writeRevert(ctx context.Context, c *tx.Conn) error {
	s, p := r.s, r.revert
	unitID := r.id.String()
	r.consolidate = true
	m, err := s.store.RestoreMemory(ctx, c, r.bankID, unitID, r.textSearch(), func(ctx context.Context, c *tx.Conn, causal []pg.CausalLink) error {
		l := make([]links.Link, len(causal))
		for i, x := range causal {
			l[i] = links.Link{From: x.From, To: x.To, Type: x.Type, Weight: x.Weight}
		}
		return links.InsertLinks(ctx, s.store, c, l, r.bankID, links.InsertChunkSize)
	})
	if err != nil || m == nil {
		return err
	}
	names, err := s.linkedNames(ctx, c, unitID)
	if err != nil {
		return err
	}
	if !slices.Equal(names, p.names) {
		if p.embedding, err = s.reembed(ctx, fields{text: m.Text, occurredStart: zoned(m.OccurredStart),
			occurredEnd: zoned(m.OccurredEnd), mentionedAt: zoned(m.MentionedAt), names: names}); err != nil {
			return err
		}
	}
	if err := s.store.SetMemoryEmbedding(ctx, c, r.bankID, unitID, p.embedding); err != nil {
		return err
	}
	r.action = history.KindFactRestored
	return nil
}

// tell reports the change to the operation validator, if there was one.
func (r *run) tell(ctx context.Context, rc *engine.RequestContext) {
	res := &plugin.MemoryUpdateResult{By: engine.Actor(ctx, rc), Bank: r.bankID, Memory: r.memoryID, ConsolidationSubmitted: r.submitted}
	switch {
	case r.action == history.KindFactInvalidated:
		res.Action = "invalidate"
	case r.action == history.KindFactRestored:
		res.Action, res.ReembeddedText = "revert", r.revert.text
	case r.action == history.KindFactEdited:
		res.Action = "edit"
	case r.relabeled:
		res.Action = "reason"
	default:
		return
	}
	if r.edited {
		res.ReembeddedText = r.edit.text
	}
	r.s.e.Tell(ctx, "memory_update", func(v plugin.OperationValidator) error {
		if enc, err := tokenizer.Get(r.s.e.Config.Static.TokenizerEncoding); err == nil {
			res.ReembeddedTokens = enc.Count(res.ReembeddedText)
		}
		return v.OnMemoryUpdateComplete(ctx, res)
	})
}

// follow queues what a changed fact leaves to do: consolidation (carrying the document event), graph
// maintenance, and refreshes of mental models citing memories that are gone.
func (r *run) follow(ctx context.Context, rc *engine.RequestContext) error {
	e := r.s.e
	var events []history.Event
	if r.action != "" && r.documentID != nil && *r.documentID != "" {
		ev := history.NewEvent(e.Clock, *r.documentID, r.action)
		ev.FactID = &r.memoryID
		ev.ObservationsRemoved = history.SampleOf(r.changes.Removed.IDs())
		events = append(events, ev)
	}
	cfg, err := e.Resolver.Resolve(ctx, r.bankID, true)
	if err != nil {
		return err
	}
	if pyval.Truthy(cfg.Get("enable_auto_consolidation")) {
		op, err := submit.Consolidation(ctx, e, rc, r.bankID, submit.ConsolidationOptions{})
		if err != nil {
			slog.WarnContext(ctx, fmt.Sprintf("Failed to submit consolidation after curating memory in bank %s: %v", r.bankID, err))
		} else {
			r.submitted = true
			history.AppendOperationEvents(ctx, e, op.OperationID, events)
		}
	}
	if _, err := submit.GraphMaintenance(ctx, e, rc, r.bankID, nil, true); err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Failed to submit graph maintenance after curating memory in bank %s: %v", r.bankID, err))
	}
	submit.RefreshesForRetractedGrounding(ctx, e, rc, r.bankID)
	return nil
}
