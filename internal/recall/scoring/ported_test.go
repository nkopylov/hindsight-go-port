package scoring

import (
	"math"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/fusion"
)

var (
	ported  int
	nowTest = time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
	days    = func(n float64) time.Duration { return time.Duration(n * 24 * float64(time.Hour)) }
)

func portedCase(t *testing.T) {
	t.Helper()
	ported++
}

func approx(t *testing.T, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("got %v, want %v (±%v)", got, want, tol)
	}
}

func tp(t time.Time) *time.Time { return &t }

type unit struct {
	ce                    float64
	start, end, mentioned *time.Time
	proximity             *float64
	rrf                   float64
	ranks                 recall.SourceRanks
	id                    string
	proofCount            *int64
}

func mk(u unit) *recall.ScoredResult {
	if u.rrf == 0 {
		u.rrf = 0.05
	}
	if u.id == "" {
		u.id = "test"
	}
	ret := &recall.RetrievalResult{ID: u.id, Text: "test", FactType: "world", OccurredStart: u.start, OccurredEnd: u.end,
		MentionedAt: u.mentioned, TemporalProximity: u.proximity, ProofCount: u.proofCount}
	sr := recall.NewScoredResult(&recall.MergedCandidate{Retrieval: ret, RRFScore: u.rrf, SourceRanks: u.ranks})
	sr.CrossEncoderScore, sr.CrossEncoderScoreNormalized, sr.Weight = 1.0, u.ce, u.ce
	return sr
}

func score(srs []*recall.ScoredResult, mod func(*Config)) {
	cfg := DefaultConfig()
	if mod != nil {
		mod(&cfg)
	}
	ApplyCombinedScoring(srs, nowTest, false, cfg)
}

func fp(x float64) *float64 { return &x }

const (
	rAlpha = DefaultRecencyAlpha
	tAlpha = DefaultTemporalAlpha
)

func decay(d float64) float64 {
	return ComputeRecencyDecay(d, DecayLinear, DefaultLinearWindowDays, DefaultHalflifeDays)
}

