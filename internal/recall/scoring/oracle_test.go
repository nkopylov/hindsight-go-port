package scoring

import (
	"math"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/fusion"
)

// ulpAllowed reads ulp_allow.txt: the oracle functions whose floats may differ by 1e-12 relative.
func ulpAllowed(t *testing.T) map[string]bool {
	b, err := os.ReadFile("ulp_allow.txt")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, line := range strings.Split(string(b), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			out[line] = true
		}
	}
	return out
}

func run(t *testing.T, cases []oracletest.Case) {
	t.Helper()
	allow := ulpAllowed(t)
	for i := range cases {
		cases[i].Approx = allow[cases[i].Fn]
	}
	rep := oracletest.Run(t, oracletest.Pool(t, oracle.Options{}), cases)
	if rep.Approx > 0 {
		t.Logf("ULP counter: %d float(s) differ within 1e-12 relative (P3-D11)", rep.Approx)
	}
}

var zones = []*time.Location{time.UTC, time.UTC, time.UTC, pyfmt.Naive, time.FixedZone("", 8*3600), time.FixedZone("", -(5*3600 + 30*60))}

var specials = []float64{0, math.Copysign(0, -1), math.NaN(), math.Inf(1), math.Inf(-1), 5e-324, 1e-300,
	math.MaxFloat64, 1, 0.5, 0.1, -1, 90, 182.5, 365, 730, -92160, 1e300}

func genFloat(r *rand.Rand) float64 {
	switch r.IntN(5) {
	case 0:
		return specials[r.IntN(len(specials))]
	case 1:
		return math.Float64frombits(r.Uint64())
	case 2:
		return float64(r.IntN(2000)) - 500
	}
	return (r.Float64() - 0.2) * 1000
}

func genUnit(r *rand.Rand) float64 {
	switch r.IntN(6) {
	case 0:
		return specials[r.IntN(len(specials))]
	case 1:
		return float64(r.IntN(5)) / 4
	}
	return r.Float64()
}

var anchor = time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)

func genTime(r *rand.Rand, loc *time.Location) time.Time {
	switch r.IntN(6) {
	case 0:
		y := []int{1, 2, 1970, 9998, 9999}[r.IntN(5)]
		return time.Date(y, time.Month(1+r.IntN(12)), 1+r.IntN(28), r.IntN(24), r.IntN(60), r.IntN(60), r.IntN(1e6)*1000, loc)
	case 1:
		return time.Date(1990+r.IntN(40), time.Month(1+r.IntN(12)), 1+r.IntN(28), r.IntN(24), r.IntN(60), r.IntN(60), r.IntN(1e6)*1000, loc)
	}
	d := time.Duration(r.Int64N(int64(800*24*time.Hour))) - 400*24*time.Hour
	t := anchor.Add(d).Truncate(time.Microsecond)
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), loc)
}

// genPeriod draws an occurred range, often a calendar month or year spelled one of the ways
// extraction ends a period, sometimes shifted by a sub-second offset.
func genPeriod(r *rand.Rand) (time.Time, time.Time) {
	loc := zones[r.IntN(len(zones))]
	eloc := loc
	if r.IntN(4) == 0 {
		eloc = zones[r.IntN(len(zones))]
	}
	if r.IntN(3) == 0 {
		return genTime(r, loc), genTime(r, eloc)
	}
	y := 2014 + r.IntN(13)
	if r.IntN(10) == 0 {
		y = []int{1, 1900, 2000, 9998}[r.IntN(4)]
	}
	mo := time.Month(1 + r.IntN(12))
	start := time.Date(y, mo, 1, 0, 0, 0, 0, loc)
	end := start.AddDate(0, 1, 0)
	if r.IntN(2) == 0 {
		start = time.Date(y, 1, 1, 0, 0, 0, 0, loc)
		end = start.AddDate(1, 0, 0)
	}
	cuts := []time.Duration{0, time.Second, 24 * time.Hour, 24*time.Hour + time.Microsecond, -time.Microsecond,
		time.Microsecond, time.Duration(r.Int64N(int64(48 * time.Hour)))}
	end = end.Add(-cuts[r.IntN(len(cuts))]).Truncate(time.Microsecond)
	if r.IntN(3) == 0 {
		off := time.Duration(r.IntN(1000)) * time.Millisecond
		start, end = start.Add(off), end.Add(off)
	}
	end = end.In(eloc)
	if eloc == pyfmt.Naive || loc == pyfmt.Naive {
		end = time.Date(end.Year(), end.Month(), end.Day(), end.Hour(), end.Minute(), end.Second(), end.Nanosecond(), eloc)
	}
	return start, end
}

