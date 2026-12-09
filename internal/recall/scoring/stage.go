package scoring

import (
	"cmp"
	"math"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/fusion"
)

// RankScoreProviders are the rerankers whose scores are rank positions, not relevance.
var RankScoreProviders = []string{"typesafe", "decision_model"}

// Stage2Passthrough reports whether stage 2 must not add to the post-rerank weight: an explicit
// "rrf" reranking, or a served provider named "rrf".
func Stage2Passthrough(reranking, servedProvider string) bool {
	return reranking == "rrf" || servedProvider == "rrf"
}

// ApplyPostRerankBoost adds each result's additive strategy bump to its weight in place unless
// passthrough, and returns the "stage2=..." log token; ok is false when boosts is empty.
func ApplyPostRerankBoost(results []*recall.ScoredResult, boosts fusion.Boosts, passthrough bool) (token string, ok bool) {
	if len(boosts) == 0 {
		return "", false
	}
	if passthrough {
		return "stage2=skipped_passthrough", true
	}
	for _, sr := range results {
		sr.Weight += fusion.AdditiveStrategyBoost(sr.Candidate.SourceRanks, boosts)
	}
	return "stage2=rank_decay", true
}

// SortByWeight stable-sorts results by weight, highest first.
func SortByWeight(results []*recall.ScoredResult) {
	slices.SortStableFunc(results, func(a, b *recall.ScoredResult) int { return cmp.Compare(b.Weight, a.Weight) })
}

// FilterMinScores applies the post-query floors (inclusive, AND-ed; nil is off). A reranker floor is
// dropped when the served provider scores by rank; rerankerIgnored reports that. With a floor set
// and results present the survivors come back in a new slice, otherwise results itself.
func FilterMinScores(results []*recall.ScoredResult, minReranker, minFinal *float64, servedProvider string) (kept []*recall.ScoredResult, rerankerIgnored bool) {
	if minReranker != nil && slices.Contains(RankScoreProviders, servedProvider) {
		minReranker, rerankerIgnored = nil, true
	}
	if (minReranker == nil && minFinal == nil) || len(results) == 0 {
		return results, rerankerIgnored
	}
	kept = []*recall.ScoredResult{}
	for _, sr := range results {
		if (minReranker == nil || sr.CrossEncoderScoreNormalized >= *minReranker) && (minFinal == nil || sr.Weight >= *minFinal) {
			kept = append(kept, sr)
		}
	}
	return kept, rerankerIgnored
}

// ScoreReranked turns a cross-encoder's scores for candidates (in RRF order) into scored results.
// A nil score is one the model never produced (it ran out of time): it counts as 0.0 when choosing
// the normalization and its result scores 0.0. Scores all in [0, 1] are kept, otherwise each goes
// through a sigmoid; NaN becomes 0.0. Scored results are stable-sorted by weight, the unscored ones
// follow in RRF order, and with prunes every result whose weight is not above 0 is dropped.
// Candidates beyond len(scores) are dropped, as zip does.
func ScoreReranked(candidates []*recall.MergedCandidate, scores []*float64, prunes bool) []*recall.ScoredResult {
	if len(candidates) == 0 {
		return []*recall.ScoredResult{}
	}
	vals := make([]float64, len(scores))
	for i, s := range scores {
		if s != nil {
			vals[i] = *s
		}
	}
	norm := vals
	if len(vals) == 0 || !(pySliceMin(vals) >= 0.0 && pySliceMax(vals) <= 1.0) {
		norm = make([]float64, len(vals))
		for i, x := range vals {
			norm[i] = 1 / (1 + crExp(-x))
		}
	}
	scored, unscored := []*recall.ScoredResult{}, []*recall.ScoredResult{}
	for i := range min(len(candidates), len(vals)) {
		raw, nv := vals[i], norm[i]
		if math.IsNaN(raw) {
			raw = 0.0
		}
		if math.IsNaN(nv) {
			nv = 0.0
		}
		sr := recall.NewScoredResult(candidates[i])
		if scores[i] == nil {
			raw, nv = 0.0, 0.0
		}
		sr.CrossEncoderScore, sr.CrossEncoderScoreNormalized, sr.Weight = raw, nv, nv
		if scores[i] == nil {
			unscored = append(unscored, sr)
		} else {
			scored = append(scored, sr)
		}
	}
	SortByWeight(scored)
	out := append(scored, unscored...)
	if !prunes {
		return out
	}
	kept := []*recall.ScoredResult{}
	for _, sr := range out {
		if sr.Weight > 0.0 {
			kept = append(kept, sr)
		}
	}
	return kept
}

func pySliceMin(xs []float64) float64 {
	m := xs[0]
	for _, x := range xs[1:] {
		if x < m {
			m = x
		}
	}
	return m
}

func pySliceMax(xs []float64) float64 {
	m := xs[0]
	for _, x := range xs[1:] {
		if x > m {
			m = x
		}
	}
	return m
}
