package fusion

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

type portedCase struct {
	name string
	run  func(t *testing.T)
}

func rr(id string) *recall.RetrievalResult {
	return &recall.RetrievalResult{ID: id, Text: "text-" + id, FactType: "observation"}
}

func ids[T interface{ ID() string }](xs []T) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = x.ID()
	}
	return out
}

func rids(xs []*recall.RetrievalResult) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = x.ID
	}
	return out
}

func cand(score float64, ranks recall.SourceRanks, id string) *recall.MergedCandidate {
	return &recall.MergedCandidate{Retrieval: &recall.RetrievalResult{ID: id, Text: "t", FactType: "world"}, RRFScore: score, SourceRanks: ranks}
}

func sr(kv ...any) recall.SourceRanks {
	var s recall.SourceRanks
	for i := 0; i < len(kv); i += 2 {
		s = append(s, recall.SourceRank{Key: kv[i].(string), Rank: kv[i+1].(int)})
	}
	return s
}

func bs(kv ...string) Boosts {
	var b Boosts
	for i := 0; i < len(kv); i += 2 {
		b = append(b, Boost{kv[i], kv[i+1]})
	}
	return b
}

func approx(t *testing.T, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > max(1e-6*math.Abs(want), 1e-12) {
		t.Fatalf("got %v, want approx %v", got, want)
	}
}

func eq[T comparable](t *testing.T, got, want []T) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func bump(level string, rank int) float64 {
	w := LevelWeights(level)
	return w.Additive * w.RankDivisor / (w.RankDivisor + float64(rank) - 1)
}

type survivor struct {
	arm  string
	rank int
}

// cut merges a boosted graph arm and an unboosted semantic arm, sorts by boosted score and keeps
// the top cap.
func cut(level string) []survivor {
	const capN, depth, k = 300, 1000, 60
	boosts := Boosts{}
	if level != "" {
		boosts = bs("graph", level)
	}
	var pool []*recall.MergedCandidate
	for r := 1; r <= depth; r++ {
		pool = append(pool, cand(1.0/float64(k+r), sr("graph_rank", r), "x"))
	}
	for s := 1; s <= depth; s++ {
		pool = append(pool, cand(1.0/float64(k+s), sr("semantic_rank", s), "x"))
	}
	slices.SortStableFunc(pool, func(a, b *recall.MergedCandidate) int {
		return cmp.Compare(BoostedRRFScore(b, boosts, k), BoostedRRFScore(a, boosts, k))
	})
	var out []survivor
	for _, mc := range pool[:capN] {
		e := mc.SourceRanks[0]
		out = append(out, survivor{strings.TrimSuffix(e.Key, "_rank"), e.Rank})
	}
	return out
}

func maxRank(ss []survivor, arm string) int {
	m := 0
	for _, s := range ss {
		if s.arm == arm {
			m = max(m, s.rank)
		}
	}
	return m
}

func boostPool() []*recall.MergedCandidate {
	return []*recall.MergedCandidate{
		cand(1.0/61, sr("semantic_rank", 1), "sem1"),
		cand(1.0/62, sr("semantic_rank", 2), "sem2"),
		cand(1.0/63, sr("graph_rank", 3), "g3"),
		cand(1.0/100, sr("graph_rank", 40), "g40"),
	}
}

func sortedByRRF(mcs []*recall.MergedCandidate) []string {
	s := slices.Clone(mcs)
	slices.SortStableFunc(s, func(a, b *recall.MergedCandidate) int { return cmp.Compare(b.RRFScore, a.RRFScore) })
	return ids(s)
}

func results(n int) []*recall.RetrievalResult {
	out := make([]*recall.RetrievalResult, n)
	for i := range out {
		out[i] = &recall.RetrievalResult{ID: fmt.Sprint(i), Text: fmt.Sprintf("r%d", i), FactType: "world"}
	}
	return out
}

func sameSlice(a, b []*recall.RetrievalResult) bool {
	return len(a) == len(b) && cap(a) == cap(b) && (len(a) == 0 || &a[0] == &b[0])
}

