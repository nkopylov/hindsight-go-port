package scenario

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/harness/sqlequiv"
)

// SQLMultisets reads dir/sql.jsonl as step -> SQL text -> count. Boot statements, SQLNoise and the
// startup probe's trace row (H-30) are left out, and so is a transaction left empty by that: its
// BEGIN and COMMIT/ROLLBACK are dropped too. A transaction counts in the step of its COMMIT/ROLLBACK
// (H-45); a worker claim committed in a step that does not wait counts in the next step that does (H-51).
// ok is false when the run has no sql.jsonl.
func SQLMultisets(dir string) (out map[string]map[string]int, ok bool, err error) {
	claimStep, err := claimSteps(dir)
	if err != nil {
		return nil, false, err
	}
	f, err := os.Open(filepath.Join(dir, SQLFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	out = map[string]map[string]int{}
	add := func(s SQLStatement) {
		if s.Step == StepBoot {
			return
		}
		step := s.Step
		if llmTracePatch.MatchString(s.SQL) {
			step = StepTracePatches
		} else if llmRequestsInsert.MatchString(s.SQL) {
			step = StepTraceRows
		} else if workerRecovery(s.SQL) {
			step = StepWorkerRecovery
		}
		if out[step] == nil {
			out[step] = map[string]int{}
		}
		out[step][sqlCanon(s.SQL)]++
	}
	open := map[string][]SQLStatement{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<28)
	for sc.Scan() {
		var s SQLStatement
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			return nil, false, err
		}
		txn, inTx := open[s.Session]
		switch canon := sqlCanon(s.SQL); {
		case isBegin(canon) && !inTx:
			open[s.Session] = []SQLStatement{s}
		case (canon == "COMMIT" || canon == "ROLLBACK") && inTx:
			delete(open, s.Session)
			if len(txn) > 1 && !idleClaimPass(txn[1:]) {
				step := s.Step
				if recoveryTxn(txn[1:]) {
					step = StepWorkerRecovery
				} else if to, ok := claimStep[step]; ok && claimTxn(txn[1:]) {
					step = to
				}
				for _, t := range txn {
					t.Step = step
					add(t)
				}
				s.Step = step
				add(s)
			}
		case SQLNoise(s.SQL) || startupProbeRow(s):
		case inTx:
			open[s.Session] = append(txn, s)
		default:
			add(s)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, false, err
	}
	for _, txn := range open {
		if len(txn) > 1 && !idleClaimPass(txn[1:]) {
			for _, t := range txn {
				add(t)
			}
		}
	}
	return out, true, nil
}

// claimSteps maps each step of dir/run.json that does not wait to the next step that does; empty
// without run.json.
func claimSteps(dir string) (map[string]string, error) {
	out := map[string]string{}
	if _, err := os.Stat(filepath.Join(dir, "run.json")); errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	rf, err := LoadRun(dir)
	if err != nil {
		return nil, err
	}
	next := StepFinal
	for i := len(rf.Steps) - 1; i >= 0; i-- {
		if rf.Steps[i].NoWait {
			out[rf.Steps[i].Name] = next
		} else {
			next = rf.Steps[i].Name
		}
	}
	return out, nil
}

var claimUpdate = regexp.MustCompile(`^\s*UPDATE\s+(?:\S+\.)?async_operations\s+SET\s+status\s*=\s*'processing',\s*worker_id\s*=\s*\$1,\s*claimed_at\s*=\s*now\(\)`)

func claimTxn(stmts []SQLStatement) bool {
	return slices.ContainsFunc(stmts, func(t SQLStatement) bool { return claimUpdate.MatchString(t.SQL) })
}

// idleClaimPass reports a worker claim transaction that took nothing: only its locking candidate
// SELECTs on async_operations. How many run follows the poll timing while a parked row is pending (H-45).
func idleClaimPass(stmts []SQLStatement) bool {
	for _, s := range stmts {
		u := strings.ToUpper(sqlCanon(s.SQL))
		read := strings.HasPrefix(u, "SELECT ") || strings.HasPrefix(u, "WITH ")
		if !read || !strings.Contains(u, "ASYNC_OPERATIONS O") || !strings.HasSuffix(u, "SKIP LOCKED") {
			return false
		}
	}
	return true
}

func isBegin(q string) bool {
	u := strings.ToUpper(q)
	return u == "BEGIN" || strings.HasPrefix(u, "BEGIN ")
}

// sqlCanon writes transaction control the same way for asyncpg ("BEGIN;", "SAVEPOINT
// __asyncpg_savepoint_1__") and pgx ("begin", "savepoint sp_1"): savepoint names are dropped. A vector
// search is written as Hindsight does (DV-62).
func sqlCanon(q string) string {
	u := strings.ToUpper(strings.TrimSuffix(strings.TrimSpace(q), ";"))
	for _, w := range []string{"BEGIN", "COMMIT", "ROLLBACK"} {
		if u == w {
			return u
		}
	}
	for _, w := range []string{"SAVEPOINT ", "RELEASE SAVEPOINT ", "ROLLBACK TO SAVEPOINT "} {
		if strings.HasPrefix(u, w) {
			return strings.TrimSpace(w)
		}
	}
	return sqlequiv.TwoDistances(bankVectorIndex.ReplaceAllString(q, "${1}_<bank>"))
}

// bankVectorIndex is a per-bank vector index name; its suffix is the bank's random internal_id (H-45).
var bankVectorIndex = regexp.MustCompile(`\b(idx_mu_emb_[a-z]+)_[0-9a-f]{16}\b`)

// StepTracePatches collects the run's llm_requests memory-id patches: a background write after the
// trace's 0.5 s flush timer, so the step it lands in follows wall time (H-45).
const StepTracePatches = "~llm-trace-patches"

var llmTracePatch = regexp.MustCompile(`^\s*WITH target AS MATERIALIZED \(SELECT id FROM (?:\S+\.)?llm_requests WHERE bank_id = \$1 AND trace_id = \$2 ORDER BY id FOR UPDATE\) UPDATE (?:\S+\.)?llm_requests t SET metadata = t\.metadata \|\| \$3::jsonb`)

// StepTraceRows collects the run's llm_requests row inserts, written by the same flush timer (H-48).
const StepTraceRows = "~llm-trace-rows"

// StepWorkerRecovery collects the statements of the worker's startup recovery, which runs beside
// the poll loop while the server becomes ready, so its step follows wall time too (H-45); a transaction
// holding one of them counts there whole (H-48).
const StepWorkerRecovery = "~worker-recovery"

var workerRecoveryPrefixes = []string{
	"SELECT operation_id, task_payload, result_metadata FROM async_operations WHERE status = 'processing' AND result_metadata ? 'batch_id'",
	"UPDATE async_operations SET status = 'pending', worker_id = NULL, claimed_at = NULL, retry_count = COALESCE(retry_count, 0) + 1, updated_at = now() WHERE status = 'processing' AND worker_id = $1",
	"UPDATE async_operations SET status = 'failed', worker_id = NULL, claimed_at = NULL, error_message = 'exceeded max recovery attempts",
	"SELECT parent.operation_id, parent.bank_id FROM async_operations parent WHERE parent.operation_type = 'batch_retain' AND parent.status = 'pending' AND parent.task_payload IS NULL",
	"SELECT status FROM async_operations WHERE operation_id = $1 FOR UPDATE",
	"UPDATE async_operations SET status = 'pending', worker_id = NULL, claimed_at = NULL, updated_at = now() WHERE operation_id = $1 AND status = 'processing'",
}

// recoveryParentRollUp opens the transaction in which recovery rolls a given-up child up to its parent;
// a terminal write runs the same read after its own UPDATE.
const recoveryParentRollUp = "SELECT result_metadata, bank_id FROM async_operations WHERE operation_id = $1"

func recoveryTxn(stmts []SQLStatement) bool {
	if len(stmts) > 0 && strings.TrimSpace(stmts[0].SQL) == recoveryParentRollUp {
		return true
	}
	return slices.ContainsFunc(stmts, func(t SQLStatement) bool { return workerRecovery(t.SQL) })
}

func workerRecovery(q string) bool {
	q = strings.TrimSpace(q)
	for _, p := range workerRecoveryPrefixes {
		if strings.HasPrefix(q, p) {
			return true
		}
	}
	return false
}

var llmRequestsInsert = regexp.MustCompile(`(?i)^\s*INSERT\s+INTO\s+(?:\S+\.)?"?llm_requests"?\s`)

func startupProbeRow(s SQLStatement) bool {
	return llmRequestsInsert.MatchString(s.SQL) && strings.Contains(s.Params, "$4 = 'verification'")
}

// SQLCountsEqual compares how often a step ran a statement. The llm_requests insert runs once per
// trace row, and the dump's sum_rows policy (P2-DV-2) owns the row count, so only its presence counts.
func SQLCountsEqual(q string, a, b int) bool {
	if a == b {
		return true
	}
	return a > 0 && b > 0 && llmRequestsInsert.MatchString(q)
}

// Statements whose number depends on timing or on the server implementation rather than on the
// step (H-33): pool session ceremony and type introspection, health pings, server startup
// (schema bootstrap, migrations, extension and index probes, the schema fingerprint), the maintenance loop's discovery
// routines (not ported, phase 4), the worker's idle poll and its periodic stats queries.
var (
	noisePrefixes = []string{"SET ", "RESET ", "SELECT SET_CONFIG(", "SHOW ", "DISCARD ", "CLOSE ALL", "UNLISTEN ",
		"SELECT PG_ADVISORY_UNLOCK_ALL", "SELECT PG_TRY_ADVISORY_LOCK(", "SELECT PG_ADVISORY_UNLOCK(",
		"SELECT PG_CATALOG.", "SELECT CURRENT_SCHEMA()", "SELECT CURRENT_SETTING(", "SELECT TO_REGCLASS(",
		"CREATE EXTENSION ", "CREATE SCHEMA ", "CREATE INDEX IF NOT EXISTS ", "SELECT ATTTYPMOD FROM PG_ATTRIBUTE ",
		"SELECT DATA_TYPE, UDT_NAME FROM INFORMATION_SCHEMA.", "SELECT OPERATION_TYPE, COUNT(*) AS TOTAL, SUM(CASE WHEN TASK_PAYLOAD IS NULL ",
		"SELECT WORKER_ID, COUNT(*) AS COUNT FROM "}
	noiseContains = []string{"set_config(", "pg_catalog.pg_type", "FROM pg_type", "pg_extension",
		"information_schema.tables", "pg_constraint WHERE conname", "FROM pg_class t JOIN pg_namespace n ON n.oid = t.relnamespace",
		"FROM pg_stat_activity", "<schema>.schemas_with_expired_rows(", "<schema>.banks_needing_consolidation()",
		"<schema>.mental_models_with_cron()", "<schema>.banks_with_attachments_in_window(",
		"<schema>.alembic_version", "pg_get_expr(", "pg_get_constraintdef(", "FROM pg_indexes", "pg_get_function_identity_arguments(",
		"table_name = 'kb_passages' AND column_name = 'search_vector'"}
	noiseExact = []string{"-- ping", "SELECT 1", "SELECT pg_backend_pid()",
		"SELECT COUNT(*) FROM <schema>.memory_units WHERE embedding IS NOT NULL",
		"SELECT COUNT(*) FROM <schema>.mental_models WHERE embedding IS NOT NULL"}
	idlePoll = regexp.MustCompile(`^SELECT EXISTS\(SELECT 1 FROM (?:<schema>\.)?async_operations WHERE status = 'pending' AND task_payload IS NOT NULL LIMIT 1\)$`)
)

// SQLNoise reports a statement the per-step comparison leaves out.
func SQLNoise(q string) bool {
	q = strings.TrimSpace(q)
	if slices.Contains(noiseExact, q) || idlePoll.MatchString(q) {
		return true
	}
	for _, c := range noiseContains {
		if strings.Contains(q, c) {
			return true
		}
	}
	u := strings.ToUpper(q)
	for _, p := range noisePrefixes {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	return false
}

// CompareSQL adds to rep the per-step differences of the SQL multisets of a and b; runs without
// sql.jsonl are not compared.
func CompareSQL(rep *PairReport, a, b string) error {
	ma, oka, err := SQLMultisets(a)
	if err != nil {
		return err
	}
	mb, okb, err := SQLMultisets(b)
	if err != nil {
		return err
	}
	if !oka || !okb {
		return nil
	}
	for _, step := range unionKeys(ma, mb) {
		var lines []string
		for _, q := range unionKeys(ma[step], mb[step]) {
			if !SQLCountsEqual(q, ma[step][q], mb[step][q]) {
				lines = append(lines, fmt.Sprintf("%d vs %d: %s", ma[step][q], mb[step][q], q))
			}
		}
		rep.add(step, "sql", lines...)
	}
	rep.Identical = len(rep.Diffs) == 0
	return nil
}

func unionKeys[V any](a, b map[string]V) []string {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	out := make([]string, 0, len(keys))
	for k := range keys {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