// test_combined_scoring.py :: TestBoostFormula
func TestPortedBoostFormula(t *testing.T) {
	t.Run("neutral_signals_leave_score_unchanged", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 0.6})
		score([]*recall.ScoredResult{sr}, nil)
		approx(t, sr.Weight, 0.6, 1e-9)
	})
	t.Run("max_recency_boost", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 0.5, start: tp(nowTest)})
		score([]*recall.ScoredResult{sr}, nil)
		approx(t, sr.Weight, 0.5*(1.0+rAlpha*0.5), 1e-6)
	})
	t.Run("min_recency_penalty", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 0.5, start: tp(nowTest.Add(-days(400)))})
		score([]*recall.ScoredResult{sr}, nil)
		approx(t, sr.Weight, 0.5*(1.0+rAlpha*(0.1-0.5)), 1e-6)
	})
	t.Run("max_temporal_boost", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 0.5, proximity: fp(1.0)})
		score([]*recall.ScoredResult{sr}, nil)
		approx(t, sr.Weight, 0.5*(1.0+tAlpha*0.5), 1e-6)
	})
	t.Run("temporal_none_is_neutral", func(t *testing.T) {
		portedCase(t)
		a, b := mk(unit{ce: 0.5}), mk(unit{ce: 0.5, proximity: fp(0.5)})
		score([]*recall.ScoredResult{a}, nil)
		score([]*recall.ScoredResult{b}, nil)
		approx(t, a.Weight, b.Weight, 1e-9)
	})
	t.Run("both_signals_combined", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 0.5, start: tp(nowTest), proximity: fp(1.0)})
		score([]*recall.ScoredResult{sr}, nil)
		approx(t, sr.Weight, 0.5*(1.0+rAlpha*0.5)*(1.0+tAlpha*0.5), 1e-6)
	})
	t.Run("boost_is_proportional_to_ce", func(t *testing.T) {
		portedCase(t)
		hi, lo := mk(unit{ce: 0.9, start: tp(nowTest)}), mk(unit{ce: 0.3, start: tp(nowTest)})
		score([]*recall.ScoredResult{hi, lo}, nil)
		f := 1.0 + rAlpha*0.5
		approx(t, hi.Weight, 0.9*f, 1e-6)
		approx(t, lo.Weight, 0.3*f, 1e-6)
	})
	t.Run("boost_capped", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 1.0, start: tp(nowTest), proximity: fp(1.0)})
		score([]*recall.ScoredResult{sr}, nil)
		if sr.Weight > (1+rAlpha/2)*(1+tAlpha/2)+1e-9 {
			t.Errorf("weight %v above the cap", sr.Weight)
		}
	})
	t.Run("rrf_normalized_always_zero", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 0.5})
		sr.RRFNormalized = 7
		score([]*recall.ScoredResult{sr}, nil)
		if sr.RRFNormalized != 0 {
			t.Errorf("rrf_normalized = %v", sr.RRFNormalized)
		}
	})
	t.Run("combined_score_equals_weight", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 0.7, start: tp(nowTest), proximity: fp(0.8)})
		score([]*recall.ScoredResult{sr}, nil)
		if sr.CombinedScore != sr.Weight {
			t.Errorf("combined %v != weight %v", sr.CombinedScore, sr.Weight)
		}
	})
	t.Run("model_calibration_independence", func(t *testing.T) {
		portedCase(t)
		recent, old := tp(nowTest.Add(-days(10))), tp(nowTest.Add(-days(300)))
		hr, hn := mk(unit{ce: 0.85, start: old}), mk(unit{ce: 0.60, start: recent})
		score([]*recall.ScoredResult{hr, hn}, nil)
		lr, ln := mk(unit{ce: 0.34, start: old}), mk(unit{ce: 0.24, start: recent})
		score([]*recall.ScoredResult{lr, ln}, nil)
		if !(hr.Weight > hn.Weight) || !(lr.Weight > ln.Weight) {
			t.Error("relevance must win for both calibrations")
		}
	})
	t.Run("no_effective_time_defaults_recency_neutral", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 0.5})
		score([]*recall.ScoredResult{sr}, nil)
		if sr.Recency != 0.5 {
			t.Errorf("recency %v", sr.Recency)
		}
		approx(t, sr.Weight, 0.5, 1e-9)
	})
	t.Run("mentioned_at_drives_recency_when_no_occurred_start", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 0.5, mentioned: tp(nowTest)})
		score([]*recall.ScoredResult{sr}, nil)
		if sr.Recency != 1.0 || !(sr.Weight > 0.5) {
			t.Errorf("recency %v weight %v", sr.Recency, sr.Weight)
		}
	})
	t.Run("occurred_end_is_last_recency_fallback", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 0.5, end: tp(nowTest.Add(-days(400)))})
		score([]*recall.ScoredResult{sr}, nil)
		if sr.Recency != 0.1 || !(sr.Weight < 0.5) {
			t.Errorf("recency %v weight %v", sr.Recency, sr.Weight)
		}
	})
	t.Run("occurred_start_takes_precedence_over_mentioned_at", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 0.5, start: tp(nowTest.Add(-days(10))), mentioned: tp(nowTest.Add(-days(400)))})
		score([]*recall.ScoredResult{sr}, nil)
		if !(sr.Recency > 0.9) {
			t.Errorf("recency %v", sr.Recency)
		}
	})
	t.Run("timezone_naive_occurred_start_handled", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 0.5, start: tp(time.Date(2024, 1, 1, 0, 0, 0, 0, pyfmt.Naive))})
		score([]*recall.ScoredResult{sr}, nil)
		if !(0 < sr.Weight && sr.Weight < 1) {
			t.Errorf("weight %v", sr.Weight)
		}
	})
	t.Run("custom_alpha_values", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 0.5, start: tp(nowTest)})
		score([]*recall.ScoredResult{sr}, func(c *Config) { c.RecencyAlpha, c.TemporalAlpha = 0.4, 0.0 })
		approx(t, sr.Weight, 0.5*(1.0+0.4*0.5), 1e-6)
		approx(t, sr.RecencyBoost, 1.2, 1e-6)
	})
	t.Run("future_event_recency_capped_at_one", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 0.5, start: tp(nowTest.Add(days(180)))})
		score([]*recall.ScoredResult{sr}, nil)
		if sr.Recency != 1.0 || sr.Weight > 0.5*(1.0+rAlpha*0.5)+1e-9 {
			t.Errorf("recency %v weight %v", sr.Recency, sr.Weight)
		}
	})
	t.Run("empty_list_is_noop", func(t *testing.T) {
		portedCase(t)
		score(nil, nil)
	})
}