func portedFusionCap() []portedCase {
	return []portedCase{
		{"cap_truncates_to_top_n", func(t *testing.T) { eq(t, rids(CapPerSource(results(10), 3)), []string{"0", "1", "2"}) }},
		{"cap_preserves_order", func(t *testing.T) {
			in := results(5)
			out := CapPerSource(in, 2)
			if len(out) != 2 || out[0] != in[0] || out[1] != in[1] {
				t.Fatal("not the first two")
			}
		}},
		{"cap_zero_disables", func(t *testing.T) {
			in := results(5)
			if !sameSlice(CapPerSource(in, 0), in) {
				t.Fatal("copied")
			}
		}},
		{"cap_negative_disables", func(t *testing.T) {
			in := results(5)
			if !sameSlice(CapPerSource(in, -1), in) {
				t.Fatal("copied")
			}
		}},
		{"cap_at_or_above_length_is_noop", func(t *testing.T) {
			in := results(4)
			if !sameSlice(CapPerSource(in, 4), in) || !sameSlice(CapPerSource(in, 10), in) {
				t.Fatal("copied")
			}
		}},
		{"cap_empty_list", func(t *testing.T) {
			if len(CapPerSource(nil, 5)) != 0 {
				t.Fatal("not empty")
			}
		}},
	}
}

func portedInterleave() []portedCase {
	return []portedCase{
		{"round_robin_order_takes_each_arm_in_turn", func(t *testing.T) {
			m := InterleaveFusion([][]*recall.RetrievalResult{{rr("s1"), rr("s2"), rr("s3")}, {rr("b1"), rr("b2")}, {rr("g1")}})
			eq(t, ids(m), []string{"s1", "b1", "g1", "s2", "b2", "s3"})
		}},
		{"semantic_top_hit_is_always_first", func(t *testing.T) {
			m := InterleaveFusion([][]*recall.RetrievalResult{{rr("twin"), rr("s2")}, {rr("b1"), rr("b2"), rr("b3")}, {rr("g1")}})
			if m[0].ID() != "twin" {
				t.Fatal(ids(m))
			}
		}},
		{"dedup_keeps_first_occurrence_and_records_all_arm_ranks", func(t *testing.T) {
			m := InterleaveFusion([][]*recall.RetrievalResult{{rr("x"), rr("s2")}, {rr("b1"), rr("x")}})
			eq(t, ids(m), []string{"x", "b1", "s2"})
			eq(t, m[0].SourceRanks, sr("semantic_rank", 1, "bm25_rank", 2))
		}},
		{"rrf_score_strictly_decreasing_preserves_order_on_sort", func(t *testing.T) {
			m := InterleaveFusion([][]*recall.RetrievalResult{{rr("a"), rr("b")}, {rr("c")}})
			for i := 1; i < len(m); i++ {
				if !(m[i].RRFScore < m[i-1].RRFScore) {
					t.Fatal("not strictly decreasing")
				}
			}
			eq(t, []int{m[0].RRFRank, m[1].RRFRank, m[2].RRFRank}, []int{1, 2, 3})
		}},
		{"empty_inputs", func(t *testing.T) {
			if len(InterleaveFusion(nil)) != 0 || len(InterleaveFusion([][]*recall.RetrievalResult{{}, {}})) != 0 {
				t.Fatal("not empty")
			}
		}},
	}
}

func parseCase(name string, pairs ...[2]any) portedCase {
	return portedCase{"parse_" + name, func(t *testing.T) {
		quietLogs(t)
		for _, p := range pairs {
			eq(t, ParseStrategyBoosts(p[0].(string)), p[1].(Boosts))
		}
	}}
}

