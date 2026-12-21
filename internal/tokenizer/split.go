package tokenizer

import (
	"sync"
	"unicode"
	"unicode/utf8"
)

// The splitters cut text into the pieces the two vocabularies' patterns match (split_test.go has the
// patterns), without a regular-expression engine: a pattern's backtracking is worked out per case.
var splitters = map[string]func(s string, i int) int{"o200k_base": splitO200k, "cl100k_base": splitCl100k}

const (
	clsLower  uint8 = 1 << iota // Ll
	clsUpper                    // Lu, Lt
	clsCommon                   // Lm, Lo: letters with no case
	clsMark                     // M
	clsNumber                   // N
	clsSpace                    // \s, with the line breaks
	clsBreak                    // \r, \n

	clsLetter = clsLower | clsUpper | clsCommon
	// clsHead and clsTail are the o200k pattern's two letter classes.
	clsHead = clsUpper | clsCommon | clsMark
	clsTail = clsLower | clsCommon | clsMark
)

type standIn struct{ lo, hi, rep rune }

// classes has the class of every code point. A code point whose class changed after Unicode 15.0
// has the newer one.
var classes = sync.OnceValue(func() []uint8 {
	t := make([]uint8, utf8.MaxRune+1)
	add := func(tab *unicode.RangeTable, c uint8) {
		for _, r := range tab.R16 {
			for x := rune(r.Lo); x <= rune(r.Hi); x += rune(r.Stride) {
				t[x] |= c
			}
		}
		for _, r := range tab.R32 {
			for x := rune(r.Lo); x <= rune(r.Hi); x += rune(r.Stride) {
				t[x] |= c
			}
		}
	}
	add(unicode.Ll, clsLower)
	add(unicode.Lu, clsUpper)
	add(unicode.Lt, clsUpper)
	add(unicode.Lm, clsCommon)
	add(unicode.Lo, clsCommon)
	add(unicode.M, clsMark)
	add(unicode.N, clsNumber)
	add(unicode.White_Space, clsSpace)
	t['\r'] |= clsBreak
	t['\n'] |= clsBreak
	for _, s := range standIns {
		for x := s.lo; x <= s.hi; x++ {
			t[x] = t[s.rep]
		}
	}
	return t
})

// class is the class of the code point at s[i:] and its length; 0, 0 at the end.
func class(t []uint8, s string, i int) (uint8, int) {
	if i >= len(s) {
		return 0, 0
	}
	if c := s[i]; c < utf8.RuneSelf {
		return t[c], 1
	}
	r, w := utf8.DecodeRuneInString(s[i:])
	return t[r], w
}

// run is the end of the longest run of code points of the classes c from i.
func run(t []uint8, s string, i int, c uint8) int {
	for {
		k, w := class(t, s, i)
		if k&c == 0 {
			return i
		}
		i += w
	}
}

// contraction is the end of (?i:'s|'t|'re|'ve|'m|'ll|'d) at i, or i.
func contraction(s string, i int) int {
	if i+1 >= len(s) || s[i] != '\'' {
		return i
	}
	c := s[i+1] | 0x20
	switch c {
	case 's', 't', 'm', 'd':
		return i + 2
	case 'r', 'v', 'l':
		if i+2 < len(s) {
			if d := s[i+2] | 0x20; c == 'l' && d == 'l' || c != 'l' && d == 'e' {
				return i + 3
			}
		}
	}
	return i
}

func splitO200k(s string, i int) int {
	t := classes()
	k, w := class(t, s, i)
	if k&(clsLetter|clsNumber|clsBreak) == 0 {
		// The optional leading character is taken when letters follow it. A leading mark is a letter of the
		// first alternative too, which wins over the second with the mark in front.
		if end, first := word(t, s, i+w); end > i+w && (first || k&clsMark == 0) {
			return contraction(s, end)
		}
		if k&clsMark != 0 {
			return contraction(s, i+w)
		}
	}
	if end, _ := word(t, s, i); end > i {
		return contraction(s, end)
	}
	return splitRest(t, s, i, k, w, true)
}

// word matches the letters of the first alternative, [head]*[tail]+, else of the second, [head]+[tail]*,
// from i, and says whether it was the first; it returns i when neither matches.
func word(t []uint8, s string, i int) (end int, first bool) {
	p, lastCommon := i, -1
	for {
		k, w := class(t, s, p)
		if k&clsHead == 0 {
			if k&clsTail != 0 {
				return run(t, s, p, clsTail), true
			}
			break
		}
		p += w
		if k&clsTail != 0 {
			lastCommon = p
		}
	}
	if lastCommon >= 0 {
		return lastCommon, true
	}
	return p, false
}

func splitCl100k(s string, i int) int {
	t := classes()
	if end := contraction(s, i); end > i {
		return end
	}
	k, w := class(t, s, i)
	if k&(clsLetter|clsNumber|clsBreak) == 0 {
		if end := run(t, s, i+w, clsLetter); end > i+w {
			return end
		}
	}
	if k&clsLetter != 0 {
		return run(t, s, i, clsLetter)
	}
	return splitRest(t, s, i, k, w, false)
}

// splitRest matches the alternatives after the words: \p{N}{1,3}, ` ?[^\s\p{L}\p{N}]+[\r\n]*` (with / among
// the trailing characters when slash is set), \s*[\r\n]+, \s+(?!\S) and \s+.
func splitRest(t []uint8, s string, i int, k uint8, w int, slash bool) int {
	if k&clsNumber != 0 {
		i += w
		for range 2 {
			k, w = class(t, s, i)
			if k&clsNumber == 0 {
				break
			}
			i += w
		}
		return i
	}
	p := i
	if s[i] == ' ' {
		p++
	}
	if end := other(t, s, p); end > p {
		for end < len(s) && (s[end] == '\r' || s[end] == '\n' || slash && s[end] == '/') {
			end++
		}
		return end
	}
	end, last, lastBreak := i, i, -1
	for {
		k, w = class(t, s, end)
		if k&clsSpace == 0 {
			break
		}
		last = end
		end += w
		if k&clsBreak != 0 {
			lastBreak = end
		}
	}
	switch {
	case lastBreak >= 0:
		return lastBreak
	case end < len(s) && last > i:
		return last
	}
	return end
}

// other is the end of the run [^\s\p{L}\p{N}]* from i.
func other(t []uint8, s string, i int) int {
	for i < len(s) {
		k, w := class(t, s, i)
		if k&(clsSpace|clsLetter|clsNumber) != 0 {
			break
		}
		i += w
	}
	return i
}
