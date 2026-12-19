package fusion

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

func oracleCases(t *testing.T) int {
	if os.Getenv("HS_ORACLE") != "1" {
		t.Skip("HS_ORACLE=1 runs it against tools/pyoracle")
	}
	if s := os.Getenv("HS_ORACLE_CASES"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			t.Fatalf("HS_ORACLE_CASES=%q: %v", s, err)
		}
		return n
	}
	return oracletest.N()
}

func quietLogs(t *testing.T) {
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	t.Cleanup(func() { slog.SetDefault(prev) })
}

func bits(x float64) map[string]string {
	return map[string]string{"f64": fmt.Sprintf("%016x", math.Float64bits(x))}
}

func bitsPtr(x *float64) any {
	if x == nil {
		return nil
	}
	return bits(*x)
}

var specials = []float64{0, math.Copysign(0, -1), math.NaN(), math.Inf(1), math.Inf(-1), 5e-324, -5e-324,
	math.MaxFloat64, 1, 0.5, 1.0 / 61, 0.3, 1e-300, 2.2250738585072014e-308}

func genFloat(r *rand.Rand, nan bool) float64 {
	switch r.IntN(4) {
	case 0:
		for {
			x := specials[r.IntN(len(specials))]
			if nan || !math.IsNaN(x) {
				return x
			}
		}
	case 1:
		for {
			x := math.Float64frombits(r.Uint64())
			if nan || !math.IsNaN(x) {
				return x
			}
		}
	case 2:
		return float64(r.IntN(5)) / 4
	}
	return r.Float64()
}

var idPool = []string{"a", "b", "c", "d", "e", "f", "g", "h", "日本", "Ä", "x y", ""}

type row struct {
	ID         string `json:"id"`
	Similarity any    `json:"similarity,omitempty"`
	BM25Score  any    `json:"bm25_score,omitempty"`
	Activation any    `json:"activation,omitempty"`
	Proximity  any    `json:"temporal_proximity,omitempty"`
}

func genLists(r *rand.Rand) ([][]row, [][]*recall.RetrievalResult) {
	nLists := r.IntN(7)
	ids := idPool[:1+r.IntN(len(idPool))]
	js := make([][]row, nLists)
	gos := make([][]*recall.RetrievalResult, nLists)
	for a := range nLists {
		n := r.IntN(13)
		js[a] = make([]row, n)
		gos[a] = make([]*recall.RetrievalResult, n)
		for i := range n {
			rr := &recall.RetrievalResult{ID: ids[r.IntN(len(ids))], Text: fmt.Sprintf("%d:%d", a, i), FactType: "world"}
			jr := row{ID: rr.ID}
			if r.IntN(3) > 0 {
				x := genFloat(r, true)
				rr.Similarity, jr.Similarity = &x, bits(x)
			}
			if r.IntN(3) > 0 {
				x := genFloat(r, true)
				rr.BM25Score, jr.BM25Score = &x, bits(x)
			}
			if r.IntN(3) == 0 {
				x := genFloat(r, true)
				rr.Activation, jr.Activation = &x, bits(x)
			}
			if r.IntN(3) == 0 {
				x := genFloat(r, true)
				rr.TemporalProximity, jr.Proximity = &x, bits(x)
			}
			js[a][i], gos[a][i] = jr, rr
		}
	}
	return js, gos
}

func mergedJSON(mcs []*recall.MergedCandidate) []any {
	out := make([]any, len(mcs))
	for i, mc := range mcs {
		ranks := make([]any, len(mc.SourceRanks))
		for j, e := range mc.SourceRanks {
			ranks[j] = []any{e.Key, e.Rank}
		}
		out[i] = map[string]any{
			"id": mc.ID(), "text": mc.Retrieval.Text, "rrf_score": bits(mc.RRFScore), "rrf_rank": mc.RRFRank,
			"source_ranks": ranks, "semantic": bitsPtr(mc.ArmScores.Semantic), "keyword": bitsPtr(mc.ArmScores.Keyword),
			"fields": []any{bitsPtr(mc.Retrieval.Similarity), bitsPtr(mc.Retrieval.BM25Score), bitsPtr(mc.Retrieval.Activation),
				bitsPtr(mc.Retrieval.TemporalProximity)},
		}
	}
	return out
}

func ranksJSON(s recall.SourceRanks) []any {
	out := make([]any, len(s))
	for i, e := range s {
		out[i] = []any{e.Key, e.Rank}
	}
	return out
}

func boostsJSON(b Boosts) []any {
	out := make([]any, len(b))
	for i, e := range b {
		out[i] = []any{e.Strategy, e.Level}
	}
	return out
}

