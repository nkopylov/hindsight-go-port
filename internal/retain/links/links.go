// Package links builds the memory_links rows retain writes: temporal, causal and within-batch
// semantic links, the per-unit cap and the lock order of the bulk insert.
package links

import (
	"fmt"
	"math"
	"math/big"
	"slices"
	"sort"
	"time"
)

const (
	MaxTemporalLinksPerUnit = 20
	NilEntityUUID           = "00000000-0000-0000-0000-000000000000"
	TypeTemporal            = "temporal"
	TypeSemantic            = "semantic"
	CausedBy                = "caused_by"
	DefaultSemanticTopK     = 50
)

var (
	CanonicalCausalTypes = []string{CausedBy}
	LegacyCausalTypes    = []string{"causes", "enables", "prevents"}
)

// Link is one memory_links row: (from_unit_id, to_unit_id, link_type, weight, entity_id).
type Link struct {
	From     string
	To       string
	Type     string
	Weight   float64
	EntityID *string
}

// Unit is a freshly inserted unit as the temporal linker sees it. A nil EventDate is skipped.
type Unit struct {
	ID        string
	EventDate *time.Time
	FactType  string
}

// CausalRelation points from a fact to another fact of the same batch by index.
type CausalRelation struct {
	RelationType    string
	TargetFactIndex int
}

// pyStop resolves the stop bound of a Python slice [start:stop] over n items.
func pyStop(stop, n int) int {
	if stop < 0 {
		stop += n
	}
	return max(0, min(stop, n))
}

// CapPerUnit keeps the maxPerUnit heaviest links of each From unit; groups keep the order of
// their first link and ties keep input order.
func CapPerUnit(links []Link, maxPerUnit int) []Link {
	if len(links) == 0 {
		return links
	}
	var order []string
	groups := map[string][]Link{}
	for _, l := range links {
		if _, ok := groups[l.From]; !ok {
			order = append(order, l.From)
		}
		groups[l.From] = append(groups[l.From], l)
	}
	out := make([]Link, 0, len(links))
	for _, k := range order {
		g := groups[k]
		sort.SliceStable(g, func(i, j int) bool { return g[i].Weight > g[j].Weight })
		out = append(out, g[:pyStop(maxPerUnit, len(g))]...)
	}
	return out
}

type datedUnit struct {
	id string
	us int64
}

// WithinBatchTemporal links every unit to its nearest successors of the same fact type inside
// the window, both directions, at weight max(0.3, 1 - gap/window). Units with a repeated ID
// keep the first position and the last value.
func WithinBatchTemporal(units []Unit, windowHours, maxPerUnit int) []Link {
	pos := map[string]int{}
	var uniq []Unit
	for _, u := range units {
		if i, ok := pos[u.ID]; ok {
			uniq[i] = u
			continue
		}
		pos[u.ID] = len(uniq)
		uniq = append(uniq, u)
	}
	var typeOrder []string
	groups := map[string][]datedUnit{}
	for _, u := range uniq {
		if u.EventDate == nil {
			continue
		}
		if _, ok := groups[u.FactType]; !ok {
			typeOrder = append(typeOrder, u.FactType)
		}
		groups[u.FactType] = append(groups[u.FactType], datedUnit{u.ID, u.EventDate.UnixMicro()})
	}
	window := float64(windowHours)
	var links []Link
	for _, ft := range typeOrder {
		g := groups[ft]
		if len(g) < 2 {
			continue
		}
		sort.SliceStable(g, func(i, j int) bool { return g[i].us < g[j].us })
		for i, a := range g {
			stop := pyStop(i+1+maxPerUnit, len(g))
			for j := i + 1; j < stop; j++ {
				b := g[j]
				hours := microsToSeconds(b.us-a.us) / 3600
				if hours > window {
					break
				}
				weight := 0.3
				if w := 1.0 - hours/window; w > weight {
					weight = w
				}
				links = append(links,
					Link{From: a.id, To: b.id, Type: TypeTemporal, Weight: weight},
					Link{From: b.id, To: a.id, Type: TypeTemporal, Weight: weight})
			}
		}
	}
	return links
}