func portedRecallBoost() []portedCase {
	cs := []portedCase{
		{"config_levels_match_boost_table", func(t *testing.T) {
			for _, l := range BoostLevelNames {
				LevelWeights(l)
			}
			eq(t, BoostLevelNames, []string{"low", "medium", "high"})
		}},
		{"levels_are_monotonic", func(t *testing.T) {
			lo, me, hi := LevelWeights("low"), LevelWeights("medium"), LevelWeights("high")
			if !(lo.RankDivisor < me.RankDivisor && me.RankDivisor < hi.RankDivisor && lo.Additive < me.Additive && me.Additive < hi.Additive) {
				t.Fatal("not monotonic")
			}
		}},
		parseCase("empty_is_noop", [2]any{"", Boosts{}}, [2]any{"   ", Boosts{}}),
		parseCase("single_and_multiple", [2]any{"graph:high", bs("graph", "high")},
			[2]any{"graph:high,semantic:low", bs("graph", "high", "semantic", "low")}),
		parseCase("is_case_insensitive_and_strips_whitespace", [2]any{" GRAPH : HIGH , BM25:Low ", bs("graph", "high", "bm25", "low")}),
		parseCase("skips_unknown_strategy", [2]any{"graphh:high,graph:low", bs("graph", "low")}),
		parseCase("skips_unknown_level", [2]any{"graph:0.1,semantic:medium", bs("semantic", "medium")}, [2]any{"graph:huge", Boosts{}}),
		parseCase("bare_strategy_defaults_to_medium", [2]any{"graph", bs("graph", "medium")}, [2]any{"graph:", bs("graph", "medium")},
			[2]any{"graph,semantic:high", bs("graph", "medium", "semantic", "high")}),
		parseCase("skips_empty_name", [2]any{":high", Boosts{}}),
		{"boosted_rrf_noop_when_no_boosts", func(t *testing.T) {
			if BoostedRRFScore(cand(0.5, sr("graph_rank", 1), "x"), Boosts{}, 60) != 0.5 {
				t.Fatal("changed")
			}
		}},
		{"boosted_rrf_promotes_the_arm_in_rank_space", func(t *testing.T) {
			div := LevelWeights("high").RankDivisor
			approx(t, BoostedRRFScore(cand(0.5, sr("graph_rank", 8), "x"), bs("graph", "high"), 60), 0.5+1.0/(60+8/div)-1.0/68)
		}},
		{"boosted_rrf_higher_level_boosts_more", func(t *testing.T) {
			c := cand(0.5, sr("graph_rank", 5), "x")
			lo, hi := BoostedRRFScore(c, bs("graph", "low"), 60), BoostedRRFScore(c, bs("graph", "high"), 60)
			if !(hi > lo && lo > 0.5) {
				t.Fatal(lo, hi)
			}
		}},
		{"boosted_rrf_is_rank_aware", func(t *testing.T) {
			top, deep := cand(1.0/61, sr("graph_rank", 1), "x"), cand(1.0/260, sr("graph_rank", 200), "x")
			if !(BoostedRRFScore(top, bs("graph", "high"), 60) > BoostedRRFScore(deep, bs("graph", "high"), 60)) {
				t.Fatal("not rank aware")
			}
		}},
		{"boost_delta_is_largest_where_the_cut_bites", func(t *testing.T) {
			top, deep := cand(1.0/61, sr("graph_rank", 1), "x"), cand(1.0/260, sr("graph_rank", 200), "x")
			if !(BoostedRRFScore(deep, bs("graph", "high"), 60)-deep.RRFScore > BoostedRRFScore(top, bs("graph", "high"), 60)-top.RRFScore) {
				t.Fatal("delta not largest deep")
			}
		}},
		{"boosted_rrf_ignores_non_matching_arm", func(t *testing.T) {
			if BoostedRRFScore(cand(0.5, sr("semantic_rank", 3), "x"), bs("graph", "high"), 60) != 0.5 {
				t.Fatal("changed")
			}
		}},
		{"additive_noop_when_no_boosts", func(t *testing.T) {
			if AdditiveStrategyBoost(sr("graph_rank", 1), Boosts{}) != 0 {
				t.Fatal("nonzero")
			}
		}},
		{"additive_rank_one_keeps_the_ceiling_and_deep_ranks_decay", func(t *testing.T) {
			approx(t, AdditiveStrategyBoost(sr("graph_rank", 1), bs("graph", "high")), bump("high", 1))
			approx(t, bump("high", 1), LevelWeights("high").Additive)
			deep := AdditiveStrategyBoost(sr("graph_rank", 200), bs("graph", "high"))
			approx(t, deep, bump("high", 200))
			if !(deep < 0.05) {
				t.Fatal(deep)
			}
			approx(t, AdditiveStrategyBoost(sr("graph_rank", 9), bs("graph", "high")), 0.25)
		}},
		{"additive_decreases_with_rank", func(t *testing.T) {
			top := AdditiveStrategyBoost(sr("graph_rank", 1), bs("graph", "high"))
			deep := AdditiveStrategyBoost(sr("graph_rank", 200), bs("graph", "high"))
			if !(top > deep && deep > 0) {
				t.Fatal(top, deep)
			}
		}},
		{"additive_sums_matched_arms", func(t *testing.T) {
			approx(t, AdditiveStrategyBoost(sr("graph_rank", 2, "semantic_rank", 5), bs("graph", "high", "semantic", "low")), bump("high", 2)+bump("low", 5))
		}},
		{"additive_sum_has_no_combined_cap", func(t *testing.T) {
			total := AdditiveStrategyBoost(sr("graph_rank", 1, "semantic_rank", 1), bs("graph", "high", "semantic", "high"))
			approx(t, total, 1.0)
			if !(total > LevelWeights("high").Additive) {
				t.Fatal(total)
			}
		}},
		{"additive_ignores_unmatched_arm", func(t *testing.T) {
			if AdditiveStrategyBoost(sr("semantic_rank", 1), bs("graph", "high")) != 0 {
				t.Fatal("nonzero")
			}
		}},
		{"the_temporal_exemption_only_applies_when_the_arm_surfaced_the_candidate", func(t *testing.T) {
			if AdditiveStrategyBoost(sr("semantic_rank", 1), bs("temporal", "high")) != 0 {
				t.Fatal("nonzero")
			}
		}},
		{"exempting_temporal_leaves_the_other_arms_decaying", func(t *testing.T) {
			approx(t, AdditiveStrategyBoost(sr("graph_rank", 200, "temporal_rank", 200), bs("graph", "high", "temporal", "high")),
				bump("high", 200)+LevelWeights("high").Additive)
			approx(t, AdditiveStrategyBoost(sr("graph_rank", 200), bs("graph", "high")), bump("high", 200))
		}},
		{"higher_levels_protect_the_arm_more_deeply", func(t *testing.T) {
			d := []int{maxRank(cut("low"), "graph"), maxRank(cut("medium"), "graph"), maxRank(cut("high"), "graph")}
			if d[0] >= d[1] || d[1] >= d[2] {
				t.Fatal(d)
			}
		}},
		{"rank_boost_crossover_is_independent_of_k", func(t *testing.T) {
			for _, k := range []int{10, 60, 200} {
				wins := cand(1.0/float64(k+39), sr("graph_rank", 39), "x")
				loses := cand(1.0/float64(k+41), sr("graph_rank", 41), "x")
				rival := cand(1.0/float64(k+10), sr("semantic_rank", 10), "x")
				if !(BoostedRRFScore(wins, bs("graph", "medium"), k) > BoostedRRFScore(rival, Boosts{}, k)) ||
					!(BoostedRRFScore(loses, bs("graph", "medium"), k) < BoostedRRFScore(rival, Boosts{}, k)) {
					t.Fatal(k)
				}
			}
			if LevelWeights("medium").RankDivisor != 4.0 {
				t.Fatal("divisor")
			}
		}},
		{"passthrough_under_cap_trim_is_identity", func(t *testing.T) {
			pool := boostPool()
			boosted := TrimMergedCandidates(slices.Clone(pool), 10, bs("graph", "high"))
			plain := TrimMergedCandidates(slices.Clone(pool), 10, Boosts{})
			eq(t, sortedByRRF(boosted.Kept), sortedByRRF(plain.Kept))
			eq(t, ids(boosted.Kept), ids(pool))
		}},
		{"passthrough_over_cap_changes_membership_not_rrf_order", func(t *testing.T) {
			boosted := TrimMergedCandidates(boostPool(), 2, bs("graph", "high"))
			plain := TrimMergedCandidates(boostPool(), 2, Boosts{})
			eq(t, sortedByRRF(boosted.Kept), []string{"sem1", "g3"})
			eq(t, sortedByRRF(plain.Kept), []string{"sem1", "sem2"})
			if boosted.Dropped != 2 {
				t.Fatal(boosted.Dropped)
			}
		}},
	}
	for _, rank := range []int{1, 9, 40} {
		cs = append(cs, portedCase{fmt.Sprintf("additive_is_monotonic_in_level_at_the_same_rank/%d", rank), func(t *testing.T) {
			lo := AdditiveStrategyBoost(sr("graph_rank", rank), bs("graph", "low"))
			me := AdditiveStrategyBoost(sr("graph_rank", rank), bs("graph", "medium"))
			hi := AdditiveStrategyBoost(sr("graph_rank", rank), bs("graph", "high"))
			if !(lo < me && me < hi) {
				t.Fatal(lo, me, hi)
			}
		}})
	}
	for _, level := range BoostLevelNames {
		for _, rank := range []int{1, 9, 200} {
			cs = append(cs, portedCase{fmt.Sprintf("temporal_bump_is_the_full_ceiling_at_every_rank/%s-%d", level, rank), func(t *testing.T) {
				approx(t, AdditiveStrategyBoost(sr("temporal_rank", rank), bs("temporal", level)), LevelWeights(level).Additive)
			}})
		}
		cs = append(cs,
			portedCase{"boost_never_starves_the_other_arm_at_the_cap/" + level, func(t *testing.T) {
				if maxRank(cut(level), "semantic") == 0 {
					t.Fatal("starved")
				}
			}},
			portedCase{"boost_never_displaces_the_head_of_the_other_arm/" + level, func(t *testing.T) {
				if !slices.Contains(cut(level), survivor{"semantic", 1}) {
					t.Fatal("head displaced")
				}
			}},
			portedCase{"boost_still_protects_the_arm_from_the_cut/" + level, func(t *testing.T) {
				if maxRank(cut(level), "graph") <= maxRank(cut(""), "graph") {
					t.Fatal("no protection")
				}
			}},
		)
	}
	return cs
}

