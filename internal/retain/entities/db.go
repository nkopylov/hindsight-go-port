package entities

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// LookupTrigram is the only entity lookup strategy the port has (P2-DV-4).
const LookupTrigram = "trigram"

// Resolver resolves entity mentions against a bank's stored entities and writes the entities,
// unit postings and deferred stats of a retain.
type Resolver struct {
	PG            *pg.Store
	Clock         clock.Clock
	Lookup        string
	BatchSize     int
	MaxCandidates int
	MergeMin      float64
	Intrabatch    float64

	engine      *engine.Engine
	trgmChecked atomic.Bool
}

// NewResolver is the engine's resolver, configured from the static config.
func NewResolver(e *engine.Engine) *Resolver {
	s := &e.Config.Static
	return &Resolver{
		PG:            pg.New(e.Names),
		Clock:         e.Clock,
		Lookup:        s.RetainEntityLookup,
		BatchSize:     s.RetainEntityResolutionBatchSize,
		MaxCandidates: s.RetainEntityResolutionMaxCandidates,
		MergeMin:      s.EntityMergeMinSimilarity,
		Intrabatch:    s.EntityIntrabatchMergeSimilarity,
		engine:        e,
	}
}

// use runs f on c, or on a connection of its own when c is nil.
func (r *Resolver) use(ctx context.Context, c *tx.Conn, f func(c *tx.Conn) error) error {
	if c != nil {
		return f(c)
	}
	pc, err := r.engine.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer pc.Release()
	return f(pc.Conn)
}

func (r *Resolver) options(labels *entitylabels.Config) Options {
	o := Options{MaxCandidates: r.MaxCandidates, MergeMinSimilarity: r.MergeMin, IntrabatchMergeSimilarity: r.Intrabatch,
		Labels: labels, LabelsLookup: map[string]bool{}}
	if labels != nil {
		o.LabelsLookup = labels.Lookup()
	}
	return o
}

// Stats is one retain's deferred entity stats: a mention-count increment per resolved mention
// and the co-occurring pairs of its units, written by FlushPendingStats after the retain commits.
type Stats struct {
	mentions []Stat
	pairs    []cooccurrence
}

type cooccurrence struct {
	id1, id2  string
	eventDate *pyiso.Zoned
}

// Discard drops everything queued.
func (s *Stats) Discard() { s.mentions, s.pairs = nil, nil }

// ForgetMentions un-queues one mention increment per id in ids (the earliest queued ones).
func (s *Stats) ForgetMentions(ids []string) {
	left := map[string]int{}
	for _, id := range ids {
		left[id]++
	}
	kept := s.mentions[:0]
	for _, st := range s.mentions {
		if left[st.EntityID] > 0 {
			left[st.EntityID]--
			continue
		}
		kept = append(kept, st)
	}
	s.mentions = kept
}

type pgWriter struct {
	r    *Resolver
	c    *tx.Conn
	bank string
}

func (w pgWriter) BulkInsertEntities(ctx context.Context, names []string, dates []*pyiso.Zoned, kinds []string) (map[string]string, error) {
	ts := make([]*time.Time, len(dates))
	for i, d := range dates {
		if d != nil {
			t := d.Time()
			ts[i] = &t
		}
	}
	var out map[string]string
	err := w.r.use(ctx, w.c, func(c *tx.Conn) (err error) {
		out, err = w.r.PG.BulkInsertEntities(ctx, c, w.bank, names, ts, kinds)
		return err
	})
	return out, err
}

func (w pgWriter) FetchMissingEntityIDs(ctx context.Context, names []string) ([]MissingRow, error) {
	var rows []pg.MissingEntity
	err := w.r.use(ctx, w.c, func(c *tx.Conn) (err error) {
		rows, err = w.r.PG.FetchMissingEntityIDs(ctx, c, w.bank, names)
		return err
	})
	if err != nil {
		return nil, err
	}
	out := make([]MissingRow, len(rows))
	for i, m := range rows {
		in := m.InputName
		out[i] = MissingRow{ID: m.ID, CanonicalName: m.CanonicalName, NameLower: m.NameLower, InputName: &in}
	}
	return out, nil
}

func utcZoned(t time.Time) pyiso.Zoned {
	t = t.UTC()
	return pyiso.Zoned{DateTime: pyiso.DateTime{
		Year: t.Year(), Month: int(t.Month()), Day: t.Day(), Hour: t.Hour(), Minute: t.Minute(), Second: t.Second(),
		Microsecond: t.Nanosecond() / 1000, Aware: true,
	}}
}