var decayFunctions = []string{DecayLinear, DecayLinear, DecayExponential, DecayExponential, DecayNone, "garbage"}

func genDecay(r *rand.Rand) (string, float64, float64) {
	window, halflife := DefaultLinearWindowDays, DefaultHalflifeDays
	if r.IntN(3) == 0 {
		window = genFloat(r)
	}
	if r.IntN(3) == 0 {
		halflife = genFloat(r)
	}
	return decayFunctions[r.IntN(len(decayFunctions))], window, halflife
}

func decayArgs(m map[string]any, f string, w, h float64) map[string]any {
	m["function"], m["linear_window_days"], m["halflife_days"] = f, oracletest.Bits(w), oracletest.Bits(h)
	return m
}

func optTime(r *rand.Rand, t time.Time) *time.Time {
	if r.IntN(4) == 0 {
		return nil
	}
	return &t
}

func putTime(m map[string]any, key string, t *time.Time) {
	if t != nil {
		m[key] = oracletest.DateTime(*t)
	}
}

func awareNow(r *rand.Rand) time.Time {
	return genTime(r, []*time.Location{time.UTC, time.FixedZone("", 3600)}[r.IntN(2)])
}

func TestOracleRecency(t *testing.T) {
	n := oracletest.Cases(t)
	r := oracletest.Rand(t)
	var cases []oracletest.Case
	for range n {
		days := genFloat(r)
		f, w, h := genDecay(r)
		cases = append(cases, oracletest.Case{Fn: "recall.compute_recency_decay",
			Args: decayArgs(map[string]any{"days_ago": oracletest.Bits(days)}, f, w, h),
			Want: func() any { return oracletest.Bits(ComputeRecencyDecay(days, f, w, h)) }})

		start, end := genPeriod(r)
		if (start.Location() == pyfmt.Naive) != (end.Location() == pyfmt.Naive) {
			end = time.Date(end.Year(), end.Month(), end.Day(), end.Hour(), end.Minute(), end.Second(), end.Nanosecond(), start.Location())
		}
		cases = append(cases, oracletest.Case{Fn: "recall.spans_calendar_period",
			Args: map[string]any{"start": oracletest.DateTime(start), "end": oracletest.DateTime(end)},
			Want: func() any { return SpansCalendarPeriod(start, end) }})

		os, oe := genPeriod(r)
		occStart, occEnd := optTime(r, os), optTime(r, oe)
		mentioned := optTime(r, genTime(r, zones[r.IntN(len(zones))]))
		now := awareNow(r)
		f2, w2, h2 := genDecay(r)
		args := decayArgs(map[string]any{"now": oracletest.DateTime(now)}, f2, w2, h2)
		putTime(args, "occurred_start", occStart)
		putTime(args, "occurred_end", occEnd)
		putTime(args, "mentioned_at", mentioned)
		cases = append(cases, oracletest.Case{Fn: "recall.recency_for_unit", Args: args,
			Want: func() any {
				return oracletest.Bits(RecencyForUnit(occStart, occEnd, mentioned, now, f2, w2, h2))
			}})
	}
	run(t, cases)
}

var tieRRF = []float64{1.0 / 61, 1.0 / 62, 1.0 / 63, 2.0 / 61, 0, math.Copysign(0, -1), math.Inf(1), 3, 2}

