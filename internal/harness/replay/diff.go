package replay

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
)

const (
	diffContext   = 3
	diffLineLimit = 400       // runes per reported line (14 §7.6)
	diffDPCells   = 4_000_000 // larger changed middles are reported as one replaced block
)

// prettyLines renders a JCS-decoded value for line diffs: members in JCS order,
// one element per block, strings with newlines split into their lines.
func prettyLines(v any) []string {
	var out []string
	prettyValue(&out, "", "", v)
	return out
}

func prettyValue(out *[]string, indent, prefix string, v any) {
	inner := indent + "  "
	switch x := v.(type) {
	case map[string]any:
		if len(x) == 0 {
			*out = append(*out, prefix+"{}")
			return
		}
		*out = append(*out, prefix+"{")
		for _, k := range jcs.SortedKeys(x) {
			prettyValue(out, inner, inner+jcsString(k)+": ", x[k])
		}
		*out = append(*out, indent+"}")
	case []any:
		if len(x) == 0 {
			*out = append(*out, prefix+"[]")
			return
		}
		*out = append(*out, prefix+"[")
		for _, e := range x {
			prettyValue(out, inner, inner, e)
		}
		*out = append(*out, indent+"]")
	case string:
		if !strings.Contains(x, "\n") {
			*out = append(*out, prefix+jcsString(x))
			return
		}
		*out = append(*out, prefix+"|")
		for _, line := range strings.Split(x, "\n") {
			*out = append(*out, inner+line)
		}
	default:
		b, err := jcs.Marshal(x)
		if err != nil {
			b = []byte(fmt.Sprint(x))
		}
		*out = append(*out, prefix+string(b))
	}
}

func jcsString(s string) string {
	b, _ := jcs.Marshal(s)
	return string(b)
}

var labelNumber = regexp.MustCompile(`⟨(U|mm-|kp-|kf-)[0-9]+⟩`)

// sameUpToLabels reports whether two renderings differ only in label numbers,
// i.e. the UUID equality pattern differs (14 §7.6).
func sameUpToLabels(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] && labelNumber.ReplaceAllString(a[i], "⟨$1#⟩") != labelNumber.ReplaceAllString(b[i], "⟨$1#⟩") {
			return false
		}
	}
	return true
}

type interner map[string]int

func (in interner) ids(lines []string) []int {
	out := make([]int, len(lines))
	for i, l := range lines {
		id, ok := in[l]
		if !ok {
			id = len(in)
			in[l] = id
		}
		out[i] = id
	}
	return out
}

// editDistance is the Myers line edit distance (insertions + deletions),
// or limit+1 once it is known to exceed limit.
func editDistance(a, b []int, limit int) int {
	n, m := len(a), len(b)
	bound := min(n+m, limit)
	off := bound + 1
	v := make([]int, 2*bound+3)
	for d := 0; d <= bound; d++ {
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[off+k-1] < v[off+k+1]) {
				x = v[off+k+1]
			} else {
				x = v[off+k-1] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x, y = x+1, y+1
			}
			v[off+k] = x
			if x >= n && y >= m {
				return d
			}
		}
	}
	return limit + 1
}

// nearestOf returns the candidate closest to req (first on ties) and its distance, or -1.
func nearestOf(req []string, cands [][]string) (int, int) {
	in := interner{}
	r := in.ids(req)
	best, bestDist := -1, 0
	for i, c := range cands {
		limit := len(req) + len(c)
		if best >= 0 {
			limit = min(limit, bestDist-1)
			if limit < 0 {
				break
			}
		}
		if d := editDistance(r, in.ids(c), limit); d <= limit {
			best, bestDist = i, d
		}
	}
	return best, bestDist
}

type diffOp struct {
	kind byte // ' ', '-', '+'
	line string
	a, b int // lines of a and b consumed before this op
}

// editScript aligns a and b: common prefix/suffix, then an LCS of the middle.
func editScript(a, b []string) []diffOp {
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	ma, mb := a[pre:len(a)-suf], b[pre:len(b)-suf]
	var ops []diffOp
	ai, bi := 0, 0
	emit := func(kind byte, line string) {
		ops = append(ops, diffOp{kind: kind, line: line, a: ai, b: bi})
		if kind != '+' {
			ai++
		}
		if kind != '-' {
			bi++
		}
	}
	for _, l := range a[:pre] {
		emit(' ', l)
	}
	if len(ma)*len(mb) > diffDPCells {
		for _, l := range ma {
			emit('-', l)
		}
		for _, l := range mb {
			emit('+', l)
		}
	} else {
		// lcs[i][j] = LCS length of ma[i:], mb[j:]
		w := len(mb) + 1
		lcs := make([]int32, (len(ma)+1)*w)
		for i := len(ma) - 1; i >= 0; i-- {
			for j := len(mb) - 1; j >= 0; j-- {
				if ma[i] == mb[j] {
					lcs[i*w+j] = lcs[(i+1)*w+j+1] + 1
				} else {
					lcs[i*w+j] = max(lcs[(i+1)*w+j], lcs[i*w+j+1])
				}
			}
		}
		i, j := 0, 0
		for i < len(ma) || j < len(mb) {
			switch {
			case i < len(ma) && j < len(mb) && ma[i] == mb[j]:
				emit(' ', ma[i])
				i, j = i+1, j+1
			case i < len(ma) && (j == len(mb) || lcs[(i+1)*w+j] >= lcs[i*w+j+1]):
				emit('-', ma[i])
				i++
			default:
				emit('+', mb[j])
				j++
			}
		}
	}
	for _, l := range a[len(a)-suf:] {
		emit(' ', l)
	}
	return ops
}

// unifiedDiff renders a -> b with 3 lines of context, lines cut at 400 runes.
func unifiedDiff(a, b []string, aName, bName string) string {
	ops := editScript(a, b)
	var sb strings.Builder
	fmt.Fprintf(&sb, "--- %s\n+++ %s\n", aName, bName)
	for i := 0; i < len(ops); {
		if ops[i].kind == ' ' {
			i++
			continue
		}
		start := max(0, i-diffContext)
		end := i // last change op of the hunk
		for j := i + 1; j < len(ops); j++ {
			if ops[j].kind == ' ' {
				continue
			}
			if j-end-1 > 2*diffContext {
				break
			}
			end = j
		}
		stop := min(len(ops), end+diffContext+1)
		na, nb := 0, 0
		for _, op := range ops[start:stop] {
			if op.kind != '+' {
				na++
			}
			if op.kind != '-' {
				nb++
			}
		}
		fmt.Fprintf(&sb, "@@ -%s +%s @@\n", hunkRange(ops[start].a, na), hunkRange(ops[start].b, nb))
		for _, op := range ops[start:stop] {
			sb.WriteByte(op.kind)
			sb.WriteString(cutRunes(op.line, diffLineLimit))
			sb.WriteByte('\n')
		}
		i = stop
	}
	return sb.String()
}

func hunkRange(start, n int) string {
	if n == 0 {
		return fmt.Sprintf("%d,0", start)
	}
	if n == 1 {
		return fmt.Sprint(start + 1)
	}
	return fmt.Sprintf("%d,%d", start+1, n)
}

func cutRunes(s string, n int) string {
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos] + "…"
		}
		i++
	}
	return s
}
