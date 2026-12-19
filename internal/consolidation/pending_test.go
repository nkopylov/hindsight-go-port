package consolidation

import "testing"

// After test_capped_pending_count_is_logged_as_a_floor: at the count cap the count is a floor.
func TestFmtPendingMarksTheCap(t *testing.T) {
	for n, want := range map[int]string{0: "0", countLimit - 1: "99999", countLimit: "100000+"} {
		if got := fmtPending(n); got != want {
			t.Errorf("fmtPending(%d) = %q, want %q", n, got, want)
		}
	}
}
