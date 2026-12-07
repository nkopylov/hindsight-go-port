package pyre

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

type rset [][2]rune

// Classes are the code point sets \w, \d and \s stand for in a pattern, and the \b and \B built on \w.
type Classes struct {
	categories                 map[rune]rset
	wordBoundary, wordNonBound string
}

// NewClasses builds Classes from tables, for patterns of another engine (the regex module) whose
// classes differ from re's.
func NewClasses(word, digit, space *unicode.RangeTable) *Classes {
	return newClasses(tableSet(word), tableSet(digit), tableSet(space))
}

func newClasses(wordSet, digitSet, spaceSet rset) *Classes {
	wordClass := "[" + wordSet.body() + "]"
	return &Classes{
		categories: map[rune]rset{
			'w': wordSet, 'W': wordSet.complement(),
			'd': digitSet, 'D': digitSet.complement(),
			's': spaceSet, 'S': spaceSet.complement(),
		},
		wordBoundary: "(?:(?<=" + wordClass + ")(?!" + wordClass + ")|(?<!" + wordClass + ")(?=" + wordClass + "))",
		wordNonBound: `(?:(?<=[\s\S])|(?=[\s\S]))(?:(?<=` + wordClass + ")(?=" + wordClass + ")|(?<!" + wordClass + ")(?!" + wordClass + "))",
	}
}

var (
	wordSet, digitSet, spaceSet = tableSet(pyWord), tableSet(pyDigit), tableSet(pySpace)

	reClasses = newClasses(wordSet, digitSet, spaceSet)

	controlEscapes = map[rune]rune{'n': '\n', 't': '\t', 'r': '\r', 'f': '\f', 'v': '\v', 'a': '\a'}
)

func tableSet(t *unicode.RangeTable) rset {
	var s rset
	for _, r := range t.R16 {
		s = append(s, [2]rune{rune(r.Lo), rune(r.Hi)})
	}
	for _, r := range t.R32 {
		s = append(s, [2]rune{rune(r.Lo), rune(r.Hi)})
	}
	return s.normalize()
}

func (s rset) normalize() rset {
	s = slices.Clone(s)
	slices.SortFunc(s, func(a, b [2]rune) int { return int(a[0] - b[0]) })
	var out rset
	for _, g := range s {
		if n := len(out); n > 0 && g[0] <= out[n-1][1]+1 {
			out[n-1][1] = max(out[n-1][1], g[1])
			continue
		}
		out = append(out, g)
	}
	return out
}

func (s rset) complement() rset {
	var out rset
	next := rune(0)
	for _, g := range s {
		if g[0] > next {
			out = append(out, [2]rune{next, g[0] - 1})
		}
		next = g[1] + 1
	}
	if next <= unicode.MaxRune {
		out = append(out, [2]rune{next, unicode.MaxRune})
	}
	return out
}

func (s rset) contains(r rune) bool {
	i, _ := slices.BinarySearchFunc(s, r, func(g [2]rune, r rune) int {
		switch {
		case g[1] < r:
			return -1
		case g[0] > r:
			return 1
		}
		return 0
	})
	return i < len(s) && s[i][0] <= r && r <= s[i][1]
}

func (s rset) body() string {
	var b strings.Builder
	for _, g := range s {
		b.WriteString(escRune(g[0]))
		if g[1] != g[0] {
			b.WriteByte('-')
			b.WriteString(escRune(g[1]))
		}
	}
	return b.String()
}

func (s rset) class() string {
	if len(s) == 0 {
		return "(?!)"
	}
	return "[" + s.body() + "]"
}

func escRune(r rune) string { return fmt.Sprintf(`\x{%X}`, r) }

func sreLower(r rune) rune {
	if l, ok := sreLowerSpecial[r]; ok {
		return l
	}
	return unicode.ToLower(r)
}

func sreCased(r rune) bool {
	return (unicode.ToLower(r) != r || unicode.ToUpper(r) != r) != sreCasedFlip[r]
}

