package scoring

import (
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

func genResults(t *rapid.T) []*recall.ScoredResult {
	n := rapid.IntRange(0, 12).Draw(t, "n")
	out := make([]*recall.ScoredResult, n)
	for i := range out {
		ret := &recall.RetrievalResult{ID: string(rune('a' + i))}
		if rapid.Bool().Draw(t, "dated") {
			d := time.Duration(rapid.Int64Range(-int64(5000*24*time.Hour), int64(5000*24*time.Hour)).Draw(t, "age"))
			s := nowTest.Add(d)
			ret.OccurredStart = &s
			if rapid.Bool().Draw(t, "period") {
				e := s.AddDate(0, rapid.IntRange(0, 13).Draw(t, "months"), rapid.IntRange(-2, 2).Draw(t, "days"))
				ret.OccurredEnd = &e
			}
		}
		if rapid.Bool().Draw(t, "temporal") {
			p := rapid.Float64Range(0, 1).Draw(t, "proximity")
			ret.TemporalProximity = &p
		}
		if rapid.Bool().Draw(t, "proof") {
			pc := rapid.Int64Range(-5, 1<<40).Draw(t, "proof_count")
			ret.ProofCount = &pc
		}
		sr := recall.NewScoredResult(&recall.MergedCandidate{Retrieval: ret,
			RRFScore: rapid.SampledFrom([]float64{1.0 / 61, 1.0 / 62, 1.0 / 63, 0.5, 0}).Draw(t, "rrf")})
		sr.CrossEncoderScoreNormalized = rapid.Float64Range(1e-6, 1).Draw(t, "ce")
		out[i] = sr
	}
	return out
}

func TestPropCombinedWithinBoostBounds(t *testing.T) {
	lo := (1 - DefaultRecencyAlpha/2) * (1 - DefaultTemporalAlpha/2) * (1 - DefaultProofCountAlpha/2)
	hi := (1 + DefaultRecencyAlpha/2) * (1 + DefaultTemporalAlpha/2) * (1 + DefaultProofCountAlpha/2)
	rapid.Check(t, func(t *rapid.T) {
		srs := genResults(t)
		cfg := DefaultConfig()
		cfg.DecayFunction = rapid.SampledFrom([]string{DecayLinear, DecayExponential, DecayNone}).Draw(t, "fn")
		ApplyCombinedScoring(srs, nowTest, false, cfg)
		for _, sr := range srs {
			if r := sr.CombinedScore / sr.CrossEncoderScoreNormalized; r < lo-1e-12 || r > hi+1e-12 {
				t.Fatalf("combined/ce = %v outside [%v, %v]", r, lo, hi)
			}
		}
	})
}

func TestPropPassthroughSeedMonotone(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		srs := genResults(t)
		ApplyCombinedScoring(srs, nowTest, true, DefaultConfig())
		for _, a := range srs {
			if s := a.CrossEncoderScoreNormalized; s < 0.1-1e-15 || s > 1 {
				t.Fatalf("seed %v outside [0.1, 1]", s)
			}
			for _, b := range srs {
				if a.Candidate.RRFScore > b.Candidate.RRFScore && !(a.CrossEncoderScoreNormalized > b.CrossEncoderScoreNormalized) {
					t.Fatalf("rrf %v > %v but seed %v <= %v", a.Candidate.RRFScore, b.Candidate.RRFScore,
						a.CrossEncoderScoreNormalized, b.CrossEncoderScoreNormalized)
				}
			}
		}
	})
}
