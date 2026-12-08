package scoring

import (
	"cmp"
	"slices"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

const (
	DefaultRecencyAlpha    = 0.2
	DefaultTemporalAlpha   = 0.2
	DefaultProofCountAlpha = 0.1
)

// Config holds apply_combined_scoring's alphas and recency decay settings.
type Config struct {
	RecencyAlpha     float64
	TemporalAlpha    float64
	ProofCountAlpha  float64
	DecayFunction    string
	LinearWindowDays float64
	HalflifeDays     float64
}

// DefaultConfig is the configuration apply_combined_scoring uses when the caller passes nothing.
func DefaultConfig() Config {
	return Config{
		RecencyAlpha:     DefaultRecencyAlpha,
		TemporalAlpha:    DefaultTemporalAlpha,
		ProofCountAlpha:  DefaultProofCountAlpha,
		DecayFunction:    DecayLinear,
		LinearWindowDays: DefaultLinearWindowDays,
		HalflifeDays:     DefaultHalflifeDays,
	}
}

// ApplyCombinedScoring sets each result's recency, temporal, proof_norm, rrf_normalized,
// recency_boost, combined score and weight in place. With passthrough, the normalized cross-encoder
// score is first reseeded from RRF rank: 1 - 0.9*rank/max(1, n-1). A naive now reads as UTC.
func ApplyCombinedScoring(results []*recall.ScoredResult, now time.Time, passthrough bool, cfg Config) {
	if passthrough && len(results) > 0 {
		byRRF := slices.Clone(results)
		slices.SortStableFunc(byRRF, func(a, b *recall.ScoredResult) int {
			return cmp.Compare(b.Candidate.RRFScore, a.Candidate.RRFScore)
		})
		denom := float64(max(1, len(results)-1))
		for rank, sr := range byRRF {
			sr.CrossEncoderScoreNormalized = 1.0 - float64(0.9*float64(rank))/denom
		}
	}
	for _, sr := range results {
		r := sr.Candidate.Retrieval
		sr.Recency = RecencyForUnit(r.OccurredStart, r.OccurredEnd, r.MentionedAt, now, cfg.DecayFunction,
			cfg.LinearWindowDays, cfg.HalflifeDays)
		sr.Temporal = 0.5
		if r.TemporalProximity != nil {
			sr.Temporal = *r.TemporalProximity
		}
		proofNorm := 0.5
		if r.ProofCount != nil && *r.ProofCount >= 1 {
			proofNorm = pyMin(1.0, pyMax(0.0, 0.5+crLog(float64(*r.ProofCount))/10.0))
		}
		sr.ProofNorm = proofNorm
		sr.RRFNormalized = 0.0

		recencyBoost := 1.0 + float64(cfg.RecencyAlpha*(sr.Recency-0.5))
		sr.RecencyBoost = recencyBoost
		temporalBoost := 1.0 + float64(cfg.TemporalAlpha*(sr.Temporal-0.5))
		proofBoost := 1.0 + float64(cfg.ProofCountAlpha*(proofNorm-0.5))
		sr.CombinedScore = float64(float64(sr.CrossEncoderScoreNormalized*recencyBoost)*temporalBoost) * proofBoost
		sr.Weight = sr.CombinedScore
	}
}

// ScoringNow is the reference time of recall's scoring boosts: the question date in UTC (a naive
// one read as UTC), else the clock's current time in UTC at microsecond precision. A question date
// whose UTC year leaves 1..9999 is an OverflowError.
func ScoringNow(questionDate *time.Time, c clock.Clock) (time.Time, error) {
	if questionDate == nil {
		return c.Now().UTC().Truncate(time.Microsecond), nil
	}
	u := questionDate.UTC()
	if y := u.Year(); y < 1 || y > 9999 {
		return time.Time{}, &pyval.Exception{Class: "OverflowError", Msg: "date value out of range"}
	}
	return u, nil
}
