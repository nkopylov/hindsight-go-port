package tokenizer

import (
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
)

var patterns = map[string]string{
	"o200k_base": strings.Join([]string{
		`[^\r\n\p{L}\p{N}]?[\p{Lu}\p{Lt}\p{Lm}\p{Lo}\p{M}]*[\p{Ll}\p{Lm}\p{Lo}\p{M}]+(?i:'s|'t|'re|'ve|'m|'ll|'d)?`,
		`[^\r\n\p{L}\p{N}]?[\p{Lu}\p{Lt}\p{Lm}\p{Lo}\p{M}]+[\p{Ll}\p{Lm}\p{Lo}\p{M}]*(?i:'s|'t|'re|'ve|'m|'ll|'d)?`,
		`\p{N}{1,3}`,
		` ?[^\s\p{L}\p{N}]+[\r\n/]*`,
		`\s*[\r\n]+`,
		`\s+(?!\S)`,
		`\s+`,
	}, "|"),
	"cl100k_base": `(?i:'s|'t|'re|'ve|'m|'ll|'d)|[^\r\n\p{L}\p{N}]?\p{L}+|\p{N}{1,3}| ?[^\s\p{L}\p{N}]+[\r\n]*|\s*[\r\n]+|\s+(?!\S)|\s+`,
}

func patternPieces(re *regexp2.Regexp, s string) []string {
	runes := []rune(s)
	seen := slices.Clone(runes)
	for i, r := range runes {
		if j := sort.Search(len(standIns), func(k int) bool { return standIns[k].hi >= r }); j < len(standIns) && r >= standIns[j].lo {
			seen[i] = standIns[j].rep
		}
	}
	var out []string
	m, _ := re.FindRunesMatch(seen)
	for m != nil {
		out = append(out, string(runes[m.Index:m.Index+m.Length]))
		m, _ = re.FindNextMatch(m)
	}
	return out
}

func splitPieces(split func(string, int) int, s string) []string {
	var out []string
	for i := 0; i < len(s); {
		end := split(s, i)
		out = append(out, s[i:end])
		i = end
	}
	return out
}

// TestSplitMatchesPattern compares the splitters with the patterns run by a regular-expression engine.
func TestSplitMatchesPattern(t *testing.T) {
	alphabet := []rune("aabzABZ'''sStTrReEvVmMlLdD  \t\r\n\n//.,-!?\"_019²яЯéÉ中🧠" +
		"\u0301\u0301\u02b0\u05d0\u01c5\u017f\u212a\u00a0\u0085\u2028\u3000\u200d\u0660\u1c89\U0001e6fe\ufffd")
	for name, pattern := range patterns {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			re := regexp2.MustCompile(pattern, regexp2.None)
			check := func(s string) {
				if got, want := splitPieces(splitters[name], s), patternPieces(re, s); !slices.Equal(got, want) {
					t.Fatalf("%q: got %q, want %q", s, got, want)
				}
			}
			r := rand.New(rand.NewPCG(rand.Uint64(), 6))
			for range 200_000 {
				b := make([]rune, 1+r.IntN(12))
				for i := range b {
					b[i] = alphabet[r.IntN(len(alphabet))]
				}
				check(string(b))
			}
			for c := rune(0); c <= utf8.MaxRune; c++ {
				if c >= 0xD800 && c <= 0xDFFF || c > 0x34000 && c < 0xE0000 || c > 0xE0200 {
					continue
				}
				x := string(c)
				check("a" + x + "a 1" + x + "1 A" + x + "'s " + x + "B" + x + "\n" + x + x + "b")
			}
		})
	}
}

func BenchmarkCount(b *testing.B) {
	e := mustGet(b, Default)
	text := strings.Repeat("Alice moved to Berlin in March 2026, and she's working as a nurse at the Charité.\n", 50)
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		e.Count(text)
	}
}
