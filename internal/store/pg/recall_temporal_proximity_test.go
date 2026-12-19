package pg

import (
	"math"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

// Ports of tests/test_temporal_window_proximity.py (3685ffa08, e1f043f10).
func TestWindowProximityInsideIsOneOutsideDecaysFromNearestEdge(t *testing.T) {
	us := func(t time.Time) int64 { return t.UnixMicro() }
	weekStart := time.Date(2025, 6, 16, 0, 0, 0, 0, time.UTC)
	weekEnd := weekStart.AddDate(0, 0, 7)
	day := 24 * time.Hour
	for _, c := range []struct {
		when, start, end time.Time
		want             float64
	}{
		{weekStart, weekStart, weekEnd, 1},
		{weekStart.Add(3*day + 12*time.Hour), weekStart, weekEnd, 1},
		{weekEnd.Add(day * 7 / 4), weekStart, weekEnd, 0.5},
		{weekStart.Add(-day * 7 / 4), weekStart, weekEnd, 0.5},
		{weekEnd.Add(30 * day), weekStart, weekEnd, 0},
		{weekStart, weekStart, weekStart, 1},
		{weekEnd, weekStart, weekStart, 0},
	} {
		if got := windowProximity(us(c.when), us(c.start), us(c.end)); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("when %v window %v..%v: %v, want %v", c.when, c.start, c.end, got, c.want)
		}
	}
}

func TestRowProximityRangeOverlappingTheAskedDayIsOnTime(t *testing.T) {
	dayStart := time.Date(2025, 6, 22, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.AddDate(0, 0, 1).Add(-time.Microsecond)
	june1, june30, july10 := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2025, 6, 30, 0, 0, 0, 0, time.UTC), time.Date(2025, 7, 10, 0, 0, 0, 0, time.UTC)
	p := func(t time.Time) *time.Time { return &t }
	score := func(start, end, mentioned *time.Time) (float64, bool) {
		return rowProximity(&recall.RetrievalResult{OccurredStart: start, OccurredEnd: end, MentionedAt: mentioned}, dayStart.UnixMicro(), dayEnd.UnixMicro())
	}
	for i, c := range []struct {
		start, end, mentioned *time.Time
		want                  float64
	}{
		{p(june1), p(june30), nil, 1},
		{p(dayStart.AddDate(0, 0, -2)), p(dayStart.Add(12 * time.Hour)), nil, 1},
		{p(dayStart.Add(9 * time.Hour)), p(july10), nil, 1},
		{p(june1), p(dayStart.Add(-6 * time.Hour)), nil, 0.5},
		{p(dayEnd.Add(6 * time.Hour)), p(july10), nil, 0.5},
		{p(dayStart), nil, nil, 1},
		{nil, nil, p(june1), 0},
	} {
		if got, ok := score(c.start, c.end, c.mentioned); !ok || math.Abs(got-c.want) > 1e-6 {
			t.Errorf("case %d: %v %v, want %v", i, got, ok, c.want)
		}
	}
	if _, ok := score(nil, nil, nil); ok {
		t.Error("no date: got a proximity")
	}
}
