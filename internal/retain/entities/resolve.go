package entities

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/difflib"
	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

const (
	// MergeThreshold is the rounded score at which a mention reuses its best candidate.
	MergeThreshold = 0.6
	// IdenticalTrigrams is the trigram similarity of two names that differ only in case,
	// punctuation or decoration.
	IdenticalTrigrams = 1.0

	KindRegular = "regular"
	KindLabel   = "label"
)

// Candidate is an existing entity the probe returned for a mention text, in probe order.
type Candidate struct {
	ID            string
	CanonicalName string
	LastSeen      *pyiso.Zoned
	MentionCount  int64
}

// Resolved is the entity a mention resolved to.
type Resolved struct {
	EntityID      string
	CanonicalName string
	EntityKind    string
}

// Stat is one mention's deferred stat update: mention_count + 1 and last_seen at least EventDate.
type Stat struct {
	EntityID  string
	EventDate *pyiso.Zoned
}

// CooccurrenceIndex is what scoring needs of the co-occurrence graph: per entity id the
// lowercased names of its partners among the candidates, and per lowercased candidate name how
// many distinct partners it has in all.
type CooccurrenceIndex struct {
	ByEntity     map[string]map[string]bool
	DegreeByName map[string]int
}

// BuildCooccurrenceIndex indexes co-occurrence rows (entity_id_1, entity_id_2) over the
// candidates idToName maps to lowercased names.
func BuildCooccurrenceIndex(rows [][2]string, idToName map[string]string) CooccurrenceIndex {
	idx := CooccurrenceIndex{ByEntity: map[string]map[string]bool{}, DegreeByName: map[string]int{}}
	neighbours := map[string]map[string]bool{}
	link := func(a, b string) {
		if neighbours[a] == nil {
			neighbours[a] = map[string]bool{}
		}
		neighbours[a][b] = true
		if idx.ByEntity[a] == nil {
			idx.ByEntity[a] = map[string]bool{}
		}
		if name, ok := idToName[b]; ok {
			idx.ByEntity[a][name] = true
		}
	}
	for _, r := range rows {
		link(r[0], r[1])
		link(r[1], r[0])
	}
	for id, name := range idToName {
		idx.DegreeByName[name] = max(idx.DegreeByName[name], len(neighbours[id]))
	}
	return idx
}

// MissingRow is an existing entity the fallback SELECT matched to a conflicting name.
type MissingRow struct {
	ID            string
	CanonicalName string
	NameLower     string
	InputName     *string
}

// Writer inserts the entities resolution creates.
type Writer interface {
	// BulkInsertEntities inserts names (ON CONFLICT DO NOTHING) and maps LOWER(canonical_name)
	// of each inserted row to its id.
	BulkInsertEntities(ctx context.Context, names []string, dates []*pyiso.Zoned, kinds []string) (map[string]string, error)
	// FetchMissingEntityIDs returns the existing rows whose lowercased name equals a name's.
	FetchMissingEntityIDs(ctx context.Context, names []string) ([]MissingRow, error)
}

// Options are the resolver settings scoring reads.
type Options struct {
	MaxCandidates             int
	MergeMinSimilarity        float64
	IntrabatchMergeSimilarity float64
	Labels                    *entitylabels.Config
	LabelsLookup              map[string]bool
}

func (o Options) isLabel(text string) bool {
	return o.Labels != nil && o.Labels.IsLabelEntity(text, o.LabelsLookup)
}

// RuntimeError is a mention that find-or-create left without an entity.
type RuntimeError struct{ Msg string }

func (e *RuntimeError) Error() string { return e.Msg }

