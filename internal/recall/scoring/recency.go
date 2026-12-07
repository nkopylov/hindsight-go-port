// Package scoring is recall's post-rerank arithmetic: recency decay, combined scoring, the stage-2
// strategy bump, the min_scores floors, reranker score normalization and the scoring clock.
package scoring

import (
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

const (
	DecayLinear      = "linear"
	DecayExponential = "exponential"
	DecayNone        = "none"

	DefaultLinearWindowDays = 365.0
	DefaultHalflifeDays     = 90.0

	calendarPeriodToleranceSeconds = 86400.0
)

// pyMin and pyMax are Python's two-argument min and max: the first argument wins unless the
// second compares strictly smaller (larger), so a NaN never replaces the first argument.
func pyMin(a, b float64) float64 {
	if b < a {
		return b
	}
	return a
}

func pyMax(a, b float64) float64 {
	if b > a {
		return b
	}
	return a
}

// ComputeRecencyDecay maps an age in days to a freshness signal in [0, 1], 0.5 neutral.
// An unknown function decays linearly.
func ComputeRecencyDecay(daysAgo float64, function string, linearWindowDays, halflifeDays float64) float64 {
	switch function {
	case DecayNone:
		return 0.5
	case DecayExponential:
		if halflifeDays <= 0 {
			return 0.5
		}
		if daysAgo <= 0 {
			return 1.0
		}
		return crPowHalf(daysAgo / halflifeDays)
	}
	window := DefaultLinearWindowDays
	if linearWindowDays > 0 {
		window = linearWindowDays
	}
	return pyMax(0.1, pyMin(1.0, 1.0-daysAgo/window))
}

func daysIn(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func isLeap(y int) bool { return y%4 == 0 && (y%100 != 0 || y%400 == 0) }

// SpansCalendarPeriod reports whether [start, end] is exactly one calendar month or year of
// start's wall date, short by at most a day: a coarse date rather than a genuine interval.
func SpansCalendarPeriod(start, end time.Time) bool {
	span := pyfmt.TotalSeconds(pyfmt.MicrosBetween(end, start))
	if span <= 0 {
		return false
	}
	month := float64(daysIn(start.Year(), start.Month())) * 86400.0
	yearDays := 365.0
	if isLeap(start.Year()) {
		yearDays = 366.0
	}
	for _, period := range []float64{month, yearDays * 86400.0} {
		if period-calendarPeriodToleranceSeconds <= span && span <= period {
			return true
		}
	}
	return false
}

func daysBetween(now, t time.Time) float64 {
	return pyfmt.TotalSeconds(pyfmt.MicrosBetween(now, t)) / 86400
}

// RecencyForUnit is the freshness signal of one memory unit: a coarse date is aged from the end of
// its period and capped at neutral; otherwise the first of occurred_start, mentioned_at,
// occurred_end is aged; no date is neutral. Naive values (pyfmt.Naive) read as UTC.
func RecencyForUnit(occurredStart, occurredEnd, mentionedAt *time.Time, now time.Time, function string,
	linearWindowDays, halflifeDays float64) float64 {
	if occurredStart != nil && occurredEnd != nil {
		if SpansCalendarPeriod(*occurredStart, *occurredEnd) {
			return pyMin(0.5, ComputeRecencyDecay(daysBetween(now, *occurredEnd), function, linearWindowDays, halflifeDays))
		}
	}
	effective := occurredStart
	if effective == nil {
		effective = mentionedAt
	}
	if effective == nil {
		effective = occurredEnd
	}
	if effective == nil {
		return 0.5
	}
	return ComputeRecencyDecay(daysBetween(now, *effective), function, linearWindowDays, halflifeDays)
}
