package tasks

import "testing"

// test_consolidation_retry_dedup_by_bank.py::test_backoff_helper_schedule
func TestConsolidationRetryBackoffSchedule(t *testing.T) {
	for n, want := range map[int]int{0: 5, 1: 10, 2: 20, 3: 40, 4: 80, 5: 160, 6: 320, 7: 640, 8: 1280,
		9: consolidationBackoffMax, 50: consolidationBackoffMax, 1000: consolidationBackoffMax} {
		if got := ConsolidationRetryBackoff(n); got != want {
			t.Errorf("ConsolidationRetryBackoff(%d) = %d, want %d", n, got, want)
		}
	}
	if consolidationBackoffMax != 1800 {
		t.Fatalf("cap %d", consolidationBackoffMax)
	}
}
