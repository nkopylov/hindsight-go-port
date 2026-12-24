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
		"DROP INDEX CONCURRENTLY IF EXISTS <schema>.idx_mu_emb_obsv_1da5f7e4304b4426": "DROP INDEX CONCURRENTLY IF EXISTS <schema>.idx_mu_emb_obsv_<bank>",
	} {
		if got := sqlCanon(in); got != want {
			t.Errorf("sqlCanon(%q) = %q, want %q", in, got, want)
		}
	}
	for q, noise := range map[string]bool{
		"SELECT current_setting('jit') AS cur, set_config('jit', 'off', false) AS new": true,
		"RESET ALL":               true,
		"SELECT pg_backend_pid()": true,
		"-- ping":                 true,
		"SELECT EXISTS(SELECT 1 FROM async_operations WHERE status = 'pending' AND task_payload IS NOT NULL LIMIT 1)":                                                           true,
		"SELECT * FROM <schema>.schemas_with_expired_rows($1, $2, $3)":                                                                                                          true,
		"SELECT COALESCE((SELECT udt_name::text FROM information_schema.columns WHERE table_schema = $1 AND table_name = 'kb_passages' AND column_name = 'search_vector'), '')": true,
		"SELECT search_vector FROM <schema>.kb_passages WHERE id = $1":                                                                                                          false,
		"SELECT status FROM async_operations WHERE operation_id = $1":                                                                                                           false,
		"SELECT original_text FROM <schema>.documents WHERE id = $1":                                                                                                            false,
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
	if len(m) != 1 || m[StepTraceRows][ins] != 1 {
		t.Fatalf("multisets = %v, want only the retain row, counted per run", m)
	}
}

