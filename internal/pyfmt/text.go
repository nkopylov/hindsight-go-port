package pyfmt

import (
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

//go:generate go run ./internal/gentables

// End is a slice bound past any string's end, standing for an omitted stop.
const End = math.MaxInt

func isSpaceRune(r rune) bool { return unicode.Is(pySpace, r) }

// IsSpace is str.isspace: s is non-empty and every code point is whitespace.
func IsSpace(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !isSpaceRune(r) {
			return false
		}
	}
	return true
}

// Strip is str.strip() with the str.isspace whitespace set.
func Strip(s string) string { return strings.TrimFunc(s, isSpaceRune) }

// LStrip is str.lstrip().
func LStrip(s string) string { return strings.TrimLeftFunc(s, isSpaceRune) }

// RStrip is str.rstrip().
func RStrip(s string) string { return strings.TrimRightFunc(s, isSpaceRune) }

// StripChars is str.strip(chars): chars is a set of code points.
func StripChars(s, chars string) string { return strings.Trim(s, chars) }

// LStripChars is str.lstrip(chars).
func LStripChars(s, chars string) string { return strings.TrimLeft(s, chars) }

// RStripChars is str.rstrip(chars).
func RStripChars(s, chars string) string { return strings.TrimRight(s, chars) }

// Split is str.split() without arguments: fields between runs of whitespace, never nil.
func Split(s string) []string {
	f := strings.FieldsFunc(s, isSpaceRune)
	if f == nil {
		return []string{}
	}
	return f
}

func isLineBreak(r rune) bool {
	switch r {
	case '\n', '\v', '\f', '\r', 0x1C, 0x1D, 0x1E, 0x85, 0x2028, 0x2029:
		return true
	}
	return false
}

// SplitLines is str.splitlines(keepends), never nil.
func SplitLines(s string, keepends bool) []string {
	out := []string{}
	start := 0
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if !isLineBreak(r) {
			i += n
			continue
		}
		end := i + n
		if r == '\r' && end < len(s) && s[end] == '\n' {
			end++
		}
		if keepends {
			out = append(out, s[start:end])
		} else {
			out = append(out, s[start:i])
		}
		start, i = end, end
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// Len is len(s) in code points.
func Len(s string) int { return utf8.RuneCountInString(s) }

// Slice is s[start:stop] over code points, with Python's negative indices and clamping.
// Pass 0 for an omitted start and End for an omitted stop.
func Slice(s string, start, stop int) string {
	rs := []rune(s)
	n := len(rs)
	clamp := func(i int) int {
		if i < 0 {
			i += n
		}
		return min(max(i, 0), n)
	}
	start, stop = clamp(start), clamp(stop)
	if stop <= start {
		return ""
	}
	return string(rs[start:stop])
}

// Lower is str.lower(): full case mapping, with the final-sigma rule for U+03A3.
func Lower(s string) string {
	var rs []rune
	var b strings.Builder
	b.Grow(len(s))
	k := 0
	for _, r := range s {
		if r == 'Σ' && rs == nil {
			rs = []rune(s)
		}
		writeLower(&b, rs, k, r)
		k++
	}
	return b.String()
}

func writeLower(b *strings.Builder, rs []rune, i int, r rune) {
	switch {
	case r == 'Σ':
		b.WriteRune(sigmaLower(rs, i))
	case lowerSpecial[r] != "":
		b.WriteString(lowerSpecial[r])
	default:
		b.WriteRune(unicode.ToLower(r))
	}
}

func writeTitle(b *strings.Builder, r rune) {
	if m := titleSpecial[r]; m != "" {
		b.WriteString(m)
	} else {
		b.WriteRune(unicode.ToTitle(r))
	}
}

// Title is str.title(): a code point after a cased one is lowercased, any other is titlecased.
func Title(s string) string {
	rs := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	prevCased := false
	for i, r := range rs {
		if prevCased {
			writeLower(&b, rs, i, r)
		} else {
			writeTitle(&b, r)
		}
		prevCased = unicode.Is(pyCased, r) || unicode.Is(pyCasedIgnorable, r)
	}
	return b.String()
}

// Capitalize is str.capitalize(): the first code point titlecased, the rest lowercased.
func Capitalize(s string) string {
	rs := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	for i, r := range rs {
		if i == 0 {
			writeTitle(&b, r)
		} else {
			writeLower(&b, rs, i, r)
		}
	}
	return b.String()
}

func sigmaLower(rs []rune, i int) rune {
	j := i - 1
	for j >= 0 && unicode.Is(pyCaseIgnorable, rs[j]) {
		j--
	}
	if j < 0 || !unicode.Is(pyCased, rs[j]) {
		return 'σ'
	}
	j = i + 1
	for j < len(rs) && unicode.Is(pyCaseIgnorable, rs[j]) {
		j++
	}
	if j < len(rs) && unicode.Is(pyCased, rs[j]) {
		return 'σ'
	}
	return 'ς'
}

// Upper is str.upper(): full case mapping ("ß" → "SS").
func Upper(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if m := upperSpecial[r]; m != "" {
			b.WriteString(m)
		} else {
			b.WriteRune(unicode.ToUpper(r))
		}
	}
	return b.String()
}

// CaseFold is str.casefold(): full case folding ("ß" → "ss").
func CaseFold(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if m := foldSpecial[r]; m != "" {
			b.WriteString(m)
		} else {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}
