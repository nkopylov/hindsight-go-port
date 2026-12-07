package entities

import (
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

var propWords = []string{"john", "jane", "smith", "acme", "corp", "room", "101", "102", "sao", "são", "x", "ab", "İ", "σοφια", "東京"}

func genPropName(t *rapid.T, label string) string {
	return rapid.OneOf(
		rapid.Custom(func(t *rapid.T) string {
			ws := rapid.SliceOfN(rapid.SampledFrom(propWords), 1, 4).Draw(t, "words")
			sep := rapid.SampledFrom([]string{" ", "-", "_", "  ", "! "}).Draw(t, "sep")
			return strings.Join(ws, sep)
		}),
		rapid.String(),
		rapid.StringOf(rapid.RuneFrom([]rune("aAbB _-!.0123İıσΣ́"))),
	).Draw(t, label)
}

func TestPropTrigramSimilarity(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a, b := genPropName(t, "a"), genPropName(t, "b")
		s := TrigramSetSimilarity(TrigramSet(a), TrigramSet(b))
		if s < 0 || s > 1 {
			t.Fatalf("sim(%q, %q) = %v", a, b, s)
		}
		if s != TrigramSetSimilarity(TrigramSet(b), TrigramSet(a)) {
			t.Fatalf("sim(%q, %q) is not symmetric", a, b)
		}
		self := TrigramSetSimilarity(TrigramSet(a), TrigramSet(a))
		hasWord := len(TrgmWords(pyfmt.Lower(a))) > 0
		if (self == 1) != hasWord || (!hasWord && self != 0) {
			t.Fatalf("sim(%q, %q) = %v, word characters: %v", a, a, self, hasWord)
		}
	})
}

func bruteForcePairs(names []string, threshold float64) []SimilarPair {
	var out []SimilarPair
	for i := range names {
		for j := i + 1; j < len(names); j++ {
			ti, tj := TrigramSet(names[i]), TrigramSet(names[j])
			if len(ti) == 0 || len(tj) == 0 {
				continue
			}
			if TrigramSetSimilarity(ti, tj) >= threshold {
				out = append(out, SimilarPair{names[i], names[j]})
			}
		}
	}
	return out
}

func pairKey(p SimilarPair) string { return p.A + "\x00" + p.B }

func TestPropIntrabatchPairsEqualBruteForce(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		names := rapid.SliceOfN(rapid.Custom(func(t *rapid.T) string { return genPropName(t, "n") }), 0, 40).Draw(t, "names")
		threshold := rapid.SampledFrom([]float64{0.1, 0.3, 0.45, 0.5, 0.8, 1}).Draw(t, "threshold")
		got, want := FindIntrabatchSimilarPairs(names, threshold), bruteForcePairs(names, threshold)
		gk, wk := make([]string, len(got)), make([]string, len(want))
		for i, p := range got {
			gk[i] = pairKey(p)
		}
		for i, p := range want {
			wk[i] = pairKey(p)
		}
		slices.Sort(gk)
		slices.Sort(wk)
		if !slices.Equal(gk, wk) {
			t.Fatalf("pairs %q\nbrute force %q", gk, wk)
		}
	})
}

func TestPropIntSetIteratesEachOnce(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		vals := rapid.SliceOf(rapid.IntRange(0, 2000)).Draw(t, "vals")
		s := newIntSet()
		for _, v := range vals {
			s.add(v)
		}
		got := s.items()
		want := slices.Clone(vals)
		slices.Sort(want)
		want = slices.Compact(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("items %v, want %v", got, want)
		}
	})
}

func TestPropClusterCanonicalIsAMember(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		names := rapid.SliceOfN(rapid.Custom(func(t *rapid.T) string { return genPropName(t, "n") }), 2, 20).Draw(t, "names")
		var toCreate []ToCreate
		for i, n := range names {
			toCreate = append(toCreate, ToCreate{Idx: i, Name: n, Resolve: true})
		}
		m := IntrabatchCanonicalMap(toCreate, 0.5)
		lowers := map[string]bool{}
		for _, n := range names {
			lowers[pyfmt.Lower(n)] = true
		}
		for member, canonical := range m {
			if !lowers[member] || !lowers[pyfmt.Lower(canonical)] {
				t.Fatalf("%q -> %q is not a batch name", member, canonical)
			}
			if m[pyfmt.Lower(canonical)] != canonical {
				t.Fatalf("canonical %q does not map to itself", canonical)
			}
		}
	})
}