// test_combined_scoring.py :: TestRecencyDecayFunction
func TestPortedRecencyDecayFunction(t *testing.T) {
	cd := func(d float64, f string, w, h float64) float64 { return ComputeRecencyDecay(d, f, w, h) }
	W, H := DefaultLinearWindowDays, DefaultHalflifeDays
	t.Run("linear_is_default_and_unchanged", func(t *testing.T) {
		portedCase(t)
		if decay(0) != 1.0 || decay(400) != 0.1 {
			t.Error("linear endpoints")
		}
		approx(t, decay(182.5), 0.5, 1e-6)
	})
	t.Run("linear_window_is_configurable", func(t *testing.T) {
		portedCase(t)
		approx(t, cd(365, DecayLinear, 730, H), 0.5, 1e-6)
	})
	t.Run("exponential_neutral_at_halflife", func(t *testing.T) {
		portedCase(t)
		if cd(0, DecayExponential, W, 90) != 1.0 {
			t.Error("age 0")
		}
		approx(t, cd(90, DecayExponential, W, 90), 0.5, 1e-9)
		approx(t, cd(180, DecayExponential, W, 90), 0.25, 1e-9)
	})
	t.Run("exponential_penalises_old_less_harshly_than_linear", func(t *testing.T) {
		portedCase(t)
		if !(cd(365, DecayExponential, W, 180) > cd(365, DecayLinear, W, H)) {
			t.Error("exponential should keep more freshness")
		}
	})
	t.Run("none_is_always_neutral", func(t *testing.T) {
		portedCase(t)
		if cd(0, DecayNone, W, H) != 0.5 || cd(10_000, DecayNone, W, H) != 0.5 {
			t.Error("none")
		}
	})
	t.Run("future_dates_clamp_to_max", func(t *testing.T) {
		portedCase(t)
		if cd(-100, DecayLinear, W, H) != 1.0 || cd(-100, DecayExponential, W, 90) != 1.0 {
			t.Error("future clamp")
		}
	})
	t.Run("far_future_dates_clamp_without_overflowing", func(t *testing.T) {
		portedCase(t)
		if cd(-92_160, DecayExponential, W, 90) != 1.0 || cd(-200_000, DecayExponential, W, 7) != 1.0 {
			t.Error("far future clamp")
		}
	})
	t.Run("far_future_unit_does_not_fail_scoring", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 0.5, start: tp(nowTest.AddDate(0, 0, 20_000))})
		score([]*recall.ScoredResult{sr}, func(c *Config) { c.DecayFunction, c.HalflifeDays = DecayExponential, 7.0 })
		if sr.Recency != 1.0 {
			t.Errorf("recency %v", sr.Recency)
		}
	})
	t.Run("nonpositive_halflife_falls_back_to_neutral", func(t *testing.T) {
		portedCase(t)
		if cd(30, DecayExponential, W, 0) != 0.5 {
			t.Error("halflife 0")
		}
	})
	t.Run("function_threads_through_apply_combined_scoring", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 0.5, start: tp(nowTest.Add(-days(180)))})
		score([]*recall.ScoredResult{sr}, func(c *Config) { c.DecayFunction = DecayNone })
		if sr.Recency != 0.5 {
			t.Errorf("recency %v", sr.Recency)
		}
		approx(t, sr.Weight, 0.5, 1e-9)
	})
}

func utc(y int, m time.Month, d, h, mi, s int) time.Time {
	return time.Date(y, m, d, h, mi, s, 0, time.UTC)
}