// lowerPreimage maps a lowercase code point to the other code points that lowercase to it.
var lowerPreimage = sync.OnceValue(func() map[rune][]rune {
	m := map[rune][]rune{}
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if l := sreLower(r); l != r {
			m[l] = append(m[l], r)
		}
	}
	return m
})

// foldMatches is every code point whose IGNORECASE lowercase is in lowered.
func foldMatches(lowered map[rune]bool) rset {
	var s rset
	for l := range lowered {
		if sreLower(l) == l {
			s = append(s, [2]rune{l, l})
		}
		for _, r := range lowerPreimage()[l] {
			s = append(s, [2]rune{r, r})
		}
	}
	return s.normalize()
}

func addLowered(lowered map[rune]bool, r rune) {
	l := sreLower(r)
	lowered[l] = true
	for _, x := range sreExtraCases[l] {
		lowered[x] = true
	}
}

type translator struct {
	rs     []rune
	i      int
	b      strings.Builder
	names  map[string]int
	groups int
	fold   bool
	cls    *Classes
}

func translate(p string, cls *Classes) (string, map[string]int, error) {
	t := &translator{rs: []rune(p), names: map[string]int{}, cls: cls}
	if err := t.run(); err != nil {
		return "", nil, err
	}
	return t.b.String(), t.names, nil
}

func (t *translator) errorf(format string, a ...any) error {
	return fmt.Errorf("pyre: "+format+" at position %d", append(a, t.i)...)
}

func (t *translator) peek(k int) rune {
	if t.i+k < len(t.rs) {
		return t.rs[t.i+k]
	}
	return -1
}