// portedPipeline is the fusion and trim part of the stage-2 pipeline tests: three graph hits,
// graph:high, over and under the cap.
func portedPipeline() []portedCase {
	var cs []portedCase
	for _, capN := range []int{2, 10} {
		cs = append(cs, portedCase{fmt.Sprintf("passthrough_skips_stage2_through_recall/cap-%d", capN), func(t *testing.T) {
			graph := func() [][]*recall.RetrievalResult {
				var g []*recall.RetrievalResult
				for i := 1; i <= 3; i++ {
					g = append(g, &recall.RetrievalResult{ID: fmt.Sprintf("00000000-0000-0000-0000-%012d", i), FactType: "world"})
				}
				return [][]*recall.RetrievalResult{{}, {}, g}
			}
			boosted := TrimMergedCandidates(ReciprocalRankFusion(graph(), DefaultK), capN, bs("graph", "high"))
			plain := TrimMergedCandidates(ReciprocalRankFusion(graph(), DefaultK), capN, Boosts{})
			if len(boosted.Kept) != min(capN, 3) {
				t.Fatal(len(boosted.Kept))
			}
			eq(t, sortedByRRF(boosted.Kept), sortedByRRF(plain.Kept))
		}})
	}
	return cs
}

func allPorted() []portedCase {
	return slices.Concat(portedFusionCap(), portedInterleave(), portedRecallBoost(), portedPipeline())
}

