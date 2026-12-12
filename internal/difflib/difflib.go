// Package difflib ports SequenceMatcher(None, a, b) of CPython's difflib, autojunk heuristic and
// find_longest_match tie-breaking included: ratio over code points, unified_diff over lines.
package difflib

import "unicode/utf8"

// Ratio is SequenceMatcher(None, a, b).ratio(). A surrogatepass sequence (DV-12) is one code
// point; any other invalid byte is an element of its own that equals only the same byte.
func Ratio(a, b string) float64 {
	ra, rb := codePoints(a), codePoints(b)
	length := len(ra) + len(rb)
	if length == 0 {
		return 1.0
	}
	return 2.0 * float64(newMatcher(ra, rb).matches()) / float64(length)
}

func codePoints(s string) []rune {
	out := make([]rune, 0, len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			if i+2 < len(s) && s[i] == 0xED && s[i+1]&0xE0 == 0xA0 && s[i+2]&0xC0 == 0x80 {
				r, size = 0xD000|rune(s[i+1]&0x3F)<<6|rune(s[i+2]&0x3F), 3
			} else {
				r = -1 - rune(s[i])
			}
		}
		out = append(out, r)
		i += size
	}
	return out
}

type matcher[T comparable] struct {
	a, b []T
	b2j  map[T][]int
	// prev[j+1] / cur[j+1]: length of the match ending at a[i-1]/a[i] and b[j]; zero outside the
	// indices listed in prevSet/curSet.
	prev, cur       []int
	prevSet, curSet []int
}

func newMatcher[T comparable](a, b []T) *matcher[T] {
	b2j := make(map[T][]int)
	for j, r := range b {
		b2j[r] = append(b2j[r], j)
	}
	if n := len(b); n >= 200 {
		ntest := n/100 + 1
		for r, idxs := range b2j {
			if len(idxs) > ntest {
				delete(b2j, r)
			}
		}
	}
	return &matcher[T]{a: a, b: b, b2j: b2j, prev: make([]int, len(b)+1), cur: make([]int, len(b)+1)}
}

func (m *matcher[T]) matches() int {
	total := 0
	queue := [][4]int{{0, len(m.a), 0, len(m.b)}}
	for len(queue) > 0 {
		q := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		alo, ahi, blo, bhi := q[0], q[1], q[2], q[3]
		i, j, k := m.findLongestMatch(alo, ahi, blo, bhi)
		if k == 0 {
			continue
		}
		total += k
		if alo < i && blo < j {
			queue = append(queue, [4]int{alo, i, blo, j})
		}
		if i+k < ahi && j+k < bhi {
			queue = append(queue, [4]int{i + k, ahi, j + k, bhi})
		}
	}
	return total
}

func (m *matcher[T]) findLongestMatch(alo, ahi, blo, bhi int) (int, int, int) {
	a, b := m.a, m.b
	besti, bestj, bestsize := alo, blo, 0
	for i := alo; i < ahi; i++ {
		for _, j := range m.b2j[a[i]] {
			if j < blo {
				continue
			}
			if j >= bhi {
				break
			}
			k := m.prev[j] + 1
			m.cur[j+1] = k
			m.curSet = append(m.curSet, j+1)
			if k > bestsize {
				besti, bestj, bestsize = i-k+1, j-k+1, k
			}
		}
		m.swapRows()
	}
	m.swapRows()
	for besti > alo && bestj > blo && a[besti-1] == b[bestj-1] {
		besti, bestj, bestsize = besti-1, bestj-1, bestsize+1
	}
	for besti+bestsize < ahi && bestj+bestsize < bhi && a[besti+bestsize] == b[bestj+bestsize] {
		bestsize++
	}
	return besti, bestj, bestsize
}

// swapRows makes cur the previous row and clears the old previous row into the new cur.
func (m *matcher[T]) swapRows() {
	for _, x := range m.prevSet {
		m.prev[x] = 0
	}
	m.prev, m.cur = m.cur, m.prev
	m.prevSet, m.curSet = m.curSet, m.prevSet[:0]
}
