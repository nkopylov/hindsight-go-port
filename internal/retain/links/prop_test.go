package links

import (
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func genUnits(t *rapid.T) []Unit {
	n := rapid.IntRange(0, 60).Draw(t, "n")
	base := time.Date(2024, 6, 5, 10, 0, 0, 0, time.UTC)
	units := make([]Unit, n)
	for i := range units {
		u := Unit{ID: fmt.Sprintf("u%02d", i), FactType: rapid.SampledFrom([]string{"world", "experience"}).Draw(t, "ft")}
		if rapid.IntRange(0, 9).Draw(t, "dated") > 0 {
			d := base.Add(time.Duration(rapid.Int64Range(0, int64(72*time.Hour)).Draw(t, "gap")))
			u.EventDate = &d
		}
		units[i] = u
	}
	return units
}

func outgoing(ls []Link) map[string]int {
	m := map[string]int{}
	for _, l := range ls {
		m[l.From]++
	}
	return m
}

func TestPropTemporal(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		units := genUnits(t)
		window := rapid.IntRange(1, 48).Draw(t, "window")
		ls := WithinBatchTemporal(units, window, MaxTemporalLinksPerUnit)
		seen := map[[2]string]bool{}
		for _, l := range ls {
			if l.Weight < 0.3 || l.Weight > 1 {
				t.Fatalf("weight %v outside [0.3, 1]", l.Weight)
			}
			if l.From == l.To {
				t.Fatalf("self-link %s", l.From)
			}
			seen[[2]string{l.From, l.To}] = true
		}
		for k := range seen {
			if !seen[[2]string{k[1], k[0]}] {
				t.Fatalf("%s->%s has no reverse", k[0], k[1])
			}
		}
		for u, c := range outgoing(CapPerUnit(ls, MaxTemporalLinksPerUnit)) {
			if c > MaxTemporalLinksPerUnit {
				t.Fatalf("%s keeps %d links after the cap", u, c)
			}
		}
	})
}

func TestPropCapKeepsHeaviest(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 80).Draw(t, "n")
		ls := make([]Link, n)
		for i := range ls {
			ls[i] = Link{From: fmt.Sprintf("u%d", rapid.IntRange(0, 4).Draw(t, "from")), To: fmt.Sprintf("v%d", i), Type: TypeTemporal,
				Weight: float64(rapid.IntRange(0, 10).Draw(t, "w")) / 10}
		}
		k := rapid.IntRange(0, 25).Draw(t, "k")
		out := CapPerUnit(slices.Clone(ls), k)
		kept := map[string]bool{}
		for u, c := range outgoing(out) {
			if c > k {
				t.Fatalf("%s keeps %d > %d", u, c, k)
			}
		}
		minKept := map[string]float64{}
		for _, l := range out {
			kept[l.To] = true
			if w, ok := minKept[l.From]; !ok || l.Weight < w {
				minKept[l.From] = l.Weight
			}
		}
		for _, l := range ls {
			if !kept[l.To] {
				if w, ok := minKept[l.From]; ok && l.Weight > w {
					t.Fatalf("dropped %s->%s (%v) heavier than kept %v", l.From, l.To, l.Weight, w)
				}
			}
		}
	})
}

func TestPropLockOrder(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ids := []string{"a", "b", "c", "é", "日"}
		n := rapid.IntRange(0, 30).Draw(t, "n")
		ls := make([]Link, n)
		for i := range ls {
			ls[i] = Link{From: rapid.SampledFrom(ids).Draw(t, "f"), To: rapid.SampledFrom(ids).Draw(t, "t"),
				Type: rapid.SampledFrom([]string{"entity", "semantic"}).Draw(t, "ty"), Weight: float64(i)}
			if rapid.Bool().Draw(t, "e") {
				e := rapid.SampledFrom(ids).Draw(t, "eid")
				ls[i].EntityID = &e
			}
		}
		got := slices.Clone(ls)
		SortByLockOrder(got)
		for i := 1; i < len(got); i++ {
			a, b := LockOrderKey(got[i-1]), LockOrderKey(got[i])
			if c := slices.Compare(a[:], b[:]); c > 0 || c == 0 && got[i-1].Weight > got[i].Weight {
				t.Fatalf("rows %d,%d out of order: %q %q", i-1, i, a, b)
			}
		}
	})
}

func TestPropCausal(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 10).Draw(t, "n")
		ids := make([]string, n)
		for i := range ids {
			ids[i] = fmt.Sprintf("u%d", rapid.IntRange(0, 12).Draw(t, "id"))
		}
		per := make([][]CausalRelation, n)
		for i := range per {
			for range rapid.IntRange(0, 3).Draw(t, "k") {
				per[i] = append(per[i], CausalRelation{
					RelationType:    rapid.SampledFrom([]string{CausedBy, "causes", "x"}).Draw(t, "rt"),
					TargetFactIndex: rapid.IntRange(-2, n+1).Draw(t, "ti"),
				})
			}
		}
		ls, err := CausalLinks(ids, per, CanonicalCausalTypes)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range ls {
			if l.From == l.To || l.Type != CausedBy || l.Weight != 1 || l.EntityID != nil {
				t.Fatalf("bad causal link %+v", l)
			}
		}
	})
}

func TestPropSemantic(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 25).Draw(t, "n")
		dim := rapid.IntRange(1, 6).Draw(t, "dim")
		ids := make([]string, n)
		embs := make([][]float32, n)
		for i := range ids {
			ids[i] = fmt.Sprintf("u%d", i)
			embs[i] = make([]float32, dim)
			for k := range embs[i] {
				embs[i][k] = float32(rapid.IntRange(-3, 3).Draw(t, "x"))
			}
		}
		topK := rapid.IntRange(0, 8).Draw(t, "k")
		threshold := rapid.SampledFrom([]float64{0, 0.5, 0.7, 1}).Draw(t, "thr")
		ls := SemanticWithinBatch(ids, embs, topK, threshold)
		for _, l := range ls {
			if l.From == l.To {
				t.Fatalf("self-link %s", l.From)
			}
			if l.Weight < threshold-1e-12 || l.Weight > 1 || math.IsNaN(l.Weight) {
				t.Fatalf("weight %v outside [%v, 1]", l.Weight, threshold)
			}
		}
		for u, c := range outgoing(ls) {
			if c > topK {
				t.Fatalf("%s has %d > top_k %d", u, c, topK)
			}
		}
	})
}
