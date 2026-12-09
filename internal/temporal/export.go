package temporal

import (
	"strings"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

// Locale is the en, ru or de locale data that the date search shares with language detection.
type Locale struct{ l *locale }

// NewLocale returns the locale of code (en, ru or de), or nil.
func NewLocale(code string) *Locale {
	l := newLocale(code)
	if l == nil {
		return nil
	}
	return &Locale{l}
}

// Simplify lowercases s and applies the locale's simplifications and the Russian compound ordinals.
func (L *Locale) Simplify(s string) string { return L.l.simplify(s) }

// Sentences returns the non-empty pieces of s between sentence boundaries.
func (L *Locale) Sentences(s string) []string { return L.l.sentences(s) }

// SplitKnownWords splits s around the locale's dictionary words, dropping formatting.
func (L *Locale) SplitKnownWords(s string) []string { return L.l.splitKnownWords(s) }

// RxCompile compiles a pattern with Unicode \w \d \s and possessive \d++ and \d*+.
func RxCompile(p string) *pyre.Regexp { return rxCompile(atomicPattern(p)) }

// RxWord, RxDigit and RxSpace are the Unicode \w, \d and \s.
func RxWord(r rune) bool  { return rxWord(r) }
func RxDigit(r rune) bool { return rxDigit(r) }
func RxSpace(r rune) bool { return rxSpace(r) }

// PyIsDigit reports whether s is non-empty and all digits, superscripts included.
func PyIsDigit(s string) bool { return pyIsDigit(s) }

// DecimalValue is the value of a string of decimal digits of any script.
func DecimalValue(s string) int { return decimalValue(s) }

// NormalizeUnicode is NFKD without the nonspacing marks.
func NormalizeUnicode(s string) string { return normalizeUnicode(s) }

// PopTZOffset returns s without its timezone tokens, and the offset in seconds of the first one,
// if any.
func PopTZOffset(s string) (string, int, bool) {
	out, offset, ok := searchAndPopTZ(s)
	if !ok {
		return s, 0, false
	}
	return popExtraTZ(out, offset), offset, true
}

// foldScoped rewrites the scoped (?i:...) groups of a pattern as plain groups whose
// cased letters are classes of their case variants, since pyre takes flags for the whole pattern.
func foldScoped(p string) string {
	rs := []rune(p)
	var b strings.Builder
	depth, scoped := 0, -1
	inClass := false
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '\\' && i+1 < len(rs):
			b.WriteRune(r)
			b.WriteRune(rs[i+1])
			i++
			continue
		case inClass:
			if r == ']' {
				inClass = false
				b.WriteRune(r)
				continue
			}
			if scoped >= 0 {
				b.WriteString(foldVariants(r))
				continue
			}
		case r == '[':
			inClass = true
			b.WriteRune(r)
			if scoped >= 0 && i+1 < len(rs) && rs[i+1] == '^' {
				panic("temporal: negated class in a scoped (?i:) group")
			}
			continue
		case r == '(' && strings.HasPrefix(string(rs[i:min(i+4, len(rs))]), "(?i:"):
			if scoped >= 0 {
				panic("temporal: nested scoped (?i:) groups")
			}
			scoped = depth
			depth++
			b.WriteString("(?:")
			i += 3
			continue
		case r == '(':
			depth++
		case r == ')':
			depth--
			if depth == scoped {
				scoped = -1
			}
		case scoped >= 0 && foldVariants(r) != string(r):
			b.WriteString("[" + foldVariants(r) + "]")
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func foldVariants(r rune) string {
	out := []rune{r}
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		out = append(out, f)
	}
	return string(out)
}