// ResolveEntitiesBatch resolves each mention to an entity (in input order), creating the ones
// that match nothing, and queues one mention stat per mention on stats. c may be nil: each
// database step then takes a connection of its own.
func (r *Resolver) ResolveEntitiesBatch(ctx context.Context, c *tx.Conn, bankID string, mentions []Mention, labels *entitylabels.Config, stats *Stats) ([]Resolved, error) {
	if len(mentions) == 0 {
		return []Resolved{}, nil
	}
	opts := r.options(labels)
	candidates := map[string][]Candidate{}
	var cooc CooccurrenceIndex
	if slices.ContainsFunc(mentions, func(m Mention) bool { return m.Resolve }) {
		if r.Lookup != LookupTrigram {
			return nil, fmt.Errorf("entity lookup %q is not supported, only %q (P2-DV-4)", r.Lookup, LookupTrigram)
		}
		if !r.trgmChecked.Swap(true) {
			var has bool
			if err := r.use(ctx, c, func(c *tx.Conn) (err error) { has, err = r.PG.HasPgTrgm(ctx, c); return err }); err != nil {
				return nil, err
			}
			if !has {
				return nil, fmt.Errorf("the pg_trgm extension is not installed; the trigram entity lookup needs it (P2-DV-4)")
			}
		}
		var err error
		if candidates, cooc, err = r.probe(ctx, c, bankID, mentions, opts); err != nil {
			return nil, err
		}
	}
	resolved, pending, err := ResolveFromCandidates(ctx, pgWriter{r, c, bankID}, mentions, candidates, cooc, opts)
	if err != nil {
		return nil, err
	}
	stats.mentions = append(stats.mentions, pending...)
	return resolved, nil
}

func chunked(values []string, size int) [][]string {
	var out [][]string
	for i := 0; i < len(values); i += size {
		out = append(out, values[i:min(i+size, len(values))])
	}
	return out
}

func (r *Resolver) probe(ctx context.Context, c *tx.Conn, bankID string, mentions []Mention, opts Options) (map[string][]Candidate, CooccurrenceIndex, error) {
	var texts []string
	seen := map[string]bool{}
	for _, m := range mentions {
		if !seen[m.Text] {
			seen[m.Text] = true
			texts = append(texts, m.Text)
		}
	}
	slices.Sort(texts)
	// Every text is looked up by exact name first; a regular text's hit is final (an identical
	// name scores 1.0) and label texts never go further.
	var exact, probed []pg.EntityCandidate
	exactTexts := map[string]bool{}
	err := r.use(ctx, c, func(c *tx.Conn) error {
		for _, batch := range chunked(texts, r.BatchSize) {
			got, err := r.PG.ProbeExactEntities(ctx, c, bankID, batch)
			if err != nil {
				return err
			}
			for _, row := range got {
				if opts.isLabel(row.QueryText) || row.EntityKind != KindLabel {
					exact = append(exact, row)
					exactTexts[row.QueryText] = true
				}
			}
		}
		var fuzzyTexts []string
		for _, t := range texts {
			if !opts.isLabel(t) && !exactTexts[t] {
				fuzzyTexts = append(fuzzyTexts, t)
			}
		}
		for _, batch := range chunked(fuzzyTexts, r.BatchSize) {
			got, err := r.PG.ProbeTrigramEntities(ctx, c, bankID, batch, r.MaxCandidates)
			if err != nil {
				return err
			}
			probed = append(probed, got...)
		}
		return nil
	})
	if err != nil {
		return nil, CooccurrenceIndex{}, err
	}
	candidates := map[string][]Candidate{}
	for _, row := range slices.Concat(exact, probed) {
		cand := Candidate{ID: row.ID, CanonicalName: row.CanonicalName}
		if row.LastSeen != nil {
			z := utcZoned(*row.LastSeen)
			cand.LastSeen = &z
		}
		if row.MentionCount != nil {
			cand.MentionCount = *row.MentionCount
		}
		candidates[row.QueryText] = append(candidates[row.QueryText], cand)
	}
	if len(probed) == 0 {
		return candidates, CooccurrenceIndex{}, nil
	}
	// Co-occurrence is read for the probed candidates, plus an exact hit an undecided mention
	// names as nearby (its degree damps its vote).
	nearbyOfUndecided := map[string]bool{}
	for _, m := range mentions {
		if !exactTexts[m.Text] {
			for _, n := range m.Nearby {
				nearbyOfUndecided[pyfmt.Lower(n.Text)] = true
			}
		}
	}
	idToName := map[string]string{}
	var ids []string
	fetch := func(row pg.EntityCandidate) {
		if _, ok := idToName[row.ID]; !ok {
			ids = append(ids, row.ID)
		}
		idToName[row.ID] = pyfmt.Lower(row.CanonicalName)
	}
	for _, row := range probed {
		fetch(row)
	}
	for _, row := range exact {
		if nearbyOfUndecided[pyfmt.Lower(row.CanonicalName)] {
			fetch(row)
		}
	}
	slices.Sort(ids)
	var pairs [][2]string
	err = r.use(ctx, c, func(c *tx.Conn) (err error) {
		pairs, err = r.PG.EntityCooccurrencePairs(ctx, c, ids)
		return err
	})
	if err != nil {
		return nil, CooccurrenceIndex{}, err
	}
	return candidates, BuildCooccurrenceIndex(pairs, idToName), nil
}

