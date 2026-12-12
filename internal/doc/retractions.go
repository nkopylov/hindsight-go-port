package doc

import (
	"sort"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// MemoryBackedFactTypes are the based_on keys whose ids address memory units. Other keys
// (mental-models, directives, opinion) are never read as retracted.
var MemoryBackedFactTypes = map[string]bool{"world": true, "experience": true, "observation": true}

// RetractedGrounding is the memory-backed facts a document cites that no longer exist, kept
// verbatim, and how many memory-backed facts it cites in total.
type RetractedGrounding struct {
	Facts      []any
	CitedCount int
}

// IDs is the set of the retracted facts' ids.
func (g RetractedGrounding) IDs() map[string]bool {
	out := map[string]bool{}
	for _, f := range g.Facts {
		if id, ok := factID(f); ok {
			out[id] = true
		}
	}
	return out
}

// Unresolvable reports that none of the cited grounding resolves.
func (g RetractedGrounding) Unresolvable() bool {
	return g.CitedCount > 0 && len(g.Facts) == g.CitedCount
}

// Any reports whether anything is retracted.
func (g RetractedGrounding) Any() bool { return len(g.Facts) > 0 }

// factID is the string form of a fact entry's id, when the entry is an object with a truthy id.
func factID(f any) (string, bool) {
	m, ok := f.(*pyjson.OrderedMap)
	if !ok {
		return "", false
	}
	v, _ := m.Get("id")
	if !pyval.Truthy(v) {
		return "", false
	}
	return pyStr(v), true
}

func memoryFacts(basedOn *pyjson.OrderedMap, each func(f any, id string)) {
	if basedOn == nil {
		return
	}
	for ft, facts := range basedOn.All() {
		list, ok := facts.([]any)
		if !MemoryBackedFactTypes[ft] || !ok {
			continue
		}
		for _, f := range list {
			if id, ok := factID(f); ok {
				each(f, id)
			}
		}
	}
}

// BasedOnFactIDs is every memory-backed fact id a stored based_on cites, first occurrence
// order, skipping malformed entries.
func BasedOnFactIDs(basedOn *pyjson.OrderedMap) []string {
	ids, seen := []string{}, map[string]bool{}
	memoryFacts(basedOn, func(_ any, id string) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	})
	return ids
}

// PartitionRetracted collects the memory-backed facts of basedOn whose id is not in liveIDs.
func PartitionRetracted(basedOn *pyjson.OrderedMap, liveIDs map[string]bool) RetractedGrounding {
	g := RetractedGrounding{Facts: []any{}}
	memoryFacts(basedOn, func(f any, id string) {
		g.CitedCount++
		if !liveIDs[id] {
			g.Facts = append(g.Facts, f)
		}
	})
	return g
}

// PruneBasedOn is a copy of basedOn without the facts whose id is in dropIDs; entries whose
// value is not a list are left out.
func PruneBasedOn(basedOn *pyjson.OrderedMap, dropIDs map[string]bool) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	if basedOn == nil {
		return out
	}
	for ft, facts := range basedOn.All() {
		list, ok := facts.([]any)
		if !ok {
			continue
		}
		kept := []any{}
		for _, f := range list {
			if id, ok := factID(f); !ok || !dropIDs[id] {
				kept = append(kept, f)
			}
		}
		out.Set(ft, kept)
	}
	return out
}

// DropInlineCitations is a copy of d with the ids in dropIDs (any case) removed from its block
// texts, with the separators and brackets that held them; a block left blank is dropped.
func DropInlineCitations(d Document, dropIDs map[string]bool) Document {
	if len(dropIDs) == 0 {
		return d
	}
	lowered := map[string]bool{}
	for id := range dropIDs {
		lowered[pyfmt.Lower(id)] = true
	}
	out := Document{Version: d.Version, Sections: make([]Section, len(d.Sections))}
	for i, s := range d.Sections {
		blocks := []Block{}
		for _, b := range s.Blocks {
			if text := dropIDsFromText(b.Text, lowered); pyfmt.Strip(text) != "" {
				blocks = append(blocks, Block{ID: b.ID, Text: text})
			}
		}
		s.Blocks = blocks
		out.Sections[i] = s
	}
	return out
}

