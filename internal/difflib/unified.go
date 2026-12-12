package difflib

import (
	"slices"
	"strconv"
)

type opcode struct {
	tag            byte
	i1, i2, j1, j2 int
}

const (
	opEqual   = 'e'
	opReplace = 'r'
	opDelete  = 'd'
	opInsert  = 'i'
)

type block struct{ i, j, k int }

func (m *matcher[T]) matchingBlocks() []block {
	la, lb := len(m.a), len(m.b)
	var blocks []block
	queue := [][4]int{{0, la, 0, lb}}
	for len(queue) > 0 {
		q := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		alo, ahi, blo, bhi := q[0], q[1], q[2], q[3]
		i, j, k := m.findLongestMatch(alo, ahi, blo, bhi)
		if k == 0 {
			continue
		}
		blocks = append(blocks, block{i, j, k})
		if alo < i && blo < j {
			queue = append(queue, [4]int{alo, i, blo, j})
		}
		if i+k < ahi && j+k < bhi {
			queue = append(queue, [4]int{i + k, ahi, j + k, bhi})
		}
	}
	slices.SortFunc(blocks, func(x, y block) int {
		if x.i != y.i {
			return x.i - y.i
		}
		if x.j != y.j {
			return x.j - y.j
		}
		return x.k - y.k
	})
	var out []block
	i1, j1, k1 := 0, 0, 0
	for _, b := range blocks {
		if i1+k1 == b.i && j1+k1 == b.j {
			k1 += b.k
			continue
		}
		if k1 > 0 {
			out = append(out, block{i1, j1, k1})
		}
		i1, j1, k1 = b.i, b.j, b.k
	}
	if k1 > 0 {
		out = append(out, block{i1, j1, k1})
	}
	return append(out, block{la, lb, 0})
}

func (m *matcher[T]) opcodes() []opcode {
	var out []opcode
	i, j := 0, 0
	for _, b := range m.matchingBlocks() {
		var tag byte
		switch {
		case i < b.i && j < b.j:
			tag = opReplace
		case i < b.i:
			tag = opDelete
		case j < b.j:
			tag = opInsert
		}
		if tag != 0 {
			out = append(out, opcode{tag, i, b.i, j, b.j})
		}
		i, j = b.i+b.k, b.j+b.k
		if b.k > 0 {
			out = append(out, opcode{opEqual, b.i, i, b.j, j})
		}
	}
	return out
}

func (m *matcher[T]) groupedOpcodes(n int) [][]opcode {
	codes := m.opcodes()
	if len(codes) == 0 {
		codes = []opcode{{opEqual, 0, 1, 0, 1}}
	}
	if c := &codes[0]; c.tag == opEqual {
		c.i1, c.j1 = max(c.i1, c.i2-n), max(c.j1, c.j2-n)
	}
	if c := &codes[len(codes)-1]; c.tag == opEqual {
		c.i2, c.j2 = min(c.i2, c.i1+n), min(c.j2, c.j1+n)
	}
	var groups [][]opcode
	var group []opcode
	for _, c := range codes {
		if c.tag == opEqual && c.i2-c.i1 > 2*n {
			group = append(group, opcode{opEqual, c.i1, min(c.i2, c.i1+n), c.j1, min(c.j2, c.j1+n)})
			groups = append(groups, group)
			group = nil
			c.i1, c.j1 = max(c.i1, c.i2-n), max(c.j1, c.j2-n)
		}
		group = append(group, c)
	}
	if len(group) > 1 || (len(group) == 1 && group[0].tag != opEqual) {
		groups = append(groups, group)
	}
	return groups
}

func formatRangeUnified(start, stop int) string {
	beginning, length := start+1, stop-start
	if length == 1 {
		return strconv.Itoa(beginning)
	}
	if length == 0 {
		beginning--
	}
	return strconv.Itoa(beginning) + "," + strconv.Itoa(length)
}

// UnifiedDiff is difflib.unified_diff(a, b, fromfile, tofile, lineterm=lineterm) with three lines
// of context and no file dates.
func UnifiedDiff(a, b []string, fromfile, tofile, lineterm string) []string {
	var out []string
	for gi, group := range newMatcher(a, b).groupedOpcodes(3) {
		if gi == 0 {
			out = append(out, "--- "+fromfile+lineterm, "+++ "+tofile+lineterm)
		}
		first, last := group[0], group[len(group)-1]
		out = append(out, "@@ -"+formatRangeUnified(first.i1, last.i2)+" +"+formatRangeUnified(first.j1, last.j2)+" @@"+lineterm)
		for _, c := range group {
			if c.tag == opEqual {
				for _, line := range a[c.i1:c.i2] {
					out = append(out, " "+line)
				}
				continue
			}
			if c.tag == opReplace || c.tag == opDelete {
				for _, line := range a[c.i1:c.i2] {
					out = append(out, "-"+line)
				}
			}
			if c.tag == opReplace || c.tag == opInsert {
				for _, line := range b[c.j1:c.j2] {
					out = append(out, "+"+line)
				}
			}
		}
	}
	return out
}
