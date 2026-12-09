//go:build oracle

package embed

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
)

const (
	fnAugment  = "retain.augment_texts_with_dates"
	fnSignals  = "retain.insert_facts_params"
	fnPgvector = "retain.embedding_to_pgvector"
)

// minYear is the smallest year a target's dates use. The macOS oracle zero-pads %Y below 1000
// (H-21): "%B %Y" is then checked from 1000 on, and text_signals, which strips one leading zero
// of the year, from 100 on; a Linux oracle checks every year.
func minYear(t testing.TB, pool *oracle.Pool, fn string) int {
	var info struct {
		PadsYear bool `json:"strftime_pads_year"`
	}
	if err := pool.CallInto(context.Background(), "_ctl.info", nil, &info); err != nil {
		t.Fatal(err)
	}
	switch {
	case !info.PadsYear:
		return 1
	case fn == fnSignals:
		return 100
	}
	return 1000
}

type dateGen struct {
	r       *rand.Rand
	minYear int
}

func (g dateGen) date() (any, *pyiso.Zoned) {
	r := g.r
	switch r.IntN(6) {
	case 0:
		return nil, nil
	case 1:
		v := map[string]any{"y": 2024, "mo": 3 + 7*r.IntN(2), "d": 25 + r.IntN(7), "h": r.IntN(4), "fold": r.IntN(2), "tz": "zone:Europe/Berlin"}
		z := pyiso.Zoned{DateTime: pyiso.DateTime{Year: 2024, Month: v["mo"].(int), Day: v["d"].(int), Hour: v["h"].(int)}, Fold: v["fold"].(int)}
		tz, err := pyiso.LoadZone("Europe/Berlin")
		if err != nil {
			panic(err)
		}
		z = z.Replace(tz)
		return v, &z
	}
	y := g.minYear + r.IntN(10000-g.minYear)
	if r.IntN(2) == 0 {
		y = 2020 + r.IntN(6)
	}
	s := fmt.Sprintf("%04d-%02d-%02dT%02d:%02d:%02d", y, 1+r.IntN(12), 1+r.IntN(28), r.IntN(24), r.IntN(60), r.IntN(60))
	s += []string{"", "", "+00:00", "+05:30", "-11:00", ".000001+01:00"}[r.IntN(6)]
	d, err := pyiso.FromISOFormat(s)
	if err != nil {
		panic(err)
	}
	return s, &pyiso.Zoned{DateTime: d}
}

func (g dateGen) endFor(start any, zs *pyiso.Zoned) (any, *pyiso.Zoned) {
	if start != nil && g.r.IntN(3) == 0 {
		return start, zs
	}
	return g.date()
}

var names = []string{"Bob", "alice", "Bob", "Émile", "東京", "zeta", "Zeta", "", "a, b", "ß", "İ"}

func genFact(g dateGen) (map[string]any, extract.ExtractedFact) {
	r := g.r
	f := extract.ExtractedFact{FactText: []string{"Hike", "", "Talk about σ", "x  y"}[r.IntN(4)]}
	raw := map[string]any{"fact_text": f.FactText}
	var ents []string
	for range r.IntN(5) {
		ents = append(ents, names[r.IntN(len(names))])
	}
	if ents != nil {
		raw["entities"] = ents
		f.Entities = ents
	}
	sv, sz := g.date()
	ev, ez := g.endFor(sv, sz)
	mv, mz := g.date()
	if sv != nil {
		raw["occurred_start"], f.OccurredStart = sv, sz
	}
	if ev != nil {
		raw["occurred_end"], f.OccurredEnd = ev, ez
	}
	if mv != nil {
		raw["mentioned_at"], f.MentionedAt = mv, mz
	}
	return raw, f
}

type vector struct {
	args []any
	f32  []float32
}

func randFloat(r *rand.Rand) float64 {
	switch r.IntN(10) {
	case 0:
		return []float64{0, math.Copysign(0, -1), math.Inf(1), math.Inf(-1), math.NaN(), 1e39, -1e-46, 1e-40, 3.4028235e38, 1e9}[r.IntN(10)]
	case 1:
		return math.Float64frombits(r.Uint64())
	case 2:
		return float64(math.Float32frombits(r.Uint32()))
	case 3:
		return math.Ldexp(r.Float64()-0.5, r.IntN(260)-130)
	}
	return r.NormFloat64() * 0.05
}

func randVector(r *rand.Rand) vector {
	n := r.IntN(8)
	if r.IntN(50) == 0 {
		n = 1536
	}
	v := vector{args: []any{}, f32: []float32{}}
	for range n {
		x := randFloat(r)
		if r.IntN(20) != 0 && (math.IsInf(x, 0) || math.IsNaN(x) || math.Abs(x) > 3.4e38) {
			x = 0.25
		}
		v.args = append(v.args, oracletest.Bits(x))
		v.f32 = append(v.f32, float32(x))
	}
	return v
}

