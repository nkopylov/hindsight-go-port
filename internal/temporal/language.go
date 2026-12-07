package temporal

import (
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

var symbolSet = map[rune]bool{}

func init() {
	for _, r := range "0123456789 /-)(.:\\,'" {
		symbolSet[r] = true
	}
}

// normalizeUnicode is dateparser's normalize_unicode: NFKD without the nonspacing marks.
func normalizeUnicode(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, norm.NFKD.String(s))
}

func runeSet(s string) map[rune]bool {
	m := map[rune]bool{}
	for _, r := range s {
		m[r] = true
	}
	return m
}

func intersects(a, b map[rune]bool) bool {
	for r := range a {
		if b[r] {
			return true
		}
	}
	return false
}

func equalSets(a, b map[rune]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for r := range a {
		if !b[r] {
			return false
		}
	}
	return true
}

// characterCheck narrows the candidate locales by the characters of text: symbols only → the first
// locale; a character unique to one locale → that locale; else the locales sharing a character.
func characterCheck(text string, locs []*locale) []*locale {
	lowered := pyfmt.Lower(text)
	chars := runeSet(lowered)
	onlySymbols := true
	for r := range chars {
		if !symbolSet[r] {
			onlySymbols = false
			break
		}
	}
	if onlySymbols {
		return locs[:min(1, len(locs))]
	}
	for i, l := range locs {
		for r := range l.wordchars {
			if !uniqueTo(r, i, locs) {
				continue
			}
			if strings.Contains(lowered, pyfmt.Lower(string(r))) {
				return []*locale{l}
			}
		}
	}
	var out []*locale
	for _, l := range locs {
		if intersects(chars, l.wordchars) {
			out = append(out, l)
		}
	}
	return out
}

func uniqueTo(r rune, i int, locs []*locale) bool {
	for j, o := range locs {
		if j != i && !equalSets(o.wordchars, locs[i].wordchars) && o.wordchars[r] {
			return false
		}
	}
	return true
}

func bestLanguage(text string, locs []*locale) (string, bool) {
	cands := characterCheck(text, locs)
	t := normalizeUnicode(pyfmt.Lower(text))
	if len(cands) == 1 {
		return cands[0].code, true
	}
	texts := []string{t}
	if stripped := popTZ(t); stripped != t {
		texts = append(texts, stripped)
	}
	best, bestCounts := "", [4]int{}
	found := false
	for _, l := range cands {
		for _, ct := range texts {
			c := l.countApplicability(ct)
			if c[0] == 0 && c[1] == 0 {
				continue
			}
			k := [4]int{c[0], c[1], c[0], c[1]}
			if !found || slices.Compare(k[:], bestCounts[:]) > 0 {
				best, bestCounts, found = l.code, k, true
			}
			break
		}
	}
	return best, found
}