func TestSQLMultisetsPutsATransactionInItsCommitStep(t *testing.T) {
	dir := t.TempDir()
	lines := []string{
		`{"step":"02","session":"a","sql":"BEGIN;"}`,
		`{"step":"03","session":"a","sql":"UPDATE t SET x = 1"}`,
		`{"step":"03","session":"a","sql":"COMMIT;"}`,
	}
	if err := os.WriteFile(filepath.Join(dir, SQLFile), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, ok, err := SQLMultisets(dir)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if len(m) != 1 || m["03"]["BEGIN"] != 1 || m["03"]["COMMIT"] != 1 || m["03"]["UPDATE t SET x = 1"] != 1 {
		t.Fatalf("got %v", m)
	}
}

func TestSQLMultisetsCountsRecoveryTransactionsPerRun(t *testing.T) {
	dir := t.TempDir()
	giveUp := "UPDATE async_operations SET status = 'failed', worker_id = NULL, claimed_at = NULL, error_message = 'exceeded max recovery attempts (retry_count >= 3)' WHERE operation_id = $1"
	parent := "SELECT result_metadata, bank_id FROM async_operations WHERE operation_id = $1"
	lock := "SELECT status FROM async_operations WHERE operation_id = $1 FOR UPDATE"
	siblings := "SELECT status, error_message FROM async_operations WHERE bank_id = $1 AND result_metadata::jsonb @> $2::jsonb"
	terminal := "UPDATE async_operations SET status = 'completed', error_message = NULL, completed_at = now(), updated_at = now() WHERE operation_id = $1 AND status = 'processing'"
	reset := "UPDATE async_operations SET status = 'pending', worker_id = NULL, claimed_at = NULL, updated_at = now() WHERE operation_id = $1 AND status = 'processing' AND (claimed_at IS NULL OR claimed_at < $2)"
	lines := []string{
		`{"step":"04","session":"r","sql":"` + reset + `"}`,
		`{"step":"04","session":"r","sql":"` + giveUp + `"}`,
		`{"step":"04","session":"r","sql":"BEGIN;"}`,
		`{"step":"04","session":"r","sql":"` + parent + `"}`,
		`{"step":"05","session":"r","sql":"COMMIT;"}`,
		`{"step":"05","session":"r","sql":"BEGIN;"}`,
		`{"step":"05","session":"r","sql":"` + lock + `"}`,
		`{"step":"05","session":"r","sql":"` + siblings + `"}`,
		`{"step":"06","session":"r","sql":"COMMIT;"}`,
		`{"step":"06","session":"w","sql":"BEGIN;"}`,
		`{"step":"06","session":"w","sql":"` + terminal + `"}`,
		`{"step":"06","session":"w","sql":"` + parent + `"}`,
		`{"step":"06","session":"w","sql":"COMMIT;"}`,
	}
	if err := os.WriteFile(filepath.Join(dir, SQLFile), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, ok, err := SQLMultisets(dir)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	rec := m[StepWorkerRecovery]
	if len(m) != 2 || rec["BEGIN"] != 2 || rec["COMMIT"] != 2 || rec[reset] != 1 || rec[giveUp] != 1 || rec[parent] != 1 || rec[lock] != 1 ||
		rec[siblings] != 1 || m["06"][parent] != 1 || m["06"][terminal] != 1 || m["06"]["BEGIN"] != 1 {
		t.Fatalf("got %v", m)
	}
}

func TestSQLMultisetsCountsBackgroundWritesPerRun(t *testing.T) {
	dir := t.TempDir()
	recovery := "SELECT parent.operation_id, parent.bank_id FROM async_operations parent WHERE parent.operation_type = 'batch_retain' AND parent.status = 'pending' AND parent.task_payload IS NULL AND NOT EXISTS (SELECT 1)"
	patch := "WITH target AS MATERIALIZED (SELECT id FROM <schema>.llm_requests WHERE bank_id = $1 AND trace_id = $2 ORDER BY id FOR UPDATE) UPDATE <schema>.llm_requests t SET metadata = t.metadata || $3::jsonb FROM target WHERE t.id = target.id"
	row := "INSERT INTO <schema>.llm_requests (id, bank_id) VALUES ($1, $2)"
	lines := []string{
		`{"step":"02","session":"c","sql":"` + row + `"}`,
		`{"step":"04","session":"c","sql":"` + row + `"}`,
		`{"step":"02","session":"a","sql":"` + patch + `"}`,
		`{"step":"03","session":"a","sql":"` + patch + `"}`,
		`{"step":"03","session":"a","sql":"SELECT x"}`,
		`{"step":"01","session":"b","sql":"` + recovery + `"}`,
		`{"step":"02","session":"b","sql":"` + recovery + `"}`,
	}
	if err := os.WriteFile(filepath.Join(dir, SQLFile), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, ok, err := SQLMultisets(dir)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if len(m) != 4 || m[StepTracePatches][patch] != 2 || m[StepTraceRows][row] != 2 || m[StepWorkerRecovery][recovery] != 2 || m["03"]["SELECT x"] != 1 {
		t.Fatalf("got %v", m)
	}
}

func TestSQLMultisetsDropsIdleClaimPasses(t *testing.T) {
	dir := t.TempDir()
	consol := "SELECT o.operation_id FROM <schema>.async_operations o WHERE o.status = 'pending' ORDER BY o.created_at LIMIT $1 FOR UPDATE SKIP LOCKED"
	other := "WITH rot AS ( SELECT o.operation_id FROM async_operations o ) SELECT o.operation_id FROM cand c JOIN async_operations o ON o.operation_id = c.operation_id ORDER BY c.tier LIMIT $2 FOR UPDATE OF o SKIP LOCKED"
	claim := "UPDATE async_operations SET status = 'processing' WHERE operation_id = ANY($1)"
	lines := []string{
		`{"step":"01","session":"a","sql":"BEGIN;"}`,
		`{"step":"01","session":"a","sql":"` + consol + `"}`,
		`{"step":"01","session":"a","sql":"` + other + `"}`,
		`{"step":"01","session":"a","sql":"COMMIT;"}`,
		`{"step":"01","session":"a","sql":"begin"}`,
		`{"step":"01","session":"a","sql":"` + consol + `"}`,
		`{"step":"01","session":"a","sql":"` + claim + `"}`,
		`{"step":"01","session":"a","sql":"commit"}`,
		`{"step":"01","session":"b","sql":"BEGIN;"}`,
		`{"step":"01","session":"b","sql":"` + other + `"}`,
		`{"step":"01","session":"b","sql":"ROLLBACK;"}`,
	}
	if err := os.WriteFile(filepath.Join(dir, SQLFile), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, ok, err := SQLMultisets(dir)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	want := map[string]int{"BEGIN": 1, consol: 1, claim: 1, "COMMIT": 1}
	if len(m["01"]) != len(want) {
		t.Fatalf("got %v", m)
	}
	for k, n := range want {
		if m["01"][k] != n {
			t.Errorf("%s: %d, want %d", k, m["01"][k], n)
		}
	}
}

func TestSQLMultisetsMovesAClaimOutOfAStepThatDoesNotWait(t *testing.T) {
	claim := "UPDATE async_operations SET status = 'processing', worker_id = $1, claimed_at = now(), updated_at = now() WHERE operation_id = ANY($2)"
	cand := "SELECT o.operation_id FROM async_operations o WHERE o.status = 'pending' LIMIT $1 FOR UPDATE SKIP LOCKED"
	submit := "INSERT INTO async_operations (operation_id) VALUES ($1)"
	lines := []string{
		`{"step":"03","session":"h","sql":"` + submit + `"}`,
		`{"step":"03","session":"w","sql":"BEGIN;"}`,
		`{"step":"03","session":"w","sql":"` + cand + `"}`,
		`{"step":"03","session":"w","sql":"` + claim + `"}`,
		`{"step":"03","session":"w","sql":"COMMIT;"}`,
		`{"step":"05","session":"h","sql":"` + submit + `"}`,
		`{"step":"06","session":"w","sql":"BEGIN;"}`,
		`{"step":"06","session":"w","sql":"` + claim + `"}`,
		`{"step":"06","session":"w","sql":"COMMIT;"}`,
	}
	steps := []*StepResult{{Name: "03", Kind: KindHTTP, NoWait: true}, {Name: "04", Kind: KindWaitHeld}, {Name: "05", Kind: KindHTTP, NoWait: true},
		{Name: "06", Kind: KindHTTP, NoWait: true}, {Name: "07", Kind: KindHTTP}}
	for _, withRun := range []bool{true, false} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, SQLFile), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if withRun {
			if err := writeJSON(filepath.Join(dir, "run.json"), RunFile{Result: Result{Steps: steps}}); err != nil {
				t.Fatal(err)
			}
		}
		m, ok, err := SQLMultisets(dir)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		claimStep, laterStep := "03", "06"
		if withRun {
			claimStep, laterStep = "04", "07"
		}
		if m["03"][submit] != 1 || m["05"][submit] != 1 || m[claimStep][claim] != 1 || m[claimStep][cand] != 1 || m[claimStep]["BEGIN"] != 1 ||
			m[laterStep][claim] != 1 || m[laterStep]["COMMIT"] != 1 {
			t.Fatalf("run.json %t: got %v", withRun, m)
		}
	}
}
