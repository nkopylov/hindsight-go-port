package jsonparse

import (
	"unicode"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

//go:generate go run ./internal/gentables

// eof stands for Python's None from get_char_at past either end of the text.
const eof rune = -1

func isSpace(r rune) bool { return r >= 0 && unicode.Is(pySpace, r) }
func isAlpha(r rune) bool { return r >= 0 && unicode.Is(pyAlpha, r) }
func isAlnum(r rune) bool { return r >= 0 && unicode.Is(pyAlnum, r) }
func isDigit(r rune) bool { return r >= 0 && unicode.Is(pyDigit, r) }

func isDelim(r rune) bool { return r == '"' || r == '\'' || r == '“' || r == '”' }

func isOpener(r rune) bool { return r == '[' || r == '{' || r == '(' }

func closerOf(r rune) rune {
	switch r {
	case '[':
		return ']'
	case '{':
		return '}'
	}
	return ')'
}

// lowerIs reports whether str(r).lower() == string(c).
func lowerIs(r rune, c rune) bool {
	if r < utf8.RuneSelf {
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		return r == c
	}
	return r >= 0 && pyfmt.Lower(string(r)) == string(c)
}

// runes decodes s code point by code point, reading lone surrogates in their generalized UTF-8
// form (DV-12); any other invalid byte becomes U+FFFD.
func runes(s string) []rune {
	out := make([]rune, 0, len(s))
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 && i+2 < len(s) && s[i] == 0xed && s[i+1]&0xe0 == 0xa0 && s[i+2]&0xc0 == 0x80 {
			r, n = 0xd000|rune(s[i+1]&0x3f)<<6|rune(s[i+2]&0x3f), 3
		}
		out = append(out, r)
		i += n
	}
	return out
}

// str encodes code points back, lone surrogates in generalized UTF-8.
func str(rs []rune) string {
	b := make([]byte, 0, len(rs))
	for _, r := range rs {
		if r >= 0xd800 && r <= 0xdfff {
			b = append(b, 0xed, 0x80|byte(r>>6&0x3f), 0x80|byte(r&0x3f))
		} else {
			b = utf8.AppendRune(b, r)
		}
	}
	return string(b)
}

func rstrip(rs []rune) []rune {
	n := len(rs)
	for n > 0 && isSpace(rs[n-1]) {
		n--
	}
	return rs[:n]
}

func lstrip(rs []rune) []rune {
	i := 0
	for i < len(rs) && isSpace(rs[i]) {
		i++
	}
	return rs[i:]
}

// pySlice is s[lo:hi] with Python's negative wrap and clamping.
func pySlice(s []rune, lo, hi int) []rune {
	n := len(s)
	norm := func(i int) int {
		if i < 0 {
			i += n
			if i < 0 {
				return 0
			}
		}
		return min(i, n)
	}
	lo, hi = norm(lo), norm(hi)
	if lo >= hi {
		return nil
	}
	return s[lo:hi]
}
