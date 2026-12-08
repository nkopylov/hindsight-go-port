package scenario

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSQLCanon(t *testing.T) {
	for in, want := range map[string]string{
		"BEGIN;":                             "BEGIN",
		"begin":                              "BEGIN",
		"commit":                             "COMMIT",
		"SAVEPOINT sp_1":                     "SAVEPOINT",
		"SAVEPOINT __asyncpg_savepoint_1__;": "SAVEPOINT",
		"release savepoint sp_1":             "RELEASE SAVEPOINT",
		"ROLLBACK TO SAVEPOINT __asyncpg_savepoint_2__": "ROLLBACK TO SAVEPOINT",
		"SELECT 1 FROM x WHERE":                         "SELECT 1 FROM x WHERE",
		"BEGINNING":                                     "BEGINNING",
	} {
		if got := sqlCanon(in); got != want {
			t.Errorf("sqlCanon(%q) = %q, want %q", in, got, want)
		}
	}
	for q, noise := range map[string]bool{
		"SELECT current_setting('jit') AS cur, set_config('jit', 'off', false) AS new": true,
		"RESET ALL": true,
		"-- ping":   true,
		"SELECT EXISTS(SELECT 1 FROM async_operations WHERE status = 'pending' AND task_payload IS NOT NULL LIMIT 1)": true,
		"SELECT * FROM <schema>.schemas_with_expired_rows($1, $2, $3)":                                                true,
		"SELECT status FROM async_operations WHERE operation_id = $1":                                                 false,
		"SELECT original_text FROM <schema>.documents WHERE id = $1":                                                  false,
	} {
		if SQLNoise(q) != noise {
			t.Errorf("SQLNoise(%q) != %t", q, noise)
		}
	}
}

func TestSQLCountsEqual(t *testing.T) {
	ins := "INSERT INTO <schema>.llm_requests (id, bank_id) VALUES ($1, $2)"
	for _, c := range []struct {
		q    string
		a, b int
		want bool
	}{
		{ins, 3, 4, true},
		{ins, 0, 1, false},
		{ins, 2, 0, false},
		{"INSERT INTO <schema>.memory_links (from_unit_id) VALUES ($1)", 3, 4, false},
		{"SELECT 1", 2, 2, true},
	} {
		if got := SQLCountsEqual(c.q, c.a, c.b); got != c.want {
			t.Errorf("SQLCountsEqual(%q, %d, %d) = %t", c.q, c.a, c.b, got)
		}
	}
}

func TestSQLMultisetsDropsEmptiedTransactions(t *testing.T) {
	dir := t.TempDir()
	lines := []string{
		`{"step":"00-boot","session":"a","sql":"SELECT x"}`,
		`{"step":"01","session":"a","sql":"BEGIN;"}`,
		`{"step":"01","session":"b","sql":"begin"}`,
		`{"step":"01","session":"a","sql":"SELECT pg_catalog.version()"}`,
		`{"step":"01","session":"b","sql":"UPDATE t SET x = 1"}`,
		`{"step":"01","session":"a","sql":"ROLLBACK;"}`,
		`{"step":"01","session":"b","sql":"commit"}`,
		`{"step":"01","session":"a","sql":"SELECT 1"}`,
	}
	if err := os.WriteFile(filepath.Join(dir, SQLFile), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, ok, err := SQLMultisets(dir)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	want := map[string]int{"BEGIN": 1, "UPDATE t SET x = 1": 1, "COMMIT": 1}
	if len(m) != 1 || len(m["01"]) != len(want) {
		t.Fatalf("got %v", m)
	}
	for k, n := range want {
		if m["01"][k] != n {
			t.Errorf("%s: %d, want %d", k, m["01"][k], n)
		}
	}
}

func TestSQLMultisetsDropsStartupProbeRow(t *testing.T) {
	dir := t.TempDir()
	ins := "INSERT INTO <schema>.llm_requests (id, bank_id, operation, scope) VALUES ($1, $2, $3, $4)"
	lines := []string{
		`{"step":"01-restart_server","session":"a","sql":"` + ins + `","params":"$1 = 'x', $2 = NULL, $3 = NULL, $4 = 'verification'"}`,
		`{"step":"01-restart_server","session":"b","sql":"BEGIN"}`,
		`{"step":"01-restart_server","session":"b","sql":"` + ins + `","params":"$1 = 'y', $2 = NULL, $3 = NULL, $4 = 'verification'"}`,
		`{"step":"01-restart_server","session":"b","sql":"COMMIT"}`,
		`{"step":"02","session":"a","sql":"` + ins + `","params":"$1 = 'z', $2 = 'b', $3 = 'retain', $4 = 'retain_extract_facts'"}`,
	}
	if err := os.WriteFile(filepath.Join(dir, SQLFile), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, ok, err := SQLMultisets(dir)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if len(m) != 1 || m["02"][ins] != 1 {
		t.Fatalf("multisets = %v, want only step 02 with the retain row", m)
	}
}
