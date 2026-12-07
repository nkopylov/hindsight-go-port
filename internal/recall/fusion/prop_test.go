package fusion

import (
	"math"
	"slices"
	"testing"

	"pgregory.net/rapid"

	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

func genArms(t *rapid.T) [][]*recall.RetrievalResult {
	idGen := rapid.SampledFrom([]string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"})
	return rapid.SliceOfN(rapid.Custom(func(t *rapid.T) []*recall.RetrievalResult {
		ids := rapid.SliceOfN(idGen, 0, 30).Draw(t, "ids")
		out := make([]*recall.RetrievalResult, len(ids))
		for i, id := range ids {
			out[i] = &recall.RetrievalResult{ID: id}
		}
		return out
	}), 0, 4).Draw(t, "arms")
}

func TestPropRRFScoresIgnoreArmOrder(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		arms := genArms(t)
		perm := rapid.Permutation(arms).Draw(t, "perm")
		scores := func(lists [][]*recall.RetrievalResult) map[string]float64 {
			m := map[string]float64{}
			for _, mc := range ReciprocalRankFusion(lists, DefaultK) {
				m[mc.ID()] = mc.RRFScore
			}
			return m
		}
		a, b := scores(arms), scores(perm)
		if len(a) != len(b) {
			t.Fatalf("%d documents vs %d", len(a), len(b))
		}
		for id, x := range a {
			y, ok := b[id]
			if !ok || math.Abs(x-y) > 1e-15 {
				t.Fatalf("%s: %v vs %v", id, x, y)
			}
		}
	})
}

func TestPropRRFOrderedByScore(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		m := ReciprocalRankFusion(genArms(t), DefaultK)
		for i := range m {
			if m[i].RRFRank != i+1 || (i > 0 && m[i].RRFScore > m[i-1].RRFScore) {
				t.Fatalf("position %d: rank %d score %v after %v", i, m[i].RRFRank, m[i].RRFScore, m[i-1].RRFScore)
			}
		}
	})
}

func TestPropTrimIdentityWithinCap(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 40).Draw(t, "n")
		cands := make([]*recall.MergedCandidate, n)
		for i := range cands {
			cands[i] = &recall.MergedCandidate{
				Retrieval:   &recall.RetrievalResult{ID: string(rune('a' + i%26))},
				RRFScore:    rapid.Float64().Draw(t, "score"),
				SourceRanks: recall.SourceRanks{{Key: rapid.SampledFrom(rankKeys).Draw(t, "key"), Rank: rapid.IntRange(1, 500).Draw(t, "rank")}},
			}
		}
		before := slices.Clone(cands)
		capN := rapid.IntRange(n, n+10).Draw(t, "cap")
		boosts := Boosts{{Strategy: rapid.SampledFrom(StrategyNames).Draw(t, "s"), Level: rapid.SampledFrom(BoostLevelNames).Draw(t, "l")}}
		tr := TrimMergedCandidates(cands, capN, boosts)
		if tr.Dropped != 0 || len(tr.Kept) != n || !slices.Equal(cands, before) || (n > 0 && &tr.Kept[0] != &cands[0]) {
			t.Fatal("trim within the cap changed the candidates")
		}
	})
}