// ReassertEntitiesBatch locks the resolved entities that still exist and re-creates the ones
// deleted since resolution, before their units are linked.
func (r *Resolver) ReassertEntitiesBatch(ctx context.Context, c *tx.Conn, bankID string, resolved []Resolved) error {
	sorted := slices.Clone(resolved)
	slices.SortStableFunc(sorted, func(a, b Resolved) int { return strings.Compare(a.EntityID, b.EntityID) })
	var ids, names, kinds []string
	for i, e := range sorted {
		if i > 0 && e.EntityID == sorted[i-1].EntityID {
			continue
		}
		ids, names, kinds = append(ids, e.EntityID), append(names, e.CanonicalName), append(kinds, e.EntityKind)
	}
	if len(ids) == 0 {
		return nil
	}
	return r.PG.BulkReassertEntities(ctx, c, bankID, ids, names, kinds)
}

// UnitEntity is a unit's posting of an entity; EventDate is the unit's date when known.
type UnitEntity struct {
	UnitID, EntityID string
	EventDate        *pyiso.Zoned
}

func laterDate(a, b *pyiso.Zoned) (*pyiso.Zoned, error) {
	if a == nil {
		return b, nil
	}
	if b == nil {
		return a, nil
	}
	cmp, err := a.Compare(*b)
	if err != nil {
		return nil, err
	}
	if cmp > 0 {
		return a, nil
	}
	return b, nil
}

// LinkUnitsToEntitiesBatch writes the unit_entities postings in (unit, entity) order and queues
// on stats every pair of distinct entities sharing a unit, dated with the latest of their units'
// first known dates. c may be nil: the insert then takes a connection of its own.
func (r *Resolver) LinkUnitsToEntitiesBatch(ctx context.Context, c *tx.Conn, pairs []UnitEntity, stats *Stats) error {
	if len(pairs) == 0 {
		return nil
	}
	sorted := slices.Clone(pairs)
	slices.SortStableFunc(sorted, func(a, b UnitEntity) int {
		if c := strings.Compare(a.UnitID, b.UnitID); c != 0 {
			return c
		}
		return strings.Compare(a.EntityID, b.EntityID)
	})
	unitIDs := make([]string, len(sorted))
	entityIDs := make([]string, len(sorted))
	for i, p := range sorted {
		unitIDs[i], entityIDs[i] = p.UnitID, p.EntityID
	}
	if err := r.use(ctx, c, func(c *tx.Conn) error { return r.PG.BulkInsertUnitEntities(ctx, c, unitIDs, entityIDs) }); err != nil {
		return err
	}

	var units []string
	entitiesOf := map[string][]string{}
	dateOf := map[string]*pyiso.Zoned{}
	for _, p := range pairs {
		if _, ok := entitiesOf[p.UnitID]; !ok {
			units = append(units, p.UnitID)
		}
		if !slices.Contains(entitiesOf[p.UnitID], p.EntityID) {
			entitiesOf[p.UnitID] = append(entitiesOf[p.UnitID], p.EntityID)
		}
		if p.EventDate != nil && dateOf[p.UnitID] == nil {
			dateOf[p.UnitID] = p.EventDate
		}
	}
	type key struct{ a, b string }
	var order []key
	dates := map[key]*pyiso.Zoned{}
	for _, u := range units {
		ids := entitiesOf[u]
		for i, a := range ids {
			for _, b := range ids[i+1:] {
				k := key{min(a, b), max(a, b)}
				prev, ok := dates[k]
				if !ok {
					order = append(order, k)
					dates[k] = dateOf[u]
					continue
				}
				later, err := laterDate(prev, dateOf[u])
				if err != nil {
					return err
				}
				dates[k] = later
			}
		}
	}
	for _, k := range order {
		stats.pairs = append(stats.pairs, cooccurrence{id1: k.a, id2: k.b, eventDate: dates[k]})
	}
	return nil
}

