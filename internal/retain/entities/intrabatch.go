package entities

import (
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// IntrabatchMaxNames is the most distinct new names the in-batch clustering compares.
const IntrabatchMaxNames = 250

// SimilarPair is two in-batch names, the earlier input first, whose trigram similarity meets the
// threshold.
type SimilarPair struct{ A, B string }

type prefixIndexed struct {
	size     int
	prefix   []string
	trigrams tags.Trigrams
	name     string
	input    int
}

// FindIntrabatchSimilarPairs is every pair of names whose trigram similarity is at least
// threshold (0 < threshold <= 1), found by a prefix-filtering join over the trigram sets sorted
// rarest first; pairs come out in the order the reference join emits them.
func FindIntrabatchSimilarPairs(names []string, threshold float64) []SimilarPair {
	if len(names) < 2 {
		return nil
	}
	sets := make([]tags.Trigrams, len(names))
	freq := map[string]int{}
	for i, n := range names {
		sets[i] = tags.TrigramSet(n)
		for tri := range sets[i] {
			freq[tri]++
		}
	}
	var indexed []prefixIndexed
	for i, t := range sets {
		if len(t) == 0 {
			continue
		}
		ordered := t.Sorted()
		slices.SortStableFunc(ordered, func(a, b string) int { return freq[a] - freq[b] })
		prefixLen := len(ordered) - int(math.Ceil(threshold*float64(len(ordered)))) + 1
		indexed = append(indexed, prefixIndexed{
			size: len(ordered), prefix: ordered[:pyStop(prefixLen, len(ordered))], trigrams: t, name: names[i], input: i,
		})
	}
	slices.SortStableFunc(indexed, func(a, b prefixIndexed) int {
		if a.size != b.size {
			return a.size - b.size
		}
		return a.input - b.input
	})
	postings := map[string][]int{}
	var pairs []SimilarPair
	for pos, e := range indexed {
		cands := newIntSet()
		for _, tri := range e.prefix {
			for _, p := range postings[tri] {
				cands.add(p)
			}
		}
		minSize := threshold * float64(e.size)
		for _, op := range cands.items() {
			o := indexed[op]
			if float64(o.size) < minSize {
				continue
			}
			inter := 0
			for tri := range e.trigrams {
				if _, ok := o.trigrams[tri]; ok {
					inter++
				}
			}
			union := e.size + o.size - inter
			if union != 0 && float64(inter)/float64(union) >= threshold {
				first, second := e, o
				if e.input >= o.input {
					first, second = o, e
				}
				pairs = append(pairs, SimilarPair{A: first.name, B: second.name})
			}
		}
		for _, tri := range e.prefix {
			postings[tri] = append(postings[tri], pos)
		}
	}
	return pairs
}

func pyStop(stop, n int) int {
	if stop < 0 {
		stop += n
	}
	return max(0, min(stop, n))
}

// intSet is a set of non-negative ints that iterates in the slot order of a CPython set built by
// the same sequence of adds.
type intSet struct {
	table []int
	used  bool
	fill  int
}

const (
	setMinSize   = 8
	linearProbes = 9
	perturbShift = 5
)

func newIntSet() *intSet { return &intSet{table: emptyTable(setMinSize)} }

func emptyTable(n int) []int {
	t := make([]int, n)
	for i := range t {
		t[i] = -1
	}
	return t
}

func (s *intSet) add(v int) {
	mask := len(s.table) - 1
	i, perturb := v&mask, uint(v)
	for {
		probes := 0
		if i+linearProbes <= mask {
			probes = linearProbes
		}
		for j := i; j <= i+probes; j++ {
			switch s.table[j] {
			case -1:
				s.table[j] = v
				s.fill++
				if s.fill*5 >= mask*3 {
					s.resize(s.fill * 4)
				}
				return
			case v:
				return
			}
		}
		perturb >>= perturbShift
		i = (i*5 + 1 + int(perturb)) & mask
	}
}

func (s *intSet) resize(minUsed int) {
	size := setMinSize
	for size <= minUsed {
		size <<= 1
	}
	old := s.table
	s.table = emptyTable(size)
	mask := size - 1
	for _, v := range old {
		if v < 0 {
			continue
		}
		i, perturb := v&mask, uint(v)
		for {
			if s.table[i] < 0 {
				s.table[i] = v
				break
			}
			placed := false
			if i+linearProbes <= mask {
				for j := i + 1; j <= i+linearProbes; j++ {
					if s.table[j] < 0 {
						s.table[j] = v
						placed = true
						break
					}
				}
			}
			if placed {
				break
			}
			perturb >>= perturbShift
			i = (i*5 + 1 + int(perturb)) & mask
		}
	}
}

func (s *intSet) items() []int {
	var out []int
	for _, v := range s.table {
		if v >= 0 {
			out = append(out, v)
		}
	}
	return out
}

// ClusterNewEntityNames joins the similar pairs into clusters and maps every lowercased name of
// repByLower to its cluster's canonical spelling: the most mentioned, then the shortest, then the
// smallest. repLowers lists repByLower's keys in insertion order.
func ClusterNewEntityNames(repLowers []string, repByLower map[string]string, countByLower map[string]int, pairs []SimilarPair) map[string]string {
	parent := make(map[string]string, len(repLowers))
	for _, nl := range repLowers {
		parent[nl] = nl
	}
	find := func(x string) string {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	for _, p := range pairs {
		a, b := pyfmt.Lower(p.A), pyfmt.Lower(p.B)
		_, okA := parent[a]
		_, okB := parent[b]
		if okA && okB {
			if ra, rb := find(a), find(b); ra != rb {
				parent[ra] = rb
			}
		}
	}
	var roots []string
	clusters := map[string][]string{}
	for _, nl := range repLowers {
		r := find(nl)
		if _, ok := clusters[r]; !ok {
			roots = append(roots, r)
		}
		clusters[r] = append(clusters[r], nl)
	}
	out := make(map[string]string, len(repLowers))
	for _, r := range roots {
		members := clusters[r]
		best := members[0]
		for _, nl := range members[1:] {
			if canonicalLess(nl, best, repByLower, countByLower) {
				best = nl
			}
		}
		for _, nl := range members {
			out[nl] = repByLower[best]
		}
	}
	return out
}

func canonicalLess(a, b string, rep map[string]string, count map[string]int) bool {
	if count[a] != count[b] {
		return count[a] > count[b]
	}
	la, lb := utf8.RuneCountInString(rep[a]), utf8.RuneCountInString(rep[b])
	if la != lb {
		return la < lb
	}
	return strings.Compare(rep[a], rep[b]) < 0
}

// ToCreate is a mention that resolution will insert as a new entity.
type ToCreate struct {
	Idx       int
	Name      string
	EventDate *pyiso.Zoned
	IsLabel   bool
	Resolve   bool
}

// IntrabatchCanonicalMap maps each resolvable, non-label new name (lowercased) to its cluster's
// canonical spelling; pairs must also be word-compatible. It is empty below two distinct names
// and above IntrabatchMaxNames.
func IntrabatchCanonicalMap(toCreate []ToCreate, threshold float64) map[string]string {
	var lowers []string
	rep := map[string]string{}
	count := map[string]int{}
	for _, e := range toCreate {
		if e.IsLabel || !e.Resolve {
			continue
		}
		nl := pyfmt.Lower(e.Name)
		if _, ok := rep[nl]; !ok {
			rep[nl] = e.Name
			lowers = append(lowers, nl)
		}
		count[nl]++
	}
	if len(lowers) < 2 || len(lowers) > IntrabatchMaxNames {
		return map[string]string{}
	}
	names := make([]string, len(lowers))
	for i, nl := range lowers {
		names[i] = rep[nl]
	}
	var pairs []SimilarPair
	for _, p := range FindIntrabatchSimilarPairs(names, threshold) {
		if TokensAreCompatible(p.A, p.B) {
			pairs = append(pairs, p)
		}
	}
	if len(pairs) == 0 {
		return map[string]string{}
	}
	return ClusterNewEntityNames(lowers, rep, count, pairs)
}