// microsToSeconds is us/1e6 correctly rounded, as an exact integer division would give it.
func microsToSeconds(us int64) float64 {
	const exact = 1 << 53
	if us > -exact && us < exact {
		return float64(us) / 1e6
	}
	f, _ := new(big.Rat).SetFrac(big.NewInt(us), big.NewInt(1_000_000)).Float64()
	return f
}

// LockOrderKey is the direction-normalised unique key every writer sorts links by.
func LockOrderKey(l Link) [4]string {
	low, high := l.From, l.To
	if high < low {
		low, high = high, low
	}
	entity := NilEntityUUID
	if l.EntityID != nil {
		entity = *l.EntityID
	}
	return [4]string{low, high, l.Type, entity}
}

// SortByLockOrder stably sorts links by LockOrderKey, the order of the bulk insert.
func SortByLockOrder(links []Link) {
	keys := make([][4]string, len(links))
	idx := make([]int, len(links))
	for i, l := range links {
		keys[i] = LockOrderKey(l)
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return slices.Compare(keys[idx[a]][:], keys[idx[b]][:]) < 0 })
	sorted := make([]Link, len(links))
	for i, k := range idx {
		sorted[i] = links[k]
	}
	copy(links, sorted)
}

// IndexError is raised when a fact with causal relations has no unit id.
type IndexError struct{ Index, Len int }

func (e *IndexError) Error() string {
	return fmt.Sprintf("list index out of range: fact %d of %d unit ids", e.Index, e.Len)
}

// CausalLinks turns per-fact causal relations into weight-1.0 links between the facts' units,
// skipping relation types outside allowed, targets outside the batch and self-links.
func CausalLinks(unitIDs []string, relationsPerFact [][]CausalRelation, allowed []string) ([]Link, error) {
	if len(unitIDs) == 0 || len(relationsPerFact) == 0 {
		return nil, nil
	}
	var links []Link
	for factIdx, rels := range relationsPerFact {
		if len(rels) == 0 {
			continue
		}
		if factIdx >= len(unitIDs) {
			return nil, &IndexError{Index: factIdx, Len: len(unitIDs)}
		}
		from := unitIDs[factIdx]
		for _, r := range rels {
			if !slices.Contains(allowed, r.RelationType) {
				continue
			}
			if r.TargetFactIndex < 0 || r.TargetFactIndex >= len(unitIDs) {
				continue
			}
			to := unitIDs[r.TargetFactIndex]
			if from == to {
				continue
			}
			links = append(links, Link{From: from, To: to, Type: r.RelationType, Weight: 1.0})
		}
	}
	return links, nil
}

// SemanticWithinBatch links each unit to its topK most cosine-similar units of the batch with
// similarity >= threshold, heaviest first, weight clamped to [0, 1]. Units with a zero or
// non-finite norm are neither sources nor targets. Computed in float64 (P2-DV-9).
func SemanticWithinBatch(unitIDs []string, embeddings [][]float32, topK int, threshold float64) []Link {
	n := len(unitIDs)
	if n < 2 {
		return nil
	}
	norm := make([][]float64, n)
	for i, e := range embeddings[:n] {
		var ss float64
		for _, x := range e {
			ss += float64(x) * float64(x)
		}
		nv := math.Sqrt(ss)
		if math.IsInf(nv, 0) || math.IsNaN(nv) || nv <= 0 {
			continue
		}
		v := make([]float64, len(e))
		for k, x := range e {
			v[k] = float64(x) / nv
		}
		norm[i] = v
	}
	var links []Link
	type cand struct {
		idx int
		sim float64
	}
	cands := make([]cand, 0, n)
	for i := range n {
		if norm[i] == nil {
			continue
		}
		cands = cands[:0]
		for j := range n {
			if j == i || norm[j] == nil {
				continue
			}
			var s float64
			for k, x := range norm[i] {
				s += x * norm[j][k]
			}
			if s >= threshold {
				cands = append(cands, cand{j, s})
			}
		}
		sort.SliceStable(cands, func(a, b int) bool { return cands[a].sim > cands[b].sim })
		if len(cands) > topK {
			cands = cands[:max(topK, 0)]
		}
		for _, c := range cands {
			links = append(links, Link{From: unitIDs[i], To: unitIDs[c.idx], Type: TypeSemantic, Weight: min(max(c.sim, 0), 1)})
		}
	}
	return links
}