func genScored(r *rand.Rand, n int) ([]any, func() []*recall.ScoredResult) {
	js := make([]any, n)
	type spec struct {
		rrf, ce, weight float64
		start, end, men *time.Time
		prox            *float64
		proof           *int64
		ranks           recall.SourceRanks
	}
	specs := make([]spec, n)
	for i := range n {
		s := spec{rrf: tieRRF[r.IntN(len(tieRRF))], ce: genUnit(r), weight: genUnit(r)}
		if r.IntN(3) == 0 {
			s.rrf = r.Float64()
		}
		os, oe := genPeriod(r)
		s.start, s.end = optTime(r, os), optTime(r, oe)
		s.men = optTime(r, genTime(r, zones[r.IntN(len(zones))]))
		if r.IntN(2) == 0 {
			p := genUnit(r)
			s.prox = &p
		}
		if r.IntN(2) == 0 {
			pc := []int64{0, 1, 2, 3, 150, 148, 149, -1, math.MaxInt64, 1 << 53, 1<<53 + 1}[r.IntN(11)]
			if r.IntN(2) == 0 {
				pc = r.Int64N(100000)
			}
			s.proof = &pc
		}
		for _, k := range []string{"semantic_rank", "graph_rank", "temporal_rank", "bm25_rank"} {
			if r.IntN(2) == 0 {
				s.ranks = append(s.ranks, recall.SourceRank{Key: k, Rank: 1 + r.IntN(400)})
			}
		}
		specs[i] = s
		m := map[string]any{"rrf_score": oracletest.Bits(s.rrf), "ce_norm": oracletest.Bits(s.ce), "weight": oracletest.Bits(s.weight)}
		putTime(m, "occurred_start", s.start)
		putTime(m, "occurred_end", s.end)
		putTime(m, "mentioned_at", s.men)
		if s.prox != nil {
			m["temporal_proximity"] = oracletest.Bits(*s.prox)
		}
		if s.proof != nil {
			m["proof_count"] = *s.proof
		}
		ranks := make([]any, len(s.ranks))
		for j, e := range s.ranks {
			ranks[j] = []any{e.Key, e.Rank}
		}
		m["source_ranks"] = ranks
		js[i] = m
	}
	build := func() []*recall.ScoredResult {
		out := make([]*recall.ScoredResult, n)
		for i, s := range specs {
			ret := &recall.RetrievalResult{ID: strconv.Itoa(i), Text: "t", FactType: "world", OccurredStart: s.start,
				OccurredEnd: s.end, MentionedAt: s.men, TemporalProximity: s.prox, ProofCount: s.proof}
			sr := recall.NewScoredResult(&recall.MergedCandidate{Retrieval: ret, RRFScore: s.rrf, SourceRanks: s.ranks})
			sr.CrossEncoderScore, sr.CrossEncoderScoreNormalized, sr.Weight = s.ce, s.ce, s.weight
			out[i] = sr
		}
		return out
	}
	return js, build
}

func scoredJSON(srs []*recall.ScoredResult) []any {
	out := make([]any, len(srs))
	for i, sr := range srs {
		out[i] = map[string]any{"id": sr.ID(), "ce_norm": oracletest.Bits(sr.CrossEncoderScoreNormalized),
			"rrf_normalized": oracletest.Bits(sr.RRFNormalized), "recency": oracletest.Bits(sr.Recency),
			"temporal": oracletest.Bits(sr.Temporal), "proof_norm": oracletest.Bits(sr.ProofNorm),
			"recency_boost": oracletest.Bits(sr.RecencyBoost), "combined": oracletest.Bits(sr.CombinedScore),
			"weight": oracletest.Bits(sr.Weight)}
	}
	return out
}

func genBoosts(r *rand.Rand) fusion.Boosts {
	b := fusion.Boosts{}
	for _, i := range r.Perm(len(fusion.StrategyNames))[:r.IntN(len(fusion.StrategyNames)+1)] {
		b = append(b, fusion.Boost{Strategy: fusion.StrategyNames[i], Level: fusion.BoostLevelNames[r.IntN(len(fusion.BoostLevelNames))]})
	}
	return b
}

