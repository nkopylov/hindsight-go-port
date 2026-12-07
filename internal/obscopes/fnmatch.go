package obscopes

import (
	"fmt"
	"strings"
)

type globKind int

const (
	globLit globKind = iota
	globAny
	globClass
	globStar
)

type globItem struct {
	kind globKind
	r    rune
	cls  *charClass
}

type charClass struct {
	never, neg bool
	ranges     [][2]rune
}

func (c *charClass) match(r rune) bool {
	if c.never {
		return false
	}
	in := false
	for _, x := range c.ranges {
		if x[0] <= r && r <= x[1] {
			in = true
			break
		}
	}
	return in != c.neg
}

func (it globItem) match(r rune) bool {
	switch it.kind {
	case globAny:
		return true
	case globClass:
		return it.cls.match(r)
	}
	return it.r == r
}

// FnmatchCase reports whether name matches the shell pattern pat, case-sensitively: '*', '?'
// and '[...]' sets with '!' negation and ranges, as the standard glob translation defines them.
func FnmatchCase(name, pat string) (bool, error) {
	items, err := compileGlob([]rune(pat))
	if err != nil {
		return false, err
	}
	return matchGlob([]rune(name), items), nil
}

func compileGlob(pat []rune) ([]globItem, error) {
	var out []globItem
	n := len(pat)
	for i := 0; i < n; {
		c := pat[i]
		i++
		switch c {
		case '*':
			if len(out) == 0 || out[len(out)-1].kind != globStar {
				out = append(out, globItem{kind: globStar})
			}
		case '?':
			out = append(out, globItem{kind: globAny})
		case '[':
			j := i
			if j < n && pat[j] == '!' {
				j++
			}
			if j < n && pat[j] == ']' {
				j++
			}
			for j < n && pat[j] != ']' {
				j++
			}
			if j >= n {
				out = append(out, globItem{kind: globLit, r: '['})
				continue
			}
			cls, err := setClass(pat, i, j)
			if err != nil {
				return nil, err
			}
			i = j + 1
			out = append(out, cls)
		default:
			out = append(out, globItem{kind: globLit, r: c})
		}
	}
	return out, nil
}

// setClass builds the set pat[i:j] the way the glob translation spells it as a regex class,
// then reads that class back as the regex engine does.
func setClass(pat []rune, i, j int) (globItem, error) {
	stuff := string(pat[i:j])
	if !strings.ContainsRune(stuff, '-') {
		stuff = strings.ReplaceAll(stuff, `\`, `\\`)
	} else {
		var chunks [][]rune
		k := i + 1
		if pat[i] == '!' {
			k = i + 2
		}
		for {
			k = indexRune(pat, '-', k, j)
			if k < 0 {
				break
			}
			chunks = append(chunks, append([]rune(nil), pat[i:k]...))
			i = k + 1
			k += 3
		}
		if chunk := pat[i:j]; len(chunk) > 0 {
			chunks = append(chunks, append([]rune(nil), chunk...))
		} else {
			chunks[len(chunks)-1] = append(chunks[len(chunks)-1], '-')
		}
		for k := len(chunks) - 1; k > 0; k-- {
			prev := chunks[k-1]
			if prev[len(prev)-1] > chunks[k][0] {
				chunks[k-1] = append(prev[:len(prev)-1:len(prev)-1], chunks[k][1:]...)
				chunks = append(chunks[:k], chunks[k+1:]...)
			}
		}
		parts := make([]string, len(chunks))
		for x, ch := range chunks {
			parts[x] = strings.ReplaceAll(strings.ReplaceAll(string(ch), `\`, `\\`), "-", `\-`)
		}
		stuff = strings.Join(parts, "-")
	}
	var b strings.Builder
	for _, r := range stuff {
		if r == '&' || r == '~' || r == '|' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	stuff = b.String()
	switch {
	case stuff == "":
		return globItem{kind: globClass, cls: &charClass{never: true}}, nil
	case stuff == "!":
		return globItem{kind: globAny}, nil
	case stuff[0] == '!':
		stuff = "^" + stuff[1:]
	case stuff[0] == '^' || stuff[0] == '[':
		stuff = `\` + stuff
	}
	cls, err := parseRegexClass([]rune(stuff))
	if err != nil {
		return globItem{}, err
	}
	return globItem{kind: globClass, cls: cls}, nil
}

func indexRune(s []rune, r rune, from, to int) int {
	for x := max(from, 0); x < to; x++ {
		if s[x] == r {
			return x
		}
	}
	return -1
}

// parseRegexClass reads the body of a regex character class: a leading '^' negates, a backslash
// escapes the next character, and an unescaped '-' between two members makes a range.
func parseRegexClass(body []rune) (*charClass, error) {
	c := &charClass{}
	x := 0
	if x < len(body) && body[x] == '^' {
		c.neg = true
		x++
	}
	next := func() rune {
		r := body[x]
		x++
		if r == '\\' && x < len(body) {
			r = body[x]
			x++
		}
		return r
	}
	for x < len(body) {
		lo := next()
		if x+1 < len(body) && body[x] == '-' {
			x++
			hi := next()
			if hi < lo {
				return nil, fmt.Errorf("bad character range %c-%c", lo, hi)
			}
			c.ranges = append(c.ranges, [2]rune{lo, hi})
			continue
		}
		c.ranges = append(c.ranges, [2]rune{lo, lo})
	}
	return c, nil
}

// matchGlob matches the whole name: the segment before the first star anchors at the start, each
// interior segment takes its earliest match, and the last segment anchors at the end.
func matchGlob(name []rune, items []globItem) bool {
	var segs [][]globItem
	cur := []globItem{}
	for _, it := range items {
		if it.kind == globStar {
			segs = append(segs, cur)
			cur = []globItem{}
			continue
		}
		cur = append(cur, it)
	}
	segs = append(segs, cur)
	at := func(seg []globItem, pos int) bool {
		if pos+len(seg) > len(name) {
			return false
		}
		for k, it := range seg {
			if !it.match(name[pos+k]) {
				return false
			}
		}
		return true
	}
	if len(segs) == 1 {
		return len(name) == len(segs[0]) && at(segs[0], 0)
	}
	if !at(segs[0], 0) {
		return false
	}
	pos := len(segs[0])
	for _, seg := range segs[1 : len(segs)-1] {
		found := -1
		for p := pos; p+len(seg) <= len(name); p++ {
			if at(seg, p) {
				found = p
				break
			}
		}
		if found < 0 {
			return false
		}
		pos = found + len(seg)
	}
	last := segs[len(segs)-1]
	start := len(name) - len(last)
	return start >= pos && at(last, start)
}
