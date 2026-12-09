package queue

import "testing"

// TestGoldenSQLTerminal compares the first statement of each terminal write and the operations
// table probe with its golden; the parent rollup that follows is compared by the integration test.
func TestGoldenSQLTerminal(t *testing.T) {
	for _, c := range []struct {
		name, got string
	}{
		{"mark_completed_parent_completed", MarkCompletedSQL("async_operations")},
		{"mark_completed_parent_cancelled", MarkCompletedSQL("async_operations")},
		{"mark_failed_parent_failed", MarkFailedSQL("async_operations")},
		{"schedule_retry", ScheduleRetrySQL("async_operations")},
		{"defer_operation", DeferSQL("async_operations")},
		{"operations_table_dropped", OperationsTableProbeSQL(`"tenant_a".async_operations`)},
	} {
		want := loadGolden(t, c.name)
		if g, w := collapse(c.got), collapse(want[0].SQL); g != w {
			t.Errorf("%s\n go     %s\n golden %s", c.name, g, w)
		}
	}
}