// test_combined_scoring.py :: TestPeriodDatedRecency
func TestPortedPeriodDatedRecency(t *testing.T) {
	recency := func(u unit) float64 {
		sr := mk(u)
		score([]*recall.ScoredResult{sr}, nil)
		return sr.Recency
	}
	t.Run("coarse_current_year_is_neutral_not_stale", func(t *testing.T) {
		portedCase(t)
		if r := recency(unit{ce: 0.5, start: tp(utc(2024, 1, 1, 0, 0, 0)), end: tp(utc(2024, 12, 31, 23, 59, 59))}); r != 0.5 {
			t.Errorf("recency %v", r)
		}
	})
	t.Run("coarse_month_is_neutral", func(t *testing.T) {
		portedCase(t)
		if r := recency(unit{ce: 0.5, start: tp(utc(2024, 5, 1, 0, 0, 0)), end: tp(utc(2024, 5, 31, 23, 59, 59))}); r != 0.5 {
			t.Errorf("recency %v", r)
		}
	})
	t.Run("old_coarse_dates_still_decay", func(t *testing.T) {
		portedCase(t)
		if r := recency(unit{ce: 0.5, start: tp(utc(2015, 1, 1, 0, 0, 0)), end: tp(utc(2015, 12, 31, 23, 59, 59))}); r != 0.1 {
			t.Errorf("recency %v", r)
		}
	})
	t.Run("coarse_date_scored_from_end_not_start", func(t *testing.T) {
		portedCase(t)
		start, end := utc(2023, 10, 1, 0, 0, 0), utc(2023, 10, 31, 23, 59, 59)
		r := recency(unit{ce: 0.5, start: &start, end: &end})
		fromEnd := pyfmt.TotalSeconds(pyfmt.MicrosBetween(nowTest, end)) / 86400
		fromStart := pyfmt.TotalSeconds(pyfmt.MicrosBetween(nowTest, start)) / 86400
		if !(r < 0.5) || !(r > decay(fromStart)) {
			t.Errorf("recency %v", r)
		}
		approx(t, r, decay(fromEnd), 1e-9)
	})
	t.Run("genuine_interval_keeps_existing_behaviour", func(t *testing.T) {
		portedCase(t)
		if r := recency(unit{ce: 0.5, start: tp(nowTest.Add(-days(300))), end: tp(nowTest.Add(-days(5)))}); r != decay(300) {
			t.Errorf("recency %v", r)
		}
	})
	t.Run("single_day_span_is_an_instant", func(t *testing.T) {
		portedCase(t)
		day := utc(2024, 5, 30, 0, 0, 0)
		spanned := mk(unit{ce: 0.5, start: &day, end: tp(utc(2024, 5, 30, 23, 59, 59))})
		point := mk(unit{ce: 0.5, start: &day, end: &day})
		score([]*recall.ScoredResult{spanned, point}, nil)
		if spanned.Recency != point.Recency || !(spanned.Recency > 0.9) {
			t.Errorf("spanned %v point %v", spanned.Recency, point.Recency)
		}
	})
	t.Run("point_dates_are_unaffected", func(t *testing.T) {
		portedCase(t)
		recent := mk(unit{ce: 0.5, start: tp(nowTest.Add(-days(2)))})
		old := mk(unit{ce: 0.5, start: tp(nowTest.Add(-days(200)))})
		score([]*recall.ScoredResult{recent, old}, nil)
		if recent.Recency != decay(2) || old.Recency != decay(200) || !(recent.CombinedScore > old.CombinedScore) {
			t.Error("point dates")
		}
	})
	t.Run("leap_year_span_is_recognised", func(t *testing.T) {
		portedCase(t)
		if r := recency(unit{ce: 0.5, start: tp(utc(2024, 1, 1, 0, 0, 0)), end: tp(utc(2025, 1, 1, 0, 0, 0))}); r != 0.5 {
			t.Errorf("recency %v", r)
		}
	})
	t.Run("all_three_period_end_encodings_are_recognised", func(t *testing.T) {
		portedCase(t)
		for _, end := range []time.Time{utc(2015, 12, 31, 23, 59, 59), utc(2015, 12, 31, 0, 0, 0), utc(2016, 1, 1, 0, 0, 0)} {
			if !SpansCalendarPeriod(utc(2015, 1, 1, 0, 0, 0), end) {
				t.Errorf("%v not recognised", end)
			}
		}
	})
	t.Run("span_longer_than_the_period_is_not_coarse", func(t *testing.T) {
		portedCase(t)
		if SpansCalendarPeriod(utc(2015, 1, 1, 0, 0, 0), utc(2016, 3, 1, 0, 0, 0)) ||
			SpansCalendarPeriod(utc(2015, 1, 1, 0, 0, 0), utc(2015, 3, 1, 0, 0, 0)) {
			t.Error("interval read as coarse")
		}
	})
	t.Run("sub_second_ordering_offset_does_not_break_detection", func(t *testing.T) {
		portedCase(t)
		off := 430 * time.Millisecond
		if r := recency(unit{ce: 0.5, start: tp(utc(2015, 1, 1, 0, 0, 0).Add(off)), end: tp(utc(2015, 12, 31, 23, 59, 59).Add(off))}); r != 0.1 {
			t.Errorf("recency %v", r)
		}
	})
	t.Run("coarse_date_no_longer_loses_to_newer_unrelated_fact", func(t *testing.T) {
		portedCase(t)
		coarse := mk(unit{ce: 0.999924, start: tp(utc(2024, 1, 1, 0, 0, 0)), end: tp(utc(2024, 12, 31, 23, 59, 59))})
		recent := mk(unit{ce: 0.900004, start: tp(nowTest.Add(-days(6)))})
		score([]*recall.ScoredResult{coarse, recent}, nil)
		if !(coarse.CombinedScore > recent.CombinedScore) {
			t.Error("coarse fact lost")
		}
	})
}