var rankKeys = []string{"semantic_rank", "bm25_rank", "graph_rank", "temporal_rank", "source_4_rank"}

func genRanks(r *rand.Rand) recall.SourceRanks {
	var s recall.SourceRanks
	for _, i := range r.Perm(len(rankKeys))[:r.IntN(len(rankKeys)+1)] {
		rank := 1 + r.IntN(400)
		if r.IntN(8) == 0 {
			rank = 1 + r.IntN(1_000_000_000)
		}
		s = append(s, recall.SourceRank{Key: rankKeys[i], Rank: rank})
	}
	return s
}

func genBoosts(r *rand.Rand) Boosts {
	b := Boosts{}
	for _, i := range r.Perm(len(StrategyNames))[:r.IntN(len(StrategyNames)+1)] {
		b = append(b, Boost{StrategyNames[i], BoostLevelNames[r.IntN(len(BoostLevelNames))]})
	}
	return b
}

var parseFrags = []string{"graph", "GRAPH", "Graph", "semantic", "bm25", "BM25", "temporal", "TEMPORAL", "graphh", "low",
	"Low", "MEDIUM", "high", "HIGH", "huge", "0.1", ":", ":", ",", ",", ",", " ", "\t", "\u00a0", "\u2003", "\x1c",
	"\u0085", "\u200b", "\u3000", "\ufeff", "\uff27\uff32\uff21\uff30\uff28", "K", "\u212a", "\u0130", "\u0131", "\u00df", "\u65e5\u672c", "-", ""}

func genRaw(r *rand.Rand) string {
	var b strings.Builder
	if r.IntN(2) == 0 {
		words, spaces := parseFrags[:16], append(slices.Clone(parseFrags[21:30]), "")
		sp := func() string { return spaces[r.IntN(len(spaces))] }
		for i := range 1 + r.IntN(5) {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(sp() + words[r.IntN(len(words))] + sp())
			if r.IntN(3) > 0 {
				b.WriteString(":" + sp() + words[r.IntN(len(words))] + sp())
			}
		}
		return b.String()
	}
	for range r.IntN(12) {
		b.WriteString(parseFrags[r.IntN(len(parseFrags))])
	}
	return b.String()
}

// sameJSON compares a Go value with the oracle's answer after both pass through encoding/json.
func sameJSON(goVal any, raw json.RawMessage) (bool, string) {
	gb, err := json.Marshal(goVal)
	if err != nil {
		return false, err.Error()
	}
	var g, p any
	if err := json.Unmarshal(gb, &g); err != nil {
		return false, err.Error()
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return false, err.Error()
	}
	if reflect.DeepEqual(g, p) {
		return true, ""
	}
	return false, fmt.Sprintf("go  %s\npy  %s", gb, raw)
}

type oracleCase struct {
	call oracle.BatchCall
	want func() any
}

func runOracle(t *testing.T, cases []oracleCase) {
	t.Helper()
	pool := oracletest.Pool(t, oracle.Options{})
	calls := make([]oracle.BatchCall, len(cases))
	for i, c := range cases {
		calls[i] = c.call
	}
	res, err := pool.CallMany(context.Background(), calls, 200)
	if err != nil {
		t.Fatal(err)
	}
	bad := 0
	for i, r := range res {
		if r.Err != nil {
			t.Errorf("case %d %s: %v\nargs %v", i, calls[i].Fn, r.Err, calls[i].Args)
			bad++
		} else if ok, diff := sameJSON(cases[i].want(), r.Raw); !ok {
			args, _ := json.Marshal(calls[i].Args)
			t.Errorf("case %d %s mismatch\nargs %s\n%s", i, calls[i].Fn, args, diff)
			bad++
		}
		if bad >= 10 {
			t.Fatal("stopping after 10 mismatches")
		}
	}
	t.Logf("%d cases, %d mismatches", len(cases), bad)
}

func TestOracleFusion(t *testing.T) {
	n := oracleCases(t)
	r := oracletest.Rand(t)
	var cases []oracleCase
	for range n {
		js, gos := genLists(r)
		k := DefaultK
		if r.IntN(3) == 0 {
			k = 1 + r.IntN(300)
		}
		cases = append(cases,
			oracleCase{oracle.BatchCall{Fn: "recall.reciprocal_rank_fusion", Args: map[string]any{"lists": js, "k": k}},
				func() any { return mergedJSON(ReciprocalRankFusion(gos, k)) }},
			oracleCase{oracle.BatchCall{Fn: "recall.interleave_fusion", Args: map[string]any{"lists": js}},
				func() any { return mergedJSON(InterleaveFusion(gos)) }},
		)
	}
	runOracle(t, cases)
}

