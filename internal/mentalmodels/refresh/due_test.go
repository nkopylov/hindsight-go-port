package refresh

import (
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

func TestRefreshDueAt(t *testing.T) {
	last := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		last     time.Time
		interval int64
		want     string
	}{
		{last, 10_000_000_000, "2343-10-21T17:46:40+00:00"},
		{last, 200_000_000_000, "8364-08-30T19:33:20+00:00"},
		{last, 300_000_000_000, "OverflowError: date value out of range"},
		{last, 86_399_999_999_999, "OverflowError: date value out of range"},
		{last, 86_400_000_000_000, "OverflowError: days=1000000000; must have magnitude <= 999999999"},
		{last, 185_542_587_187_199, "OverflowError: days=2147483647; must have magnitude <= 999999999"},
		{last, 185_542_587_187_200, "OverflowError: Python int too large to convert to C int"},
		{time.Date(9999, 12, 31, 23, 59, 58, 999999000, time.UTC), 1, "9999-12-31T23:59:59.999999+00:00"},
		{time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC), 1, "OverflowError: date value out of range"},
	} {
		due, err := refreshDueAt(tc.last, tc.interval)
		got := ""
		if err != nil {
			got = typeAndMessage(err)
		} else {
			got = pyfmt.Isoformat(due)
		}
		if got != tc.want {
			t.Errorf("refreshDueAt(%s, %d) = %q, want %q", tc.last, tc.interval, got, tc.want)
		}
	}
}