func ids(srs []*recall.ScoredResult) []string {
	out := make([]string, len(srs))
	for i, sr := range srs {
		out[i] = sr.ID()
	}
	return out
}

// test_recall_min_score.py, the post-query floors and score order without the database.
func TestPortedMinScores(t *testing.T) {
	pool := func() []*recall.ScoredResult {
		return []*recall.ScoredResult{mk(unit{id: "a", ce: 0.9}), mk(unit{id: "b", ce: 0.6}), mk(unit{id: "c", ce: 0.3})}
	}
	t.Run("results_ordered_by_descending_final", func(t *testing.T) {
		portedCase(t)
		srs := []*recall.ScoredResult{mk(unit{id: "c", ce: 0.3}), mk(unit{id: "a", ce: 0.9}), mk(unit{id: "b", ce: 0.6})}
		SortByWeight(srs)
		if !slices.Equal(ids(srs), []string{"a", "b", "c"}) {
			t.Error(ids(srs))
		}
	})
	t.Run("none_is_no_op", func(t *testing.T) {
		portedCase(t)
		srs := pool()
		got, ignored := FilterMinScores(srs, nil, nil, "local")
		if !slices.Equal(ids(got), ids(srs)) || ignored {
			t.Error(ids(got))
		}
	})
	t.Run("final_floor_filters_and_is_a_subset", func(t *testing.T) {
		portedCase(t)
		srs := pool()
		threshold := 0.3 + (0.6-0.3)/2
		got, _ := FilterMinScores(srs, nil, &threshold, "local")
		if !slices.Equal(ids(got), []string{"a", "b"}) {
			t.Error(ids(got))
		}
	})
	t.Run("final_floor_above_all_returns_empty", func(t *testing.T) {
		portedCase(t)
		got, _ := FilterMinScores(pool(), nil, fp(1.9), "local")
		if got == nil || len(got) != 0 {
			t.Errorf("%v", ids(got))
		}
	})
	t.Run("reranker_floor_filters", func(t *testing.T) {
		portedCase(t)
		got, _ := FilterMinScores(pool(), fp(0.9), nil, "local")
		if !slices.Equal(ids(got), []string{"a"}) {
			t.Error(ids(got))
		}
	})
	t.Run("floor_is_skipped_after_failover_to_it", func(t *testing.T) {
		portedCase(t)
		got, ignored := FilterMinScores(pool(), fp(0.99), nil, "typesafe")
		if !slices.Equal(ids(got), []string{"a", "b", "c"}) || !ignored {
			t.Error(ids(got), ignored)
		}
	})
	t.Run("boosts_apply_to_a_cross_encoder", func(t *testing.T) {
		portedCase(t)
		sr := mk(unit{ce: 1.0, start: tp(nowTest)})
		score([]*recall.ScoredResult{sr}, nil)
		if !(sr.Weight > 1.0) {
			t.Errorf("weight %v", sr.Weight)
		}
	})
}

func cands(n int) []*recall.MergedCandidate {
	out := make([]*recall.MergedCandidate, n)
	for i := range out {
		out[i] = &recall.MergedCandidate{Retrieval: &recall.RetrievalResult{ID: strconv.Itoa(i), Text: "Document " + strconv.Itoa(i),
			FactType: "world"}, RRFScore: 1.0 / float64(i+1)}
	}
	return out
}

func scores(xs ...float64) []*float64 {
	out := make([]*float64, len(xs))
	for i := range xs {
		out[i] = &xs[i]
	}
	return out
}

