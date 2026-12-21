package maintenance

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
)

var statementHeader = regexp.MustCompile(`^-- statement \d+ \w+ .*$`)

// goldenStatements are the SQL texts of testdata/sql/phase4/<name>.sql in order.
func goldenStatements(t *testing.T, name string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "sql", "phase4", name+".sql"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	var body []string
	started := false
	for _, line := range strings.Split(string(raw), "\n") {
		if statementHeader.MatchString(line) {
			if started {
				out = append(out, strings.Join(body, "\n"))
			}
			started, body = true, nil
			continue
		}
		if started {
			body = append(body, line)
		}
	}
	if started {
		out = append(out, strings.Join(body, "\n"))
	}
	return out
}

var spaces = regexp.MustCompile(`\s+`)

func collapse(s string) string { return strings.TrimSpace(spaces.ReplaceAllString(s, " ")) }

func TestGoldenSQLMaintenance(t *testing.T) {
	names := fq.Names{Configured: "public"}
	table := fq.TableExplicit("async_operations", "public")
	moments, turns := fq.Quote("public")+".session_moments", fq.Quote("public")+".session_turns"
	own, _ := bankFilter{only: []string{"bank-a"}}.sql()
	others, _ := bankFilter{exclude: []string{"bank-a"}}.sql()
	cases := []struct {
		golden string
		index  int
		got    string
	}{
		{"retention_audit_log", 0, retentionDiscoverySQL(names)},
		{"retention_audit_log", 1, retentionChunkSQL(fq.Quote("public")+".audit_log", "started_at", "")},
		{"retention_llm_requests", 0, retentionDiscoverySQL(names)},
		{"retention_llm_requests", 1, retentionChunkSQL(fq.Quote("public")+".llm_requests", "started_at", "")},
		{"retention_session_moments", 0, retentionDiscoverySQL(names)},
		{"retention_session_moments", 1, bankSessionRetentionSQL("public")},
		{"retention_session_moments", 2, retentionChunkSQL(moments, "at", others)},
		{"retention_session_moments", 3, retentionChunkSQL(moments, "at", own)},
		{"retention_session_turns", 0, retentionDiscoverySQL(names)},
		{"retention_session_turns", 1, bankSessionRetentionSQL("public")},
		{"retention_session_turns", 2, retentionChunkSQL(turns, "created_at", others)},
		{"retention_session_turns", 3, retentionChunkSQL(turns, "created_at", own)},
		{"retention_session_turns_server_window", 2, retentionChunkSQL(turns, "created_at", "")},
		{"consolidation_reconcile_discovery", 0, reconcileDiscoverySQL(names)},
		{"operation_cleanup", 0, operationCleanupDiscoverySQL(names)},
		{"operation_cleanup", 1, exportArchivesSQL(table)},
		{"scheduled_mm_refresh_discovery", 0, scheduledRefreshDiscoverySQL(names)},
		{"scheduled_mm_refresh_discovery", 1, staleRowSQL("public.mental_models")},
	}
	for _, c := range cases {
		want := goldenStatements(t, c.golden)
		if c.index >= len(want) {
			t.Fatalf("%s has %d statements", c.golden, len(want))
		}
		if g, w := collapse(c.got), collapse(want[c.index]); g != w {
			t.Errorf("%s statement %d\n go     %s\n golden %s", c.golden, c.index+1, g, w)
		}
	}
}