// FlushPendingStats writes and clears what stats queued: per entity the mention count and the
// latest date, per pair the count and latest co-occurrence time (now when no unit had a date).
// c may be nil: the flush then takes a connection of its own.
func (r *Resolver) FlushPendingStats(ctx context.Context, c *tx.Conn, stats *Stats) error {
	mentions, pairs := stats.mentions, stats.pairs
	stats.Discard()
	if len(mentions) == 0 && len(pairs) == 0 {
		return nil
	}
	var mentionRows []pg.EntityMentionStat
	if len(mentions) > 0 {
		type agg struct {
			count int
			max   *pyiso.Zoned
		}
		by := map[string]*agg{}
		for _, s := range mentions {
			a := by[s.EntityID]
			if a == nil {
				a = &agg{}
				by[s.EntityID] = a
			}
			a.count++
			if s.EventDate != nil {
				if a.max == nil {
					a.max = s.EventDate
				} else if cmp, err := a.max.Compare(*s.EventDate); err != nil {
					return err
				} else if cmp < 0 {
					a.max = s.EventDate
				}
			}
		}
		for id, a := range by {
			row := pg.EntityMentionStat{EntityID: id, Count: a.count}
			if a.max != nil {
				t := a.max.Time()
				row.MaxDate = &t
			}
			mentionRows = append(mentionRows, row)
		}
		slices.SortFunc(mentionRows, func(a, b pg.EntityMentionStat) int { return strings.Compare(a.EntityID, b.EntityID) })
	}
	var pairRows []pg.EntityCooccurrenceStat
	if len(pairs) > 0 {
		type pk struct{ a, b string }
		type agg struct {
			count int
			date  *pyiso.Zoned
		}
		by := map[pk]*agg{}
		for _, p := range pairs {
			k := pk{p.id1, p.id2}
			a := by[k]
			if a == nil {
				a = &agg{}
				by[k] = a
			}
			a.count++
			later, err := laterDate(a.date, p.eventDate)
			if err != nil {
				return err
			}
			a.date = later
		}
		now := r.Clock.Now().UTC()
		for k, a := range by {
			row := pg.EntityCooccurrenceStat{EntityID1: k.a, EntityID2: k.b, Count: a.count, LastCooccurred: now}
			if a.date != nil {
				row.LastCooccurred = a.date.Time()
			}
			pairRows = append(pairRows, row)
		}
		slices.SortFunc(pairRows, func(a, b pg.EntityCooccurrenceStat) int {
			if c := strings.Compare(a.EntityID1, b.EntityID1); c != 0 {
				return c
			}
			return strings.Compare(a.EntityID2, b.EntityID2)
		})
	}
	lockSet := map[string]bool{}
	for _, m := range mentionRows {
		lockSet[m.EntityID] = true
	}
	for _, p := range pairRows {
		lockSet[p.EntityID1], lockSet[p.EntityID2] = true, true
	}
	toLock := slices.Sorted(maps.Keys(lockSet))
	return r.use(ctx, c, func(c *tx.Conn) error {
		return c.Transaction(ctx, func(ctx context.Context) error {
			// Every entity this flush touches, locked in one ascending pass before the writes.
			for start := 0; start < len(toLock); start += 1000 {
				if err := r.PG.LockEntitiesForUpdate(ctx, c, toLock[start:min(start+1000, len(toLock))]); err != nil {
					return err
				}
			}
			if len(mentionRows) > 0 {
				if err := r.PG.FlushEntityMentionStats(ctx, c, mentionRows); err != nil {
					return err
				}
			}
			if len(pairRows) > 0 {
				return r.PG.FlushEntityCooccurrences(ctx, c, pairRows)
			}
			return nil
		})
	})
}

// Resolution is the entity half of a retain's first phase: the resolved entity of every flat
// mention, the unit each mention belongs to, and each unit's entity ids in mention order.
type Resolution struct {
	Resolved        []Resolved
	EntityToUnit    []UnitRef
	UnitToEntityIDs map[string][]string
}

// ResolveEntitiesOnly runs the entity intake over the facts' entity lists and resolves the
// resulting mentions; unitIDs may be placeholders the caller remaps after the facts are stored.
func (r *Resolver) ResolveEntitiesOnly(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string, factDates []*pyiso.Zoned, perFact [][]Entity, labels *entitylabels.Config, stats *Stats) (*Resolution, error) {
	flat, _, refs := PrepareForResolution(unitIDs, factDates, perFact)
	if len(flat) == 0 {
		return &Resolution{Resolved: []Resolved{}, EntityToUnit: []UnitRef{}, UnitToEntityIDs: map[string][]string{}}, nil
	}
	resolved, err := r.ResolveEntitiesBatch(ctx, c, bankID, flat, labels, stats)
	if err != nil {
		return nil, err
	}
	byUnit := map[string][]string{}
	for i, ref := range refs {
		byUnit[ref.UnitID] = append(byUnit[ref.UnitID], resolved[i].EntityID)
	}
	return &Resolution{Resolved: resolved, EntityToUnit: refs, UnitToEntityIDs: byUnit}, nil
}