func cheapRankLess(lower string, a, b Candidate) bool {
	ka, kb := pyfmt.Lower(a.CanonicalName) == lower, pyfmt.Lower(b.CanonicalName) == lower
	if ka != kb {
		return ka
	}
	n := utf8.RuneCountInString(lower)
	da := abs(utf8.RuneCountInString(pyfmt.Lower(a.CanonicalName)) - n)
	db := abs(utf8.RuneCountInString(pyfmt.Lower(b.CanonicalName)) - n)
	if da != db {
		return da < db
	}
	if a.MentionCount != b.MentionCount {
		return a.MentionCount > b.MentionCount
	}
	return a.CanonicalName < b.CanonicalName
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// neumaierSum is sum() of floats as CPython 3.12 computes it (compensated summation).
func neumaierSum(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s, c := xs[0], 0.0
	for _, x := range xs[1:] {
		t := s + x
		if math.Abs(s) >= math.Abs(x) {
			c += (s - t) + x
		} else {
			c += (x - t) + s
		}
		s = t
	}
	if c != 0 && !math.IsInf(c, 0) && !math.IsNaN(c) {
		s += c
	}
	return s
}

func cooccurrenceWeight(degree int) float64 { return 1.0 / math.Sqrt(float64(max(degree, 1))) }

func daysBetween(eventDate, lastSeen pyiso.Zoned) (float64, error) {
	if !eventDate.Aware {
		eventDate = eventDate.Replace(pyiso.UTC)
	}
	if !lastSeen.Aware {
		lastSeen = lastSeen.Replace(pyiso.UTC)
	}
	us, err := eventDate.SubMicros(lastSeen)
	if err != nil {
		return 0, err
	}
	return math.Abs(float64(us) / 1e6 / 86400), nil
}

type scorer struct {
	opts     Options
	trigrams map[string]tags.Trigrams
	cooc     map[string]map[string]bool
	degrees  map[string]int
}

func (s *scorer) best(m Mention, candidates []Candidate) (*Resolved, error) {
	lower := pyfmt.Lower(m.Text)
	nearbySet := map[string]bool{}
	for _, e := range m.Nearby {
		if e.Text != m.Text {
			nearbySet[pyfmt.Lower(e.Text)] = true
		}
	}
	nearby := make([]string, 0, len(nearbySet))
	for n := range nearbySet {
		nearby = append(nearby, n)
	}
	slices.Sort(nearby)
	weights := make(map[string]float64, len(nearby))
	for _, n := range nearby {
		d, ok := s.degrees[n]
		if !ok {
			d = 1
		}
		weights[n] = cooccurrenceWeight(d)
	}
	mentionTrigrams := tags.TrigramSet(lower)
	var best *Resolved
	bestScore := 0.0
	for _, c := range candidates {
		if s.opts.isLabel(c.CanonicalName) {
			continue
		}
		canonicalLower := pyfmt.Lower(c.CanonicalName)
		ct, ok := s.trigrams[c.CanonicalName]
		if !ok {
			ct = tags.TrigramSet(c.CanonicalName)
			s.trigrams[c.CanonicalName] = ct
		}
		sim := tags.TrigramSetSimilarity(mentionTrigrams, ct)
		if sim < s.opts.MergeMinSimilarity || !TokensAreCompatible(lower, canonicalLower) {
			continue
		}
		score := 1.0
		if sim < IdenticalTrigrams {
			score = 0.0
			score += difflib.Ratio(lower, canonicalLower) * 0.5
			if len(nearby) > 0 {
				co := s.cooc[c.ID]
				var matched []float64
				for _, n := range nearby {
					if co[n] {
						matched = append(matched, weights[n])
					}
				}
				score += (neumaierSum(matched) / float64(len(nearby))) * 0.3
			}
			if c.LastSeen != nil && m.EventDate != nil {
				days, err := daysBetween(*m.EventDate, *c.LastSeen)
				if err != nil {
					return nil, err
				}
				if days < 7 {
					score += math.Max(0, 1.0-days/7) * 0.2
				}
			}
		}
		if score > bestScore {
			bestScore = score
			best = &Resolved{EntityID: c.ID, CanonicalName: c.CanonicalName}
		}
	}
	rounded, err := pyfmt.RoundDigits(bestScore, 6)
	if err != nil {
		return nil, err
	}
	if rounded >= MergeThreshold && best != nil {
		return best, nil
	}
	return nil, nil
}

type nameGroup struct {
	key       string
	name      string
	eventDate *pyiso.Zoned
	isLabel   bool
	indices   []int
}

// ResolveFromCandidates resolves each mention against the candidates the probe returned for its
// text: literal mentions and mentions without candidates are created, label mentions reuse an
// exact case-insensitive match, and the rest reuse the best-scoring candidate when its rounded
// score reaches MergeThreshold. Names to create are clustered within the batch, inserted in
// lowercased-name order through w, and every mention queues one Stat (reused ones first).
func ResolveFromCandidates(ctx context.Context, w Writer, mentions []Mention, candidates map[string][]Candidate, cooc CooccurrenceIndex, opts Options) ([]Resolved, []Stat, error) {
	resolved := make([]*Resolved, len(mentions))
	var pending []Stat
	var toCreate []ToCreate
	sc := &scorer{opts: opts, trigrams: map[string]tags.Trigrams{}, cooc: cooc.ByEntity, degrees: cooc.DegreeByName}
	for idx, m := range mentions {
		lower := pyfmt.Lower(m.Text)
		cands := candidates[m.Text]
		if len(cands) > opts.MaxCandidates {
			cands = slices.Clone(cands)
			slices.SortStableFunc(cands, func(a, b Candidate) int {
				switch {
				case cheapRankLess(lower, a, b):
					return -1
				case cheapRankLess(lower, b, a):
					return 1
				}
				return 0
			})
			cands = cands[:max(opts.MaxCandidates, 0)]
		}
		isLabel := opts.isLabel(m.Text)
		if !m.Resolve || len(cands) == 0 {
			toCreate = append(toCreate, ToCreate{Idx: idx, Name: m.Text, EventDate: m.EventDate, IsLabel: isLabel, Resolve: m.Resolve})
			continue
		}
		if isLabel {
			found := false
			for _, c := range cands {
				if pyfmt.Lower(c.CanonicalName) == lower {
					resolved[idx] = &Resolved{EntityID: c.ID, CanonicalName: c.CanonicalName, EntityKind: KindLabel}
					pending = append(pending, Stat{EntityID: c.ID, EventDate: m.EventDate})
					found = true
					break
				}
			}
			if !found {
				toCreate = append(toCreate, ToCreate{Idx: idx, Name: m.Text, EventDate: m.EventDate, IsLabel: true, Resolve: true})
			}
			continue
		}
		best, err := sc.best(m, cands)
		if err != nil {
			return nil, nil, err
		}
		if best != nil {
			best.EntityKind = KindRegular
			resolved[idx] = best
			pending = append(pending, Stat{EntityID: best.EntityID, EventDate: m.EventDate})
			continue
		}
		toCreate = append(toCreate, ToCreate{Idx: idx, Name: m.Text, EventDate: m.EventDate, IsLabel: isLabel, Resolve: true})
	}
	if len(toCreate) > 0 {
		created, err := createEntities(ctx, w, toCreate, opts.IntrabatchMergeSimilarity, resolved)
		if err != nil {
			return nil, nil, err
		}
		pending = append(pending, created...)
	}
	var missing []string
	out := make([]Resolved, len(resolved))
	for i, r := range resolved {
		if r == nil {
			if len(missing) < 5 {
				missing = append(missing, fmt.Sprint(i))
			}
			continue
		}
		out[i] = *r
	}
	if len(missing) > 0 {
		n := 0
		for _, r := range resolved {
			if r == nil {
				n++
			}
		}
		return nil, nil, &RuntimeError{Msg: fmt.Sprintf(
			"Entity resolution produced no row for %d mention(s) (indices [%s]); refusing to link units to a missing parent.",
			n, strings.Join(missing, ", "))}
	}
	return out, pending, nil
}

func createEntities(ctx context.Context, w Writer, toCreate []ToCreate, threshold float64, resolved []*Resolved) ([]Stat, error) {
	canonicalBy := IntrabatchCanonicalMap(toCreate, threshold)
	groups := map[string]*nameGroup{}
	var keys []string
	for _, e := range toCreate {
		canonical, ok := canonicalBy[pyfmt.Lower(e.Name)]
		if !ok {
			canonical = e.Name
		}
		key := pyfmt.Lower(canonical)
		g := groups[key]
		if g == nil {
			g = &nameGroup{key: key, name: canonical, eventDate: e.EventDate, isLabel: e.IsLabel}
			groups[key] = g
			keys = append(keys, key)
		} else if e.EventDate != nil {
			earlier := g.eventDate == nil
			if !earlier {
				c, err := e.EventDate.Compare(*g.eventDate)
				if err != nil {
					return nil, err
				}
				earlier = c < 0
			}
			if earlier {
				g.eventDate = e.EventDate
			}
		}
		g.indices = append(g.indices, e.Idx)
	}
	slices.Sort(keys)
	names := make([]string, len(keys))
	dates := make([]*pyiso.Zoned, len(keys))
	kinds := make([]string, len(keys))
	canonicalByName := map[string]string{}
	for i, k := range keys {
		g := groups[k]
		names[i], dates[i], kinds[i] = g.name, g.eventDate, kindOf(g.isLabel)
		canonicalByName[k] = g.name
	}
	idByName, err := w.BulkInsertEntities(ctx, names, dates, kinds)
	if err != nil {
		return nil, err
	}
	var missingNames []string
	for _, k := range keys {
		if _, ok := idByName[k]; !ok {
			missingNames = append(missingNames, groups[k].name)
		}
	}
	if len(missingNames) > 0 {
		rows, err := w.FetchMissingEntityIDs(ctx, missingNames)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			idByName[r.NameLower] = r.ID
			canonicalByName[r.NameLower] = r.CanonicalName
			if r.InputName != nil {
				in := pyfmt.Lower(*r.InputName)
				idByName[in] = r.ID
				canonicalByName[in] = r.CanonicalName
			}
		}
	}
	var pending []Stat
	for _, k := range keys {
		g := groups[k]
		id := idByName[k]
		if id == "" {
			continue
		}
		name, ok := canonicalByName[k]
		if !ok {
			name = g.name
		}
		for _, idx := range g.indices {
			resolved[idx] = &Resolved{EntityID: id, CanonicalName: name, EntityKind: kindOf(g.isLabel)}
			pending = append(pending, Stat{EntityID: id, EventDate: g.eventDate})
		}
	}
	return pending, nil
}

func kindOf(isLabel bool) string {
	if isLabel {
		return KindLabel
	}
	return KindRegular
}
