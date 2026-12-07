package entities

import (
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/difflib"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// MinTokenSimilarity is the sequence ratio at which two words count as the same word.
const MinTokenSimilarity = 0.6

func isTrgmWord(r rune) bool { return r != '_' && pyre.IsWord(r) }

// TrgmWords are the pg_trgm words of s: maximal runs of letters and digits, underscore excluded.
func TrgmWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !isTrgmWord(r) })
}

// TrigramSet is the pg_trgm trigram set of text.
func TrigramSet(text string) tags.Trigrams { return tags.TrigramSet(text) }

// TrigramSetSimilarity is the Jaccard index of two trigram sets, 0 when both are empty.
func TrigramSetSimilarity(a, b tags.Trigrams) float64 { return tags.TrigramSetSimilarity(a, b) }

// TokensMatch reports whether two words are plausibly the same word: equal, one a prefix of the
// other, or a sequence ratio of at least MinTokenSimilarity.
func TokensMatch(a, b string) bool {
	return a == b || strings.HasPrefix(a, b) || strings.HasPrefix(b, a) || difflib.Ratio(a, b) >= MinTokenSimilarity
}

// NumbersIn lists the numbers of a name, each run of digits and dotted digit groups with leading
// zeros stripped and an all-zero second part dropped ("UA0123" gives "123", "4.0" gives "4").
// Duplicates are kept; callers compare them as sets.
func NumbersIn(name string) []string {
	rs := []rune(name)
	var out []string
	for i := 0; i < len(rs); {
		if !pyre.IsDigit(rs[i]) {
			i++
			continue
		}
		var parts []string
		start := i
		for i < len(rs) && pyre.IsDigit(rs[i]) {
			i++
		}
		parts = append(parts, string(rs[start:i]))
		for i+1 < len(rs) && rs[i] == '.' && pyre.IsDigit(rs[i+1]) {
			start = i + 1
			i++
			for i < len(rs) && pyre.IsDigit(rs[i]) {
				i++
			}
			parts = append(parts, string(rs[start:i]))
		}
		parts[0] = strings.TrimLeft(parts[0], "0")
		if parts[0] == "" {
			parts[0] = "0"
		}
		if len(parts) == 2 && strings.Trim(parts[1], "0") == "" {
			parts = parts[:1]
		}
		out = append(out, strings.Join(parts, "."))
	}
	return out
}

func hasExtra(a, b []string) bool {
	for _, x := range a {
		found := false
		for _, y := range b {
			if x == y {
				found = true
				break
			}
		}
		if !found {
			return true
		}
	}
	return false
}

// TokensAreCompatible reports whether two names agree word by word: not when each has a number
// the other lacks; always when both have fewer than two words; otherwise when every word of the
// shorter name matches some word of the longer.
func TokensAreCompatible(a, b string) bool {
	na, nb := NumbersIn(a), NumbersIn(b)
	if hasExtra(na, nb) && hasExtra(nb, na) {
		return false
	}
	ta, tb := TrgmWords(pyfmt.Lower(a)), TrgmWords(pyfmt.Lower(b))
	if len(ta) < 2 && len(tb) < 2 {
		return true
	}
	short, rest := ta, tb
	if len(ta) > len(tb) {
		short, rest = tb, ta
	}
	for _, w := range short {
		ok := false
		for _, o := range rest {
			if TokensMatch(w, o) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}