func TestOracleCapPerSource(t *testing.T) {
	n := oracleCases(t)
	r := oracletest.Rand(t)
	cases := make([]oracleCase, n)
	for i := range cases {
		size, cp := r.IntN(21), r.IntN(29)-4
		cases[i] = oracleCase{oracle.BatchCall{Fn: "recall.cap_per_source", Args: map[string]any{"n": size, "cap": cp}}, func() any {
			in := make([]*recall.RetrievalResult, size)
			for j := range in {
				in[j] = &recall.RetrievalResult{ID: strconv.Itoa(j)}
			}
			out := CapPerSource(in, cp)
			ids := make([]string, len(out))
			for j, x := range out {
				ids[j] = x.ID
			}
			return map[string]any{"ids": ids, "same": len(out) == len(in)}
		}}
	}
	runOracle(t, cases)
}

func TestOracleBoosts(t *testing.T) {
	n := oracleCases(t)
	r := oracletest.Rand(t)
	var cases []oracleCase
	for range n {
		ranks, boosts := genRanks(r), genBoosts(r)
		score := genFloat(r, false)
		k := DefaultK
		if r.IntN(3) == 0 {
			k = 1 + r.IntN(300)
		}
		mc := &recall.MergedCandidate{Retrieval: &recall.RetrievalResult{ID: "x"}, RRFScore: score, SourceRanks: ranks}
		cases = append(cases,
			oracleCase{oracle.BatchCall{Fn: "recall.boosted_rrf_score", Args: map[string]any{
				"id": "x", "rrf_score": bits(score), "source_ranks": ranksJSON(ranks), "boosts": boostsJSON(boosts), "k": k,
			}}, func() any { return bits(BoostedRRFScore(mc, boosts, k)) }},
			oracleCase{oracle.BatchCall{Fn: "recall.additive_strategy_boost", Args: map[string]any{
				"source_ranks": ranksJSON(ranks), "boosts": boostsJSON(boosts),
			}}, func() any { return bits(AdditiveStrategyBoost(ranks, boosts)) }},
		)
	}
	runOracle(t, cases)
}

var tieScores = []float64{1.0 / 61, 1.0 / 62, 1.0 / 63, 2.0 / 61, 0, math.Copysign(0, -1), math.Inf(1)}

func TestOracleTrim(t *testing.T) {
	n := oracleCases(t)
	r := oracletest.Rand(t)
	cases := make([]oracleCase, n)
	for i := range cases {
		size := r.IntN(16)
		js := make([]any, size)
		cands := make([]*recall.MergedCandidate, size)
		for j := range size {
			score := tieScores[r.IntN(len(tieScores))]
			if r.IntN(3) == 0 {
				score = genFloat(r, false)
			}
			id := strconv.Itoa(j)
			ranks := genRanks(r)
			cands[j] = &recall.MergedCandidate{Retrieval: &recall.RetrievalResult{ID: id}, RRFScore: score, SourceRanks: ranks}
			js[j] = map[string]any{"id": id, "rrf_score": bits(score), "source_ranks": ranksJSON(ranks)}
		}
		maxC := r.IntN(size+4) - 3
		boosts := genBoosts(r)
		cases[i] = oracleCase{oracle.BatchCall{Fn: "recall.trim_merged_candidates", Args: map[string]any{
			"candidates": js, "max_candidates": maxC, "boosts": boostsJSON(boosts),
		}}, func() any {
			tr := TrimMergedCandidates(cands, maxC, boosts)
			ids := func(xs []*recall.MergedCandidate) []string {
				out := make([]string, len(xs))
				for j, x := range xs {
					out[j] = x.ID()
				}
				return out
			}
			return map[string]any{"kept": ids(tr.Kept), "dropped": tr.Dropped, "after": ids(cands),
				"same": len(cands) <= maxC}
		}}
	}
	runOracle(t, cases)
}

func TestOracleParseStrategyBoosts(t *testing.T) {
	n := oracleCases(t)
	quietLogs(t)
	r := oracletest.Rand(t)
	cases := make([]oracleCase, n)
	for i := range cases {
		raw := genRaw(r)
		var arg any = raw
		if r.IntN(20) == 0 {
			arg, raw = nil, ""
		}
		cases[i] = oracleCase{oracle.BatchCall{Fn: "recall.parse_strategy_boosts", Args: map[string]any{"raw": arg}},
			func() any { return boostsJSON(ParseStrategyBoosts(raw)) }}
	}
	runOracle(t, cases)
}
