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
	raw, err := os.ReadFile("../../testdata/sql/phase4/" + name + ".sql")
	if err != nil {
		t.Fatal(err)
	}
	var body []string
	n := 0
	for _, line := range strings.Split(string(raw), "\n") {
		switch {
		case strings.HasPrefix(line, "-- statement "):
			n++
		case n == 1:
			body = append(body, line)
		}
	}
	if n != 1 {
		t.Fatalf("%s: %d statements", name, n)
	}
	return strings.Join(body, "\n")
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