const gap = '\x00'

func spTab(r rune) bool { return r == ' ' || r == '\t' }

func isSep(r rune) bool { return r == ',' || r == ';' }

func wordOrDash(r rune) bool { return r == '-' || pyre.IsWord(r) }

func skip(rs []rune, i int, in func(rune) bool) int {
	for i < len(rs) && in(rs[i]) {
		i++
	}
	return i
}

func at(rs []rune, i int, in func(rune) bool) bool { return i < len(rs) && in(rs[i]) }

func is(c rune) func(rune) bool { return func(r rune) bool { return r == c } }

func oneOf(set string) func(rune) bool {
	return func(r rune) bool {
		for _, c := range set {
			if r == c {
				return true
			}
		}
		return false
	}
}

func lineStart(rs []rune, p int) bool { return p == 0 || rs[p-1] == '\n' }

// sub replaces the leftmost non-overlapping matches; match returns the end of a non-empty
// match at p and its replacement.
func sub(rs []rune, match func(rs []rune, p int) (int, []rune, bool)) []rune {
	out := make([]rune, 0, len(rs))
	for p := 0; p < len(rs); {
		if end, repl, ok := match(rs, p); ok {
			out = append(out, repl...)
			p = end
			continue
		}
		out = append(out, rs[p])
		p++
	}
	return out
}

// caseFixes are the extra case-insensitive equivalents of a lowercased code point.
var caseFixes = map[rune][]rune{
	0x69: {0x131}, 0x73: {0x17f}, 0xb5: {0x3bc}, 0x131: {0x69}, 0x17f: {0x73}, 0x345: {0x3b9, 0x1fbe},
	0x390: {0x1fd3}, 0x3b0: {0x1fe3}, 0x3b2: {0x3d0}, 0x3b5: {0x3f5}, 0x3b8: {0x3d1}, 0x3b9: {0x345, 0x1fbe},
	0x3ba: {0x3f0}, 0x3bc: {0xb5}, 0x3c0: {0x3d6}, 0x3c1: {0x3f1}, 0x3c2: {0x3c3}, 0x3c3: {0x3c2}, 0x3c6: {0x3d5},
	0x3d0: {0x3b2}, 0x3d1: {0x3b8}, 0x3d5: {0x3c6}, 0x3d6: {0x3c0}, 0x3f0: {0x3ba}, 0x3f1: {0x3c1}, 0x3f5: {0x3b5},
	0x432: {0x1c80}, 0x434: {0x1c81}, 0x43e: {0x1c82}, 0x441: {0x1c83}, 0x442: {0x1c84, 0x1c85}, 0x44a: {0x1c86},
	0x463: {0x1c87}, 0x1c80: {0x432}, 0x1c81: {0x434}, 0x1c82: {0x43e}, 0x1c83: {0x441}, 0x1c84: {0x442, 0x1c85},
	0x1c85: {0x442, 0x1c84}, 0x1c86: {0x44a}, 0x1c87: {0x463}, 0x1c88: {0xa64b}, 0x1e61: {0x1e9b}, 0x1e9b: {0x1e61},
	0x1fbe: {0x345, 0x3b9}, 0x1fd3: {0x390}, 0x1fe3: {0x3b0}, 0xa64b: {0x1c88}, 0xfb05: {0xfb06}, 0xfb06: {0xfb05},
}

// cased reports whether c has a lowercase or (full-mapping first code point) uppercase form other than itself.
func cased(c rune) bool {
	return unicode.ToLower(c) != c || []rune(pyfmt.Upper(string(c)))[0] != c
}

// litMatcher matches one pattern code point case-insensitively.
type litMatcher struct {
	exact bool
	set   []rune
}

func newLit(c rune) litMatcher {
	if !cased(c) {
		return litMatcher{exact: true, set: []rune{c}}
	}
	lo := unicode.ToLower(c)
	return litMatcher{set: append([]rune{lo}, caseFixes[lo]...)}
}