// portedMin is the number of Python test cases P3.1 ports: test_fusion_cap.py 6,
// test_interleave_fusion.py 5, test_recall_boost.py 48 (P3.1 functions only), the fusion and trim
// part of test_recall_boost_pipeline.py 2.
const portedMin = 6 + 5 + 48 + 2

func TestPorted(t *testing.T) {
	for _, c := range allPorted() {
		t.Run(c.name, c.run)
	}
}

func TestPortedCount(t *testing.T) {
	if n := len(allPorted()); n < portedMin {
		t.Fatalf("%d ported cases, want >= %d", n, portedMin)
	}
}

// Port of tests/test_fusion_merges_arm_signals.py (96745927a).
func TestPortedMergedCandidateCarriesEveryArmsScore(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	r := func() *recall.RetrievalResult {
		return &recall.RetrievalResult{ID: "x", Text: "Alice hiked the Dolomites", FactType: "world"}
	}
	for name, fuse := range map[string]func([][]*recall.RetrievalResult) []*recall.MergedCandidate{
		"rrf":        func(l [][]*recall.RetrievalResult) []*recall.MergedCandidate { return ReciprocalRankFusion(l, DefaultK) },
		"interleave": InterleaveFusion,
	} {
		semantic, bm25, graph, temporal := r(), r(), r(), r()
		semantic.Similarity, bm25.BM25Score, graph.Activation = f(0.9), f(3.2), f(0.4)
		temporal.TemporalScore, temporal.TemporalProximity = f(0.87), f(0.87)
		out := fuse([][]*recall.RetrievalResult{{semantic}, {bm25}, {graph}, {temporal}})
		if len(out) != 1 {
			t.Fatalf("%s: %d candidates", name, len(out))
		}
		m := out[0].Retrieval
		if *m.Similarity != 0.9 || *m.BM25Score != 3.2 || *m.Activation != 0.4 || *m.TemporalScore != 0.87 || *m.TemporalProximity != 0.87 {
			t.Errorf("%s: merged %+v", name, m)
		}
		if semantic.TemporalProximity != nil {
			t.Errorf("%s: the semantic arm's row was changed", name)
		}
	}
}