// test_reranker_score_normalization.py (the failover-chain concurrency cases need MultiCrossEncoder, removed by D9)
func TestPortedRerankNormalization(t *testing.T) {
	t.Run("passthrough_for_0_1_scores", func(t *testing.T) {
		portedCase(t)
		got := ScoreReranked(cands(3), scores(0.1, 0.5, 0.9), false)
		for i, want := range []float64{0.9, 0.5, 0.1} {
			if got[i].CrossEncoderScore != want || got[i].CrossEncoderScoreNormalized != want {
				t.Errorf("%d: %v %v", i, got[i].CrossEncoderScore, got[i].CrossEncoderScoreNormalized)
			}
		}
	})
	t.Run("low_confidence_scores_preserved", func(t *testing.T) {
		portedCase(t)
		got := ScoreReranked(cands(4), scores(0.0077, 0.0033, 0.0021, 0.0003), false)
		for _, sr := range got {
			if !(sr.CrossEncoderScoreNormalized < 0.01) {
				t.Errorf("%v inflated", sr.CrossEncoderScoreNormalized)
			}
		}
		approx(t, got[0].CrossEncoderScoreNormalized, 0.0077, 1e-12)
	})
	t.Run("sigmoid_normalization_for_logits", func(t *testing.T) {
		portedCase(t)
		got := ScoreReranked(cands(3), scores(2.0, -1.0, 0.0), false)
		want := []float64{1 / (1 + math.Exp(-2.0)), 1 / (1 + math.Exp(0.0)), 1 / (1 + math.Exp(1.0))}
		for i := range want {
			approx(t, got[i].CrossEncoderScoreNormalized, want[i], 1e-6*want[i])
		}
		if got[0].CrossEncoderScore != 2.0 || !(got[0].CrossEncoderScoreNormalized > 0.5) {
			t.Error("top logit")
		}
	})
	t.Run("empty_candidates_returns_empty", func(t *testing.T) {
		portedCase(t)
		if got := ScoreReranked(nil, nil, false); got == nil || len(got) != 0 {
			t.Error(got)
		}
	})
	t.Run("boundary_scores_passthrough", func(t *testing.T) {
		portedCase(t)
		for _, sr := range ScoreReranked(cands(3), scores(0.0, 1.0, 0.5), false) {
			if sr.CrossEncoderScore != sr.CrossEncoderScoreNormalized {
				t.Errorf("%v -> %v", sr.CrossEncoderScore, sr.CrossEncoderScoreNormalized)
			}
		}
	})
	t.Run("zero_scores_survive_an_ordinary_reranker", func(t *testing.T) {
		portedCase(t)
		if got := ScoreReranked(cands(3), scores(0.5, 0.0, 0.2), false); len(got) != 3 {
			t.Error(len(got))
		}
	})
	t.Run("zero_scores_are_dropped_when_the_reranker_judges_relevance", func(t *testing.T) {
		portedCase(t)
		got := ScoreReranked(cands(3), scores(0.5, 0.0, 0.2), true)
		if len(got) != 2 || got[0].Weight != 0.5 || got[1].Weight != 0.2 {
			t.Error(ids(got))
		}
	})
	t.Run("rerank_timeout_keeps_unscored_candidates_in_rrf_order", func(t *testing.T) {
		portedCase(t)
		got := ScoreReranked(cands(5), []*float64{fp(1.0), fp(5.0), nil, nil, nil}, false)
		texts := make([]string, len(got))
		for i, sr := range got {
			texts[i] = sr.Retrieval().Text
		}
		if !slices.Equal(texts, []string{"Document 1", "Document 0", "Document 2", "Document 3", "Document 4"}) {
			t.Error(texts)
		}
		for _, sr := range got[2:] {
			if sr.Weight != 0 || sr.CrossEncoderScoreNormalized != 0 {
				t.Error("unscored tail carries confidence")
			}
		}
	})
}