func (m litMatcher) match(r rune) bool {
	if m.exact {
		return r == m.set[0]
	}
	lo := unicode.ToLower(r)
	for _, c := range m.set {
		if lo == c {
			return true
		}
	}
	return false
}

// idSet matches any of a set of ids case-insensitively as a whole token (no word character or
// dash on either side); alternatives are tried in sorted order.
type idSet [][]litMatcher

func newIDSet(ids map[string]bool) idSet {
	sorted := make([]string, 0, len(ids))
	for id := range ids {
		sorted = append(sorted, id)
	}
	sort.Strings(sorted)
	out := make(idSet, len(sorted))
	for i, id := range sorted {
		for _, c := range id {
			out[i] = append(out[i], newLit(c))
		}
	}
	return out
}

func (s idSet) before(rs []rune, p int) bool { return p == 0 || !wordOrDash(rs[p-1]) }

func altAt(rs []rune, p int, alt []litMatcher) (int, bool) {
	if p+len(alt) > len(rs) {
		return 0, false
	}
	for i, m := range alt {
		if !m.match(rs[p+i]) {
			return 0, false
		}
	}
	e := p + len(alt)
	return e, e == len(rs) || !wordOrDash(rs[e])
}

func dropIDsFromText(text string, dropIDs map[string]bool) string {
	ids := newIDSet(dropIDs)
	rs := []rune(text)

	notBracket, notParen := oneOf("[]\n"), oneOf("()\n")
	rs = sub(rs, func(rs []rune, p int) (int, []rune, bool) {
		if rs[p] != '[' {
			return 0, nil, false
		}
		j := skip(rs, p+1, func(r rune) bool { return !notBracket(r) })
		if !at(rs, j, is(']')) || !at(rs, j+1, is('(')) {
			return 0, nil, false
		}
		start := j + 2
		inner := func(r rune) bool { return !notParen(r) }
		for q := skip(rs, start, inner); q >= start; q-- {
			if !ids.before(rs, q) {
				continue
			}
			for _, alt := range ids {
				if e, ok := altAt(rs, q, alt); ok {
					if y := skip(rs, e, inner); at(rs, y, is(')')) {
						return y + 1, rs[p+1 : j], true
					}
				}
			}
		}
		return 0, nil, false
	})

	out := make([]rune, 0, len(rs))
	last, advance := 0, false
	for p := 0; p <= len(rs); {
		end, ok := -1, false
		if ids.before(rs, p) {
			for _, alt := range ids {
				if advance && len(alt) == 0 {
					continue
				}
				if end, ok = altAt(rs, p, alt); ok {
					break
				}
			}
		}
		if ok {
			out = append(append(out, rs[last:p]...), gap)
			last, advance, p = end, end == p, end
			continue
		}
		advance = false
		p++
	}
	rs = append(out, rs[last:]...)

	hasGap := false
	for _, r := range rs {
		hasGap = hasGap || r == gap
	}
	if !hasGap {
		return string(rs)
	}

	g := []rune{gap}
	rs = sub(rs, func(rs []rune, p int) (int, []rune, bool) {
		j := skip(rs, p, spTab)
		if !at(rs, j, isSep) {
			return 0, nil, false
		}
		k := skip(rs, j+1, spTab)
		if !at(rs, k, is(gap)) {
			return 0, nil, false
		}
		return k + 1, g, true
	})
	rs = sub(rs, func(rs []rune, p int) (int, []rune, bool) {
		if rs[p] != gap {
			return 0, nil, false
		}
		return skip(rs, p, is(gap)), g, true
	})
	rs = sub(rs, func(rs []rune, p int) (int, []rune, bool) {
		if rs[p] != gap || !lineStart(rs, p) && rs[p-1] != '[' && rs[p-1] != '(' {
			return 0, nil, false
		}
		j := skip(rs, p+1, spTab)
		if !at(rs, j, isSep) {
			return 0, nil, false
		}
		return skip(rs, j+1, spTab), g, true
	})
	rs = sub(rs, func(rs []rune, p int) (int, []rune, bool) {
		if rs[p] == '`' && at(rs, p+1, is(gap)) && at(rs, p+2, is('`')) {
			return p + 3, g, true
		}
		return 0, nil, false
	})

	inGroup := func(r rune) bool { return spTab(r) || isSep(r) || r == gap }
	for {
		tidied := sub(rs, func(rs []rune, p int) (int, []rune, bool) {
			j := skip(rs, p, spTab)
			if !at(rs, j, oneOf("[(")) {
				return 0, nil, false
			}
			k, held := j+1, false
			for ; at(rs, k, inGroup); k++ {
				held = held || rs[k] == gap
			}
			if !held || !at(rs, k, oneOf("])")) {
				return 0, nil, false
			}
			lead := rs[p:j:j]
			if at(rs, k+1, oneOf("[(")) {
				return k + 1, append([]rune{gap}, lead...), true
			}
			return k + 1, append(lead, gap), true
		})
		if string(tidied) == string(rs) {
			break
		}
		rs = tidied
	}

	numItem := func(rs []rune, p int) (int, bool) {
		d := skip(rs, p, pyre.IsDigit)
		if d == p || !at(rs, d, oneOf(".)")) {
			return 0, false
		}
		return d + 1, true
	}
	numbered := false
	if e, ok := numItem(rs, skip(rs, 0, spTab)); ok && at(rs, e, spTab) {
		numbered = true
	}
	for p := 0; p < len(rs) && !numbered; p++ {
		if !lineStart(rs, p) {
			continue
		}
		e, ok := numItem(rs, skip(rs, p, spTab))
		if !ok || !at(rs, e, spTab) {
			continue
		}
		k := skip(rs, e, spTab)
		if k == len(rs) || pyre.IsSpace(rs[k]) {
			continue
		}
		if rs[k] == gap {
			if t := skip(rs, k+1, spTab); t == len(rs) || rs[t] == '\n' {
				continue
			}
		}
		numbered = true
	}
	marker := func(rs []rune, p int) int {
		if at(rs, p, oneOf("-*+>")) {
			return p + 1
		}
		if numbered {
			if e, ok := numItem(rs, p); ok {
				return e
			}
		}
		return p
	}
	// lone reports the end of [ \t]*marker?[ \t]*GAP[ \t]* starting at p.
	lone := func(rs []rune, p int) (int, bool) {
		j := skip(rs, marker(rs, skip(rs, p, spTab)), spTab)
		if !at(rs, j, is(gap)) {
			return 0, false
		}
		return skip(rs, j+1, spTab), true
	}

	rs = sub(rs, func(rs []rune, p int) (int, []rune, bool) {
		if rs[p] != '\n' {
			return 0, nil, false
		}
		if k, ok := lone(rs, p+1); ok && (k == len(rs) || rs[k] == '\n') {
			return k, nil, true
		}
		return 0, nil, false
	})
	if k, ok := lone(rs, 0); ok {
		switch {
		case k < len(rs) && rs[k] == '\n':
			rs = rs[k+1:]
		case k == len(rs):
			rs = rs[k:]
		}
	}
	rs = sub(rs, func(rs []rune, p int) (int, []rune, bool) {
		if !lineStart(rs, p) {
			return 0, nil, false
		}
		j := skip(rs, p, spTab)
		if m := marker(rs, j); m > j {
			if k := skip(rs, m, spTab); k > m && at(rs, k, is(gap)) {
				return skip(rs, k+1, spTab), rs[p:k:k], true
			}
		}
		if !at(rs, j, is(gap)) {
			return 0, nil, false
		}
		return skip(rs, j+1, spTab), rs[p:j:j], true
	})
	rs = sub(rs, func(rs []rune, p int) (int, []rune, bool) {
		j := skip(rs, p, spTab)
		if !at(rs, j, is(gap)) {
			return 0, nil, false
		}
		return j + 1, nil, true
	})
	return string(rs)
}