func TestOracleCombinedScoring(t *testing.T) {
	n := oracletest.Cases(t)
	r := oracletest.Rand(t)
	var cases []oracletest.Case
	for range n {
		size := r.IntN(9)
		js, build := genScored(r, size)
		now := genTime(r, []*time.Location{time.UTC, pyfmt.Naive, time.FixedZone("", -7200)}[r.IntN(3)])
		passthrough := r.IntN(2) == 0
		cfg := DefaultConfig()
		cfg.DecayFunction, cfg.LinearWindowDays, cfg.HalflifeDays = genDecay(r)
		args := decayArgs(map[string]any{"results": js, "now": oracletest.DateTime(now), "passthrough": passthrough},
			cfg.DecayFunction, cfg.LinearWindowDays, cfg.HalflifeDays)
		if r.IntN(3) == 0 {
			cfg.RecencyAlpha, cfg.TemporalAlpha, cfg.ProofCountAlpha = genUnit(r), genUnit(r), genUnit(r)
			args["recency_alpha"] = oracletest.Bits(cfg.RecencyAlpha)
			args["temporal_alpha"] = oracletest.Bits(cfg.TemporalAlpha)
			args["proof_count_alpha"] = oracletest.Bits(cfg.ProofCountAlpha)
		}
		cases = append(cases, oracletest.Case{Fn: "recall.apply_combined_scoring", Args: args, Want: func() any {
			srs := build()
			ApplyCombinedScoring(srs, now, passthrough, cfg)
			return scoredJSON(srs)
		}})

		js2, build2 := genScored(r, r.IntN(6))
		boosts := genBoosts(r)
		pairs := make([]any, len(boosts))
		for i, b := range boosts {
			pairs[i] = []any{b.Strategy, b.Level}
		}
		pt := r.IntN(3) == 0
		cases = append(cases, oracletest.Case{Fn: "recall.apply_post_rerank_boost",
			Args: map[string]any{"results": js2, "boosts": pairs, "passthrough": pt}, Want: func() any {
				srs := build2()
				token, ok := ApplyPostRerankBoost(srs, boosts, pt)
				weights := make([]any, len(srs))
				for i, sr := range srs {
					weights[i] = oracletest.Bits(sr.Weight)
				}
				var tok any
				if ok {
					tok = token
				}
				return map[string]any{"token": tok, "weights": weights}
			}})
	}
	run(t, cases)
}

func TestOracleRerankScores(t *testing.T) {
	n := oracletest.Cases(t)
	r := oracletest.Rand(t)
	cases := make([]oracletest.Case, n)
	for i := range cases {
		size := r.IntN(7)
		count := size
		if r.IntN(6) == 0 {
			count = max(0, size+r.IntN(3)-1)
		}
		timeout := r.IntN(4) == 0
		prunes := r.IntN(4) == 0
		scores := make([]*float64, count)
		args := make([]any, count)
		inUnit := r.IntN(2) == 0
		for j := range count {
			if timeout && r.IntN(2) == 0 {
				continue
			}
			x := genFloat(r)
			if inUnit {
				x = genUnit(r)
			}
			scores[j], args[j] = &x, oracletest.Bits(x)
		}
		cases[i] = oracletest.Case{Fn: "recall.rerank_scores",
			Args: map[string]any{"scores": args, "n": size, "timeout": timeout, "prunes": prunes}, Want: func() any {
				cands := make([]*recall.MergedCandidate, size)
				for j := range cands {
					cands[j] = &recall.MergedCandidate{Retrieval: &recall.RetrievalResult{ID: strconv.Itoa(j)}, RRFScore: 1 / float64(j+1)}
				}
				out := []any{}
				for _, sr := range ScoreReranked(cands, scores, prunes) {
					out = append(out, map[string]any{"id": sr.ID(), "raw": oracletest.Bits(sr.CrossEncoderScore),
						"norm": oracletest.Bits(sr.CrossEncoderScoreNormalized), "weight": oracletest.Bits(sr.Weight)})
				}
				return out
			}}
	}
	run(t, cases)
}

func TestOracleScoringNow(t *testing.T) {
	n := oracletest.Cases(t)
	r := oracletest.Rand(t)
	cases := make([]oracletest.Case, n)
	for i := range cases {
		utcnow := genTime(r, time.UTC)
		var q *time.Time
		args := map[string]any{"utcnow": oracletest.DateTime(utcnow), "question_date": nil}
		if r.IntN(4) > 0 {
			zs := []*time.Location{time.UTC, pyfmt.Naive, time.FixedZone("", 8*3600), time.FixedZone("", -(9*3600 + 30*60))}
			x := genTime(r, zs[r.IntN(len(zs))])
			q = &x
			args["question_date"] = oracletest.DateTime(x)
		}
		cases[i] = oracletest.Case{Fn: "recall.recall_scoring_now", Args: args, Want: func() any {
			got, err := ScoringNow(q, clock.NewFixed(utcnow))
			if err != nil {
				return oracletest.Raised{Class: "OverflowError"}
			}
			return map[string]any{"y": got.Year(), "mo": int(got.Month()), "d": got.Day(), "h": got.Hour(),
				"mi": got.Minute(), "s": got.Second(), "us": got.Nanosecond() / 1000, "utcoffset_s": 0.0,
				"tzname": "UTC", "iso": pyfmt.Isoformat(got)}
		}}
	}
	run(t, cases)
}
