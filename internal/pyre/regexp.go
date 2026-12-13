package pyre

import (
	"strings"
	"sync"

	"github.com/dlclark/regexp2"
)

// Regexp is a compiled Python pattern. Positions are code point offsets, as in Python.
type Regexp struct {
	re    *regexp2.Regexp
	adv   func() *regexp2.Regexp
	names map[string]int
}

// Match is one match; Start and End are code point offsets into the searched string.
type Match struct {
	Start, End int
	runes      []rune
	groups     [][2]int
}

// Text is the matched substring, group(0).
func (m *Match) Text() string { return string(m.runes[m.Start:m.End]) }

// Group returns group i and whether it took part in the match; group 0 is the whole match.
func (m *Match) Group(i int) (string, bool) {
	if i == 0 {
		return m.Text(), true
	}
	if i < 1 || i > len(m.groups) || m.groups[i-1][0] < 0 {
		return "", false
	}
	g := m.groups[i-1]
	return string(m.runes[g[0]:g[1]]), true
}

// NumGroups is the number of capturing groups in the pattern.
func (m *Match) NumGroups() int { return len(m.groups) }

// GroupIndex returns the number of the group named name.
func (re *Regexp) GroupIndex(name string) (int, bool) {
	n, ok := re.names[name]
	return n, ok
}

// Compile translates a Python pattern to regexp2 syntax, keeping the meaning re gives it: Unicode
// \w \d \s \b, IGNORECASE matching, \Z, {,n} and (?P<name>...) groups. Flags go inline at the start,
// so re.compile(p, re.IGNORECASE) is Compile("(?i)" + p). Verbose, ASCII and locale flags, scoped
// flags, conditionals and \N{...} are rejected.
func Compile(pattern string) (*Regexp, error) { return CompileClasses(pattern, reClasses) }

// CompileClasses is Compile with \w \d \s (and \b \B) standing for the sets of cls.
func CompileClasses(pattern string, cls *Classes) (*Regexp, error) {
	tr, names, err := translate(pattern, cls)
	if err != nil {
		return nil, err
	}
	re, err := regexp2.Compile(tr, regexp2.None)
	if err != nil {
		return nil, err
	}
	adv := sync.OnceValue(func() *regexp2.Regexp {
		return regexp2.MustCompile("(?:"+re.String()+`)(?!\G)`, regexp2.None)
	})
	return &Regexp{re: re, adv: adv, names: names}, nil
}

// MustCompile is Compile that panics on a bad pattern.
func MustCompile(pattern string) *Regexp {
	re, err := Compile(pattern)
	if err != nil {
		panic(err)
	}
	return re
}

// Search is pattern.search(s, pos).
func (re *Regexp) Search(s string, pos int) *Match { return re.SearchRunes([]rune(s), pos) }

// SearchRunes is Search over an already decoded string, for repeated searches of one text.
func (re *Regexp) SearchRunes(rs []rune, pos int) *Match {
	return re.find(re.re, rs, clamp(pos, len(rs)))
}

// FindIter is pattern.finditer(s, pos, endpos); a negative endpos means len(s).
func (re *Regexp) FindIter(s string, pos, endpos int) []*Match {
	return re.FindIterRunes([]rune(s), pos, endpos)
}

// FindIterRunes is FindIter over an already decoded string.
func (re *Regexp) FindIterRunes(rs []rune, pos, endpos int) []*Match {
	if endpos < 0 || endpos > len(rs) {
		endpos = len(rs)
	}
	rs = rs[:endpos]
	var out []*Match
	p, advance := clamp(pos, len(rs)), false
	for p <= len(rs) {
		r := re.re
		if advance {
			r = re.adv()
		}
		m := re.find(r, rs, p)
		if m == nil {
			break
		}
		out = append(out, m)
		advance = m.End == m.Start
		p = m.End
	}
	return out
}

// Sub is pattern.sub(repl, s, count) with a callable repl; count 0 replaces every match.
func (re *Regexp) Sub(s string, count int, repl func(*Match) string) string {
	ms := re.FindIter(s, 0, -1)
	if count > 0 && len(ms) > count {
		ms = ms[:count]
	}
	if len(ms) == 0 {
		return s
	}
	rs := ms[0].runes
	var b strings.Builder
	last := 0
	for _, m := range ms {
		b.WriteString(string(rs[last:m.Start]))
		b.WriteString(repl(m))
		last = m.End
	}
	b.WriteString(string(rs[last:]))
	return b.String()
}

func clamp(pos, n int) int {
	return max(0, min(pos, n))
}

func (re *Regexp) find(r *regexp2.Regexp, rs []rune, pos int) *Match {
	m, err := r.FindRunesMatchStartingAt(rs, pos)
	if err != nil {
		panic(err)
	}
	if m == nil {
		return nil
	}
	out := &Match{Start: m.Index, End: m.Index + m.Length, runes: rs}
	for i := 1; i < m.GroupCount(); i++ {
		g := m.GroupByNumber(i)
		if len(g.Captures) == 0 {
			out.groups = append(out.groups, [2]int{-1, -1})
		} else {
			out.groups = append(out.groups, [2]int{g.Index, g.Index + g.Length})
		}
	}
	return out
}