func (t *translator) run() error {
	if err := t.leadingFlags(); err != nil {
		return err
	}
	for t.i < len(t.rs) {
		var err error
		switch c := t.rs[t.i]; c {
		case '\\':
			err = t.escape()
		case '[':
			err = t.class()
		case '(':
			err = t.group()
		case '{':
			t.brace()
		case '^', '$', '.', '|', '?', '*', '+', ')', '}':
			t.b.WriteRune(c)
			t.i++
		default:
			t.literal(c, false)
			t.i++
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (t *translator) leadingFlags() error {
	for t.peek(0) == '(' && t.peek(1) == '?' {
		j := t.i + 2
		for j < len(t.rs) && strings.ContainsRune("aiLmsux", t.rs[j]) {
			j++
		}
		if j == t.i+2 || j >= len(t.rs) || t.rs[j] != ')' {
			return nil
		}
		var keep []rune
		for _, f := range t.rs[t.i+2 : j] {
			switch f {
			case 'i':
				t.fold = true
			case 'm', 's':
				keep = append(keep, f)
			case 'a', 'L', 'x':
				return t.errorf("unsupported flag %q", f)
			}
		}
		if len(keep) > 0 {
			t.b.WriteString("(?" + string(keep) + ")")
		}
		t.i = j + 1
	}
	return nil
}

func (t *translator) literal(r rune, escaped bool) {
	if t.fold && sreCased(r) {
		lowered := map[rune]bool{}
		addLowered(lowered, r)
		if s := foldMatches(lowered); len(s) > 1 || s[0][0] != s[0][1] {
			t.b.WriteString(s.class())
			return
		}
	}
	if escaped {
		t.b.WriteString(escRune(r))
	} else {
		t.b.WriteRune(r)
	}
}

func (t *translator) hex(n int) (rune, error) {
	if t.i+n > len(t.rs) {
		return 0, t.errorf("incomplete escape")
	}
	v, err := strconv.ParseUint(string(t.rs[t.i:t.i+n]), 16, 32)
	if err != nil || v > unicode.MaxRune {
		return 0, t.errorf("bad escape")
	}
	t.i += n
	return rune(v), nil
}

func isOctal(r rune) bool { return r >= '0' && r <= '7' }

// escapedRune reads the escape after a backslash that stands for one code point; ok is false when
// the escape is something else. Outside a class \1-\7 start an octal escape only with three digits.
func (t *translator) escapedRune(e rune, inClass bool) (r rune, ok bool, err error) {
	switch {
	case e == 'x':
		r, err = t.hex(2)
	case e == 'u':
		r, err = t.hex(4)
	case e == 'U':
		r, err = t.hex(8)
	case e == 'N':
		err = t.errorf(`unsupported \N escape`)
	case controlEscapes[e] != 0:
		r = controlEscapes[e]
	case isOctal(e) && (inClass || e == '0' || (isOctal(t.peek(0)) && isOctal(t.peek(1)))):
		v := int(e - '0')
		for k := 0; k < 2 && isOctal(t.peek(0)); k++ {
			v = v*8 + int(t.peek(0)-'0')
			t.i++
		}
		if v > 0o377 {
			err = t.errorf("octal escape out of range")
		}
		r = rune(v)
	case e < 0x80 && (unicode.IsLetter(e) || unicode.IsDigit(e)):
		return 0, false, nil
	default:
		r = e
	}
	return r, err == nil, err
}

func (t *translator) escape() error {
	e := t.peek(1)
	if e < 0 {
		return t.errorf("bad escape (end of pattern)")
	}
	t.i += 2
	if s, ok := t.cls.categories[e]; ok {
		t.b.WriteString(s.class())
		return nil
	}
	switch e {
	case 'b':
		t.b.WriteString(t.cls.wordBoundary)
		return nil
	case 'B':
		t.b.WriteString(t.cls.wordNonBound)
		return nil
	case 'A':
		t.b.WriteString(`\A`)
		return nil
	case 'Z':
		t.b.WriteString(`\z`)
		return nil
	}
	r, ok, err := t.escapedRune(e, false)
	if err != nil {
		return err
	}
	if ok {
		t.literal(r, true)
		return nil
	}
	if e >= '1' && e <= '9' {
		if t.fold {
			return t.errorf("backreference under IGNORECASE is not supported")
		}
		n := int(e - '0')
		if d := t.peek(0); d >= '0' && d <= '9' {
			n = n*10 + int(d-'0')
			t.i++
		}
		fmt.Fprintf(&t.b, `(?:\%d)`, n)
		return nil
	}
	return t.errorf("bad escape \\%c", e)
}

// classAtom reads one class member: a code point, or a category escape returned as cat.
func (t *translator) classAtom() (r rune, cat rset, err error) {
	c := t.rs[t.i]
	if c != '\\' {
		t.i++
		return c, nil, nil
	}
	e := t.peek(1)
	if e < 0 {
		return 0, nil, t.errorf("bad escape (end of pattern)")
	}
	t.i += 2
	if s, ok := t.cls.categories[e]; ok {
		return 0, s, nil
	}
	if e == 'b' {
		return '\b', nil, nil
	}
	r, ok, err := t.escapedRune(e, true)
	if err == nil && !ok {
		err = t.errorf("bad escape \\%c", e)
	}
	return r, nil, err
}

func (t *translator) class() error {
	t.i++
	negate := t.peek(0) == '^'
	if negate {
		t.i++
	}
	var lits, rngs rset
	var cats []rset
	for first := true; ; first = false {
		if t.i >= len(t.rs) {
			return t.errorf("unterminated character set")
		}
		if t.rs[t.i] == ']' && !first {
			t.i++
			break
		}
		lo, cat, err := t.classAtom()
		if err != nil {
			return err
		}
		if cat != nil {
			cats = append(cats, cat)
			continue
		}
		if t.peek(0) != '-' || t.peek(1) == ']' || t.peek(1) < 0 {
			lits = append(lits, [2]rune{lo, lo})
			continue
		}
		t.i++
		hi, cat2, err := t.classAtom()
		if err != nil {
			return err
		}
		if cat2 != nil || hi < lo {
			return t.errorf("bad character range")
		}
		rngs = append(rngs, [2]rune{lo, hi})
	}
	set := t.classSet(lits, rngs, cats)
	if negate {
		set = set.complement()
	}
	t.b.WriteString(set.class())
	return nil
}

// classSet is the set of code points a class (without its negation) matches. Under IGNORECASE a
// class with a cased member matches c when sreLower(c) is in the lowered members; a class of one
// distinct literal is a literal, and members above the BMP keep the CPython compiler's handling.
func (t *translator) classSet(lits, rngs rset, cats []rset) rset {
	all := slices.Concat(lits, rngs)
	for _, c := range cats {
		all = append(all, c...)
	}
	if !t.fold {
		return all.normalize()
	}
	lowered := map[rune]bool{}
	if distinct := lits.normalize(); len(distinct) == 1 && distinct[0][0] == distinct[0][1] && len(rngs) == 0 && len(cats) == 0 {
		if r := distinct[0][0]; sreCased(r) {
			addLowered(lowered, r)
			return foldMatches(lowered)
		}
		return distinct
	}
	var tailLits []rune
	var tailRngs rset
	cased := false
	for _, r := range lits {
		if r[0] > 0xFFFF {
			tailLits = append(tailLits, r[0])
			cased = true
			continue
		}
		addLowered(lowered, r[0])
		cased = cased || sreCased(r[0])
	}
	for _, g := range rngs {
		for r := g[0]; r <= min(g[1], 0xFFFF); r++ {
			addLowered(lowered, r)
			cased = cased || sreCased(r)
		}
		if g[1] > 0xFFFF {
			tailRngs = append(tailRngs, g)
			cased = true
		}
	}
	if !cased {
		return all.normalize()
	}
	if len(tailLits) == 0 && len(tailRngs) == 0 && len(cats) == 0 {
		return foldMatches(lowered)
	}
	member := func(l rune) bool {
		if lowered[l] || slices.Contains(tailLits, l) {
			return true
		}
		for _, g := range tailRngs {
			if u := unicode.ToUpper(l); (g[0] <= l && l <= g[1]) || (g[0] <= u && u <= g[1]) {
				return true
			}
		}
		for _, c := range cats {
			if c.contains(l) {
				return true
			}
		}
		return false
	}
	var s rset
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if member(sreLower(r)) {
			s = append(s, [2]rune{r, r})
		}
	}
	return s.normalize()
}

func (t *translator) group() error {
	rest := string(t.rs[t.i+1:])
	switch {
	case !strings.HasPrefix(rest, "?"):
		t.groups++
		t.b.WriteRune('(')
		t.i++
	case strings.HasPrefix(rest, "?P<"):
		end := strings.IndexByte(rest, '>')
		if end < 0 {
			return t.errorf("missing >, unterminated name")
		}
		t.groups++
		t.names[rest[3:end]] = t.groups
		t.i += 1 + len([]rune(rest[:end+1]))
		t.b.WriteRune('(')
	case strings.HasPrefix(rest, "?P="):
		end := strings.IndexByte(rest, ')')
		if end < 0 {
			return t.errorf("missing ), unterminated name")
		}
		n, ok := t.names[rest[3:end]]
		if !ok {
			return t.errorf("unknown group name %q", rest[3:end])
		}
		if t.fold {
			return t.errorf("backreference under IGNORECASE is not supported")
		}
		t.i += 1 + len([]rune(rest[:end+1]))
		fmt.Fprintf(&t.b, `(?:\%d)`, n)
	case strings.HasPrefix(rest, "?#"):
		end := strings.IndexByte(rest, ')')
		if end < 0 {
			return t.errorf("missing ), unterminated comment")
		}
		t.i += 1 + len([]rune(rest[:end+1]))
	default:
		for _, p := range []string{"?:", "?=", "?!", "?<=", "?<!", "?>"} {
			if strings.HasPrefix(rest, p) {
				t.b.WriteString("(" + p)
				t.i += 1 + len(p)
				return nil
			}
		}
		return t.errorf("unsupported group syntax")
	}
	return nil
}

func (t *translator) brace() {
	j := t.i + 2
	for j < len(t.rs) && t.rs[j] >= '0' && t.rs[j] <= '9' {
		j++
	}
	if t.peek(1) == ',' && j > t.i+2 && j < len(t.rs) && t.rs[j] == '}' {
		t.b.WriteString("{0,")
		t.i += 2
		return
	}
	t.b.WriteRune('{')
	t.i++
}
