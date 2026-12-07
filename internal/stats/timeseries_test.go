package stats

import (
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

func TestBucketTimes(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 59, 59, 999999000, time.UTC)
	for _, c := range []struct {
		period      string
		first, last string
	}{
		{"1h", "2026-03-01T09:00:00+00:00", "2026-03-01T09:59:00+00:00"},
		{"12h", "2026-02-28T22:00:00+00:00", "2026-03-01T09:00:00+00:00"},
		{"1d", "2026-02-28T10:00:00+00:00", "2026-03-01T09:00:00+00:00"},
		{"7d", "2026-02-23T00:00:00+00:00", "2026-03-01T00:00:00+00:00"},
		{"30d", "2026-01-31T00:00:00+00:00", "2026-03-01T00:00:00+00:00"},
		{"90d", "2025-12-02T00:00:00+00:00", "2026-03-01T00:00:00+00:00"},
	} {
		p := Periods[c.period]
		got := BucketTimes(p, now)
		if len(got) != p.Count {
			t.Fatalf("%s: %d buckets, want %d", c.period, len(got), p.Count)
		}
		if f, l := pyfmt.Isoformat(got[0]), pyfmt.Isoformat(got[len(got)-1]); f != c.first || l != c.last {
			t.Errorf("%s: %s … %s, want %s … %s", c.period, f, l, c.first, c.last)
		}
	}
}