func augmentCase(g dateGen) oracletest.Case {
	var raws []any
	var facts []extract.ExtractedFact
	for range g.r.IntN(4) {
		raw, f := genFact(g)
		raws = append(raws, raw)
		facts = append(facts, f)
	}
	if raws == nil {
		raws = []any{}
	}
	return oracletest.Case{Fn: fnAugment, Args: map[string]any{"facts": raws},
		Want: func() any { return AugmentTextsWithDates(facts) }}
}

// signalsCase checks two of the parameters insert_facts binds: text_signals and the pgvector
// literal.
func signalsCase(g dateGen) oracletest.Case {
	raw, f := genFact(g)
	delete(raw, "mentioned_at")
	vec := randVector(g.r)
	raw["embedding"] = vec.args
	return oracletest.Case{Fn: fnSignals, Args: map[string]any{"facts": []any{raw}},
		Want: func() any {
			var sig any
			if s := TextSignals(f.Entities, f.OccurredStart, f.OccurredEnd); s != nil {
				sig = *s
			}
			return map[string]any{"text_signals_list": []any{sig}, "embeddings": []string{ToPgvector(vec.f32)}}
		}}
}

func pgvectorCase(g dateGen) oracletest.Case {
	v := randVector(g.r)
	form := []string{"array_f", "list"}[g.r.IntN(2)]
	return oracletest.Case{Fn: fnPgvector, Args: map[string]any{"values": v.args, "form": form},
		Want: func() any { return ToPgvector(v.f32) }}
}

func jsonSame(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	xa, _ := json.Marshal(x)
	ya, _ := json.Marshal(y)
	return string(xa) == string(ya)
}

func checkSignals(t testing.TB, cases []oracletest.Case, res []oracle.Result) {
	bad := 0
	for i, r := range res {
		if r.Err != nil {
			t.Fatalf("case %d: %v", i, r.Err)
		}
		var got, w map[string]json.RawMessage
		if err := json.Unmarshal(r.Raw, &got); err != nil {
			t.Fatal(err)
		}
		want, _ := json.Marshal(cases[i].Want())
		_ = json.Unmarshal(want, &w)
		for _, k := range []string{"text_signals_list", "embeddings"} {
			if !jsonSame(got[k], w[k]) {
				bad++
				if bad <= 10 {
					a, _ := json.Marshal(cases[i].Args)
					t.Errorf("case %d %s(%.800s):\npython %s\n    go %s", i, k, a, got[k], w[k])
				}
			}
		}
	}
	t.Logf("insert_facts_params text_signals/embeddings: %d cases, %d mismatches", len(cases), bad)
}

func runTarget(t testing.TB, pool *oracle.Pool, r *rand.Rand, fn string, n int) {
	g := dateGen{r, minYear(t, pool, fn)}
	gen := map[string]func(dateGen) oracletest.Case{fnAugment: augmentCase, fnSignals: signalsCase, fnPgvector: pgvectorCase}[fn]
	cases := make([]oracletest.Case, n)
	calls := make([]oracle.BatchCall, n)
	for i := range cases {
		cases[i] = gen(g)
		calls[i] = oracle.BatchCall{Fn: cases[i].Fn, Args: cases[i].Args}
	}
	if fn != fnSignals {
		oracletest.Run(t, pool, cases)
		return
	}
	res, err := pool.CallMany(context.Background(), calls, 200)
	if err != nil {
		t.Fatal(err)
	}
	checkSignals(t, cases, res)
}

func TestOracleAugmentTextsWithDates(t *testing.T) {
	runTarget(t, oracletest.Pool(t, oracle.Options{}), oracletest.Rand(t), fnAugment, oracletest.N())
}

func TestOracleTextSignals(t *testing.T) {
	runTarget(t, oracletest.Pool(t, oracle.Options{}), oracletest.Rand(t), fnSignals, oracletest.N())
}

func TestOracleEmbeddingToPgvector(t *testing.T) {
	runTarget(t, oracletest.Pool(t, oracle.Options{}), oracletest.Rand(t), fnPgvector, oracletest.N())
}

func fuzzBySeed(f *testing.F, fn string) {
	pool := oracletest.Pool(f, oracle.Options{Procs: 1})
	for s := range uint64(8) {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, seed uint64) {
		runTarget(t, pool, rand.New(rand.NewPCG(seed, seed)), fn, 1)
	})
}

func FuzzDiffAugmentTextsWithDates(f *testing.F) { fuzzBySeed(f, fnAugment) }
func FuzzDiffTextSignals(f *testing.F)           { fuzzBySeed(f, fnSignals) }
func FuzzDiffEmbeddingToPgvector(f *testing.F)   { fuzzBySeed(f, fnPgvector) }
