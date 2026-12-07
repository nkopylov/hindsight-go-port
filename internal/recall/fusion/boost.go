package fusion

import (
	"cmp"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

// BoostWeights are one priority level's magnitudes: RankDivisor divides an arm's rank before its
// 1/(k+rank) term (stage 1); Additive is the stage-2 bump at rank 1.
type BoostWeights struct {
	RankDivisor float64
	Additive    float64
}

// StrategyNames are the arms a boost may name, in the order the configuration lists them.
var StrategyNames = []string{"semantic", "bm25", "graph", "temporal"}

// BoostLevelNames are the priority levels in the order the configuration lists them.
var BoostLevelNames = []string{"low", "medium", "high"}

const defaultBoostLevel = "medium"

// LevelWeights returns a level's weights; levels come from ParseStrategyBoosts, so an unknown one
// is a programming error.
func LevelWeights(level string) BoostWeights {
	switch level {
	case "low":
		return BoostWeights{2.0, 0.05}
	case "medium":
		return BoostWeights{4.0, 0.2}
	case "high":
		return BoostWeights{8.0, 0.5}
	}
	panic(fmt.Sprintf("fusion: unknown boost level %q", level))
}

// Boost is one "strategy:level" entry.
type Boost struct {
	Strategy string
	Level    string
}

// Boosts is the strategy -> level map in insertion order; sums over it run in that order.
type Boosts []Boost

func (b *Boosts) set(strategy, level string) {
	for i := range *b {
		if (*b)[i].Strategy == strategy {
			(*b)[i].Level = level
			return
		}
	}
	*b = append(*b, Boost{strategy, level})
}

// ParseStrategyBoosts reads HINDSIGHT_API_RECALL_STRATEGY_BOOSTS: comma-separated "strategy[:level]"
// entries, case-insensitive, level medium when missing; unknown strategies or levels are skipped
// with a warning.
func ParseStrategyBoosts(raw string) Boosts {
	if raw == "" || pyfmt.Strip(raw) == "" {
		return Boosts{}
	}
	boosts := Boosts{}
	for _, entry := range strings.Split(raw, ",") {
		entry = pyfmt.Strip(entry)
		if entry == "" {
			continue
		}
		name, level, _ := strings.Cut(entry, ":")
		name = pyfmt.Lower(pyfmt.Strip(name))
		level = pyfmt.Lower(pyfmt.Strip(level))
		if level == "" {
			level = defaultBoostLevel
		}
		if !slices.Contains(StrategyNames, name) {
			slog.Warn(fmt.Sprintf("Ignoring unknown recall strategy %s in boost (valid: %s)",
				reprStr(name), strings.Join(StrategyNames, ", ")))
			continue
		}
		if !slices.Contains(BoostLevelNames, level) {
			slog.Warn(fmt.Sprintf("Ignoring unknown recall boost level %s for %s (valid: %s)",
				reprStr(level), reprStr(name), strings.Join(BoostLevelNames, ", ")))
			continue
		}
		boosts.set(name, level)
	}
	return boosts
}

func reprStr(s string) string {
	r, err := pyfmt.Repr(s)
	if err != nil {
		return s
	}
	return r
}

// BoostedRRFScore is c's RRF score with each boosted arm's 1/(k+rank) term replaced by
// 1/(k+rank/divisor).
func BoostedRRFScore(c *recall.MergedCandidate, boosts Boosts, k int) float64 {
	if len(boosts) == 0 {
		return c.RRFScore
	}
	delta := 0.0
	for _, b := range boosts {
		rank, ok := c.SourceRanks.Get(b.Strategy + "_rank")
		if !ok {
			continue
		}
		div := LevelWeights(b.Level).RankDivisor
		delta += 1.0/(float64(k)+float64(rank)/div) - 1.0/float64(k+rank)
	}
	return c.RRFScore + delta
}

// AdditiveStrategyBoost is the stage-2 bump: per boosted arm that surfaced the candidate,
// additive*divisor/(divisor+rank-1), or the flat additive for the temporal arm.
func AdditiveStrategyBoost(ranks recall.SourceRanks, boosts Boosts) float64 {
	if len(boosts) == 0 {
		return 0.0
	}
	total := 0.0
	for _, b := range boosts {
		rank, ok := ranks.Get(b.Strategy + "_rank")
		if !ok {
			continue
		}
		w := LevelWeights(b.Level)
		if b.Strategy == "temporal" {
			total += w.Additive
		} else {
			total += float64(w.Additive*w.RankDivisor) / (w.RankDivisor + float64(rank) - 1)
		}
	}
	return total
}

// TrimmedCandidates is who survived the pre-rerank cap and how many were dropped.
type TrimmedCandidates struct {
	Kept    []*recall.MergedCandidate
	Dropped int
}

// TrimMergedCandidates returns candidates untouched when they fit maxCandidates; otherwise it
// stable-sorts them in place by BoostedRRFScore, descending, and keeps the head.
func TrimMergedCandidates(candidates []*recall.MergedCandidate, maxCandidates int, boosts Boosts) TrimmedCandidates {
	if len(candidates) <= maxCandidates {
		return TrimmedCandidates{Kept: candidates}
	}
	type keyed struct {
		c   *recall.MergedCandidate
		key float64
	}
	ks := make([]keyed, len(candidates))
	for i, c := range candidates {
		ks[i] = keyed{c, BoostedRRFScore(c, boosts, DefaultK)}
	}
	slices.SortStableFunc(ks, func(a, b keyed) int { return cmp.Compare(b.key, a.key) })
	for i, kc := range ks {
		candidates[i] = kc.c
	}
	return TrimmedCandidates{Kept: candidates[:pyStop(maxCandidates, len(candidates))], Dropped: len(candidates) - maxCandidates}
}

// pyStop is the stop index of the slice [:stop] on a sequence of length n.
func pyStop(stop, n int) int {
	if stop < 0 {
		return max(n+stop, 0)
	}
	return min(stop, n)
}