// test_recall_scoring_time.py (the recall_async wiring belongs to the orchestration, the date
// rendering to the response)
func TestPortedScoringNow(t *testing.T) {
	want := time.Date(2023, 5, 30, 13, 53, 0, 0, time.UTC)
	t.Run("uses_question_date", func(t *testing.T) {
		portedCase(t)
		if got := mustScoringNow(t, &want, clock.NewFixed(nowTest)); !got.Equal(want) || got.Location() != time.UTC {
			t.Error(got)
		}
	})
	t.Run("normalizes_naive_question_date_to_utc", func(t *testing.T) {
		portedCase(t)
		q := time.Date(2023, 5, 30, 13, 53, 0, 0, pyfmt.Naive)
		if got := mustScoringNow(t, &q, clock.NewFixed(nowTest)); got != want {
			t.Error(got)
		}
	})
	t.Run("converts_aware_question_date_to_utc", func(t *testing.T) {
		portedCase(t)
		q := time.Date(2023, 5, 30, 21, 53, 0, 0, time.FixedZone("", 8*3600))
		if got := mustScoringNow(t, &q, clock.NewFixed(nowTest)); got != want {
			t.Error(got)
		}
	})
	t.Run("falls_back_to_current_time", func(t *testing.T) {
		portedCase(t)
		now := time.Date(2026, 5, 27, 12, 0, 0, 0, time.UTC)
		if got := mustScoringNow(t, nil, clock.NewFixed(now)); got != now {
			t.Error(got)
		}
	})
}

