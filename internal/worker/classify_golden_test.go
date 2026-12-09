package worker

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/queue"
)

var classifySpaces = regexp.MustCompile(`\s+`)

func classifyCollapse(s string) string {
	return strings.TrimSpace(classifySpaces.ReplaceAllString(strings.ReplaceAll(s, `"public".`, "public."), " "))
}

// classifyGolden is the SQL of the single statement of a phase-4 golden file.
func classifyGolden(t *testing.T, name string) string {
	t.Helper()
	stmts := classifyGoldenAll(t, name)
	if len(stmts) != 1 {
		t.Fatalf("%s: %d statements", name, len(stmts))
	}
	return stmts[0]
}

// classifyGoldenAll is the SQL of every statement of a phase-4 golden file, in order.
func classifyGoldenAll(t *testing.T, name string) []string {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/sql/phase4/" + name + ".sql")
	if err != nil {
		t.Fatal(err)
	}
	var stmts [][]string
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "-- statement "):
			stmts = append(stmts, nil)
		case len(stmts) > 0:
			stmts[len(stmts)-1] = append(stmts[len(stmts)-1], line)
		}
	}
	out := make([]string, len(stmts))
	for i, body := range stmts {
		out[i] = strings.Join(body, "\n")
	}
	return out
}

func TestGoldenSQLClassify(t *testing.T) {
	for _, c := range []struct{ name, got string }{
		{"find_other_pending_consolidation", otherPendingConsolidationSQL("public.async_operations")},
		{"mark_operation_superseded", supersededSQL("public.async_operations")},
		{"defer_count", queue.DeferCountSQL("async_operations", AppendConflictDefersKey)},
	} {
		if g, w := classifyCollapse(c.got), classifyCollapse(classifyGolden(t, c.name)); g != w {
			t.Errorf("%s\n go     %s\n golden %s", c.name, g, w)
		}
	}
}

func TestGoldenSQLRefreshFailure(t *testing.T) {
	want := classifyGoldenAll(t, "record_mental_model_refresh_failure")
	got := []string{refreshFailedStampSQL("public.mental_models"), mmHistoryInsertSQL("public.mental_model_history"),
		mmHistoryTrimFailuresSQL("public.mental_model_history")}
	if len(want) != len(got) {
		t.Fatalf("%d golden statements, want %d", len(want), len(got))
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("statement %d\n go     %q\n golden %q", i+1, got[i], want[i])
		}
	}
}