func mustScoringNow(t *testing.T, q *time.Time, c clock.Clock) time.Time {
	t.Helper()
	got, err := ScoringNow(q, c)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func boosted(weight float64, ranks recall.SourceRanks, id string) *recall.ScoredResult {
	sr := recall.NewScoredResult(&recall.MergedCandidate{Retrieval: &recall.RetrievalResult{ID: id, Text: "t", FactType: "world"},
		SourceRanks: ranks})
	sr.Weight = weight
	return sr
}

func rk(pairs ...any) recall.SourceRanks {
	var s recall.SourceRanks
	for i := 0; i < len(pairs); i += 2 {
		s.Set(pairs[i].(string), pairs[i+1].(int))
	}
	return s
}

var graphHigh = fusion.Boosts{{Strategy: "graph", Level: "high"}}

// test_recall_boost.py and test_recall_boost_pipeline.py, the stage-2 cases.
func TestPortedStage2(t *testing.T) {
	high := fusion.LevelWeights("high").Additive
	t.Run("stage2_passthrough_modes_skip_the_bump", func(t *testing.T) {
		portedCase(t)
		if !Stage2Passthrough("rrf", "tei") || !Stage2Passthrough("cross_encoder", "rrf") ||
			Stage2Passthrough("cross_encoder", "tei") || Stage2Passthrough("cross_encoder", "") {
			t.Error("passthrough modes")
		}
		row := boosted(0.2, rk("graph_rank", 1), "x")
		if tok, _ := ApplyPostRerankBoost([]*recall.ScoredResult{row}, graphHigh, Stage2Passthrough("rrf", "tei")); tok != "stage2=skipped_passthrough" || row.Weight != 0.2 {
			t.Error(tok, row.Weight)
		}
		live := boosted(0.2, rk("graph_rank", 1), "live")
		if tok, _ := ApplyPostRerankBoost([]*recall.ScoredResult{live}, graphHigh, Stage2Passthrough("cross_encoder", "tei")); tok != "stage2=rank_decay" {
			t.Error(tok)
		}
		approx(t, live.Weight, 0.2+high, 1e-12)
	})
	t.Run("rank_decay_can_fall_below_min_final", func(t *testing.T) {
		portedCase(t)
		sr := boosted(0.04, rk("graph_rank", 200), "x")
		ApplyPostRerankBoost([]*recall.ScoredResult{sr}, graphHigh, false)
		if !(0.04+high >= 0.5) || sr.Weight >= 0.5 {
			t.Error(sr.Weight)
		}
		if got, _ := FilterMinScores([]*recall.ScoredResult{sr}, nil, fp(0.5), "tei"); len(got) != 0 {
			t.Error("row kept")
		}
	})
	t.Run("empty_boosts_leave_stage2_unlogged", func(t *testing.T) {
		portedCase(t)
		row := boosted(0.4, rk("graph_rank", 1), "x")
		if _, ok := ApplyPostRerankBoost([]*recall.ScoredResult{row}, fusion.Boosts{}, false); ok || row.Weight != 0.4 {
			t.Error(ok, row.Weight)
		}
	})
	t.Run("a_temporal_candidate_keeps_its_cross_encoder_order", func(t *testing.T) {
		portedCase(t)
		rows := []*recall.ScoredResult{boosted(0.40, rk("temporal_rank", 1), "weaker"), boosted(0.55, rk("temporal_rank", 40), "best")}
		ApplyPostRerankBoost(rows, fusion.Boosts{{Strategy: "temporal", Level: "medium"}}, false)
		SortByWeight(rows)
		if !slices.Equal(ids(rows), []string{"best", "weaker"}) {
			t.Error(ids(rows))
		}
	})
	t.Run("deep_rank_bump_still_beats_a_tiny_absolute_score", func(t *testing.T) {
		portedCase(t)
		var rows []*recall.ScoredResult
		for i := range 20 {
			rows = append(rows, boosted(0.01, nil, "s"+strconv.Itoa(i)))
		}
		for rank := 1; rank <= 300; rank++ {
			rows = append(rows, boosted(0, rk("graph_rank", rank), "g"+strconv.Itoa(rank)))
		}
		if tok, _ := ApplyPostRerankBoost(rows, graphHigh, false); tok != "stage2=rank_decay" {
			t.Error(tok)
		}
		SortByWeight(rows)
		for _, sr := range rows[:20] {
			if sr.ID()[0] != 'g' {
				t.Error(sr.ID())
			}
		}
		if r, _ := rows[19].Candidate.SourceRanks.Get("graph_rank"); r != 20 {
			t.Error(r)
		}
	})

	pool := func() []*recall.MergedCandidate {
		mc := func(score float64, key string, rank int, id string) *recall.MergedCandidate {
			return &recall.MergedCandidate{Retrieval: &recall.RetrievalResult{ID: id, Text: "t", FactType: "world"},
				RRFScore: score, SourceRanks: rk(key, rank)}
		}
		return []*recall.MergedCandidate{mc(1.0/61, "semantic_rank", 1, "sem1"), mc(1.0/62, "semantic_rank", 2, "sem2"),
			mc(1.0/63, "graph_rank", 3, "g3"), mc(1.0/100, "graph_rank", 40, "g40")}
	}
	finish := func(cap int, boosts fusion.Boosts) ([]*recall.ScoredResult, string, bool) {
		kept := slices.Clone(fusion.TrimMergedCandidates(pool(), cap, boosts).Kept)
		slices.SortStableFunc(kept, func(a, b *recall.MergedCandidate) int {
			switch {
			case a.RRFScore > b.RRFScore:
				return -1
			case a.RRFScore < b.RRFScore:
				return 1
			}
			return 0
		})
		srs := make([]*recall.ScoredResult, len(kept))
		for i, mc := range kept {
			srs[i] = recall.NewScoredResult(mc)
		}
		ApplyCombinedScoring(srs, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), true, DefaultConfig())
		tok, ok := ApplyPostRerankBoost(srs, boosts, Stage2Passthrough("rrf", "local"))
		SortByWeight(srs)
		return srs, tok, ok
	}
	t.Run("passthrough_under_cap_matches_no_boost", func(t *testing.T) {
		portedCase(t)
		b, tok, _ := finish(10, graphHigh)
		p, _, ok := finish(10, fusion.Boosts{})
		if tok != "stage2=skipped_passthrough" || ok || !slices.Equal(ids(b), ids(p)) {
			t.Error(tok, ok, ids(b), ids(p))
		}
		for i := range b {
			approx(t, b[i].Weight, p[i].Weight, 1e-12)
		}
	})
	t.Run("passthrough_over_cap_changes_membership_not_rrf_order", func(t *testing.T) {
		portedCase(t)
		b, tok, _ := finish(2, graphHigh)
		p, _, _ := finish(2, fusion.Boosts{})
		if tok != "stage2=skipped_passthrough" || !slices.Equal(ids(b), []string{"sem1", "g3"}) ||
			!slices.Equal(ids(p), []string{"sem1", "sem2"}) {
			t.Error(tok, ids(b), ids(p))
		}
		approx(t, b[1].Weight, b[1].CombinedScore, 1e-12)
		approx(t, b[1].Weight, 0.1, 1e-12)
	})
}

func TestPortedCount(t *testing.T) {
	ported = 0
	for _, f := range []func(*testing.T){TestPortedBoostFormula, TestPortedRecencyDecayFunction, TestPortedPeriodDatedRecency,
		TestPortedMinScores, TestPortedRerankNormalization, TestPortedScoringNow, TestPortedStage2} {
		t.Run("", f)
	}
	if ported < 67 {
		t.Errorf("%d ported cases, want at least 67", ported)
	}
	t.Logf("%d ported cases", ported)
}
