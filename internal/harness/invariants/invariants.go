// Package invariants runs the harness SQL invariants (harness/sql/invariants/*.sql; 07 §12, 04 §13
// item 4, 06 §4.3, 03 §11 item 10) in one read-only snapshot, per Hindsight schema, and checks the
// status transition journal (harness/sql/status_log_*.sql; 07 §6). Green means zero rows.
package invariants

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Severities. Only gate rows fail a run; verify-first rows are reported until the check has been
// confirmed on the original (P0.15, P0.19) and promoted; info rows document known shape differences.
const (
	Gate        = "gate"
	VerifyFirst = "verify-first"
	Info        = "info"
)

// PhaseAfterQuiescence enables the invariants that only hold once the queue is idle.
const PhaseAfterQuiescence = "after-quiescence"

// RequireVectorIndexes marks invariants that hold only with VECTOR_INDEX_MIN_ROWS=0;
// RequireLazyVectorIndexes those that hold only with VECTOR_INDEX_MIN_ROWS >= 1e9 (DV-09).
const (
	RequireVectorIndexes     = "vector-indexes"
	RequireLazyVectorIndexes = "lazy-vector-indexes"
)

// SkippedNotQuiescent is Result.Skipped of an after-quiescence invariant when DetectQuiescence found work.
const SkippedNotQuiescent = "skipped_not_quiescent"

// queueIdleSQL ignores rows waiting for a future retry and batch parents: they have no payload, no worker runs them,
// and a stranded one must not hide itself from queue_i9_parent_terminal.
const queueIdleSQL = `SELECT NOT EXISTS (
	SELECT 1 FROM async_operations
	WHERE status = 'processing'
	   OR (status = 'pending' AND task_payload IS NOT NULL AND (next_retry_at IS NULL OR next_retry_at <= now())))`

// StatusLogName is the result name of the transition check.
const StatusLogName = "status_log_transitions"

// Invariant is one SQL file. Header lines "-- key: value" set Source, Phase, Severity, Requires.
type Invariant struct {
	Name     string
	Source   string
	Phase    string
	Severity string
	Requires []string
	SQL      string
}

// Suite is everything under harness/sql.
type Suite struct {
	Invariants []Invariant
	StatusLog  Invariant
	InstallSQL string
}

// LoadSuite reads sqlDir (harness/sql).
func LoadSuite(sqlDir string) (*Suite, error) {
	return loadSuite(os.DirFS(sqlDir))
}

func loadSuite(fsys fs.FS) (*Suite, error) {
	s := &Suite{}
	var err error
	if s.Invariants, err = loadDir(fsys, "invariants"); err != nil {
		return nil, err
	}
	if s.StatusLog, err = loadFile(fsys, "status_log_check.sql"); err != nil {
		return nil, err
	}
	s.StatusLog.Name = StatusLogName
	install, err := fs.ReadFile(fsys, "status_log_trigger.sql")
	if err != nil {
		return nil, err
	}
	s.InstallSQL = string(install)
	return s, nil
}

func loadDir(fsys fs.FS, dir string) ([]Invariant, error) {
	files, err := fs.Glob(fsys, dir+"/*.sql")
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no invariants in %s", dir)
	}
	sort.Strings(files)
	var invs []Invariant
	for _, f := range files {
		inv, err := loadFile(fsys, f)
		if err != nil {
			return nil, err
		}
		invs = append(invs, inv)
	}
	return invs, nil
}

func loadFile(fsys fs.FS, name string) (Invariant, error) {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return Invariant{}, err
	}
	inv := Invariant{Name: strings.TrimSuffix(path.Base(name), ".sql"), Severity: Gate, SQL: string(b)}
	sc := bufio.NewScanner(strings.NewReader(inv.SQL))
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), "-- ")
		if !ok {
			break
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		val = strings.TrimSpace(val)
		switch key {
		case "source":
			inv.Source = val
		case "phase":
			inv.Phase = val
		case "severity":
			inv.Severity = val
		case "requires":
			inv.Requires = strings.Fields(val)
		}
	}
	switch inv.Severity {
	case Gate, VerifyFirst, Info:
	default:
		return inv, fmt.Errorf("%s: unknown severity %q", name, inv.Severity)
	}
	if inv.Phase != "" && inv.Phase != PhaseAfterQuiescence {
		return inv, fmt.Errorf("%s: unknown phase %q", name, inv.Phase)
	}
	for _, r := range inv.Requires {
		if r != RequireVectorIndexes && r != RequireLazyVectorIndexes {
			return inv, fmt.Errorf("%s: unknown requirement %q", name, r)
		}
	}
	return inv, nil
}

// Options select what runs.
type Options struct {
	Phase         string    // "" or PhaseAfterQuiescence
	Now           time.Time // harness.now for the queries; zero means the database's now()
	Dims          int       // embedding dimension of the profile; 0 means 1536
	VectorIndexes bool      // the server ran with VECTOR_INDEX_MIN_ROWS=0
	// LazyVectorIndexes: the server ran with VECTOR_INDEX_MIN_ROWS >= 1e9
	LazyVectorIndexes bool
	Schemas           []string // empty: every schema holding Hindsight tables
	HeldOps           []string // harness.held_ops: operation types the harness holds pending (H-37)
	Samples           int      // rows kept per result; 0 means 5
	// DetectQuiescence: in each schema, take Phase from the queue as the snapshot shows it.
	DetectQuiescence bool
}

func (o Options) withDefaults() Options {
	if o.Dims == 0 {
		o.Dims = 1536
	}
	if o.Samples == 0 {
		o.Samples = 5
	}
	return o
}

// Result is one invariant in one schema.
type Result struct {
	Schema   string   `json:"schema"`
	Name     string   `json:"name"`
	Severity string   `json:"severity"`
	Rows     int      `json:"rows"`
	Sample   []string `json:"sample,omitempty"`
	Skipped  string   `json:"skipped,omitempty"`
}

// Status is PASS, FAIL (gate rows), WARN (verify-first rows), INFO (info rows) or SKIP.
func (r Result) Status() string {
	switch {
	case r.Skipped != "":
		return "SKIP"
	case r.Rows == 0:
		return "PASS"
	case r.Severity == Gate:
		return "FAIL"
	case r.Severity == VerifyFirst:
		return "WARN"
	default:
		return "INFO"
	}
}

// Report is the outcome of Run, ordered by schema then name, the status log last.
type Report struct {
	Results []Result `json:"results"`
	OK      bool     `json:"ok"`
}

// WriteText prints one line per result plus the sample rows of non-passing ones.
func (r Report) WriteText(w io.Writer) error {
	for _, res := range r.Results {
		line := fmt.Sprintf("%-4s %-10s %-40s rows=%d", res.Status(), res.Schema, res.Name, res.Rows)
		if res.Skipped != "" {
			line += " (" + res.Skipped + ")"
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
		for _, s := range res.Sample {
			if _, err := fmt.Fprintln(w, "       ", s); err != nil {
				return err
			}
		}
	}
	return nil
}

// Run checks every invariant in each schema inside BEGIN READ ONLY … ROLLBACK, then the status log
// when harness._status_log exists.
func Run(ctx context.Context, conn *pgx.Conn, s *Suite, opts Options) (Report, error) {
	opts = opts.withDefaults()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Report{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	schemas := opts.Schemas
	if len(schemas) == 0 {
		if schemas, err = HindsightSchemas(ctx, tx); err != nil {
			return Report{}, err
		}
		if len(schemas) == 0 {
			return Report{}, errors.New("no schema with Hindsight tables (memory_units, async_operations)")
		}
	}
	rep := Report{OK: true}
	for _, schema := range schemas {
		if err := Configure(ctx, tx, schema, opts); err != nil {
			return Report{}, err
		}
		if opts.DetectQuiescence {
			var idle bool
			if err := tx.QueryRow(ctx, queueIdleSQL).Scan(&idle); err != nil {
				return Report{}, err
			}
			opts.Phase = ""
			if idle {
				opts.Phase = PhaseAfterQuiescence
			}
		}
		for _, inv := range s.Invariants {
			res := Result{Schema: schema, Name: inv.Name, Severity: inv.Severity}
			if why := skipReason(inv, opts); why != "" {
				res.Skipped = why
			} else if res.Rows, res.Sample, err = Eval(ctx, tx, inv.SQL, opts.Samples); err != nil {
				return Report{}, fmt.Errorf("%s in schema %s: %w", inv.Name, schema, err)
			}
			rep.add(res)
		}
	}
	var logged bool
	if err := tx.QueryRow(ctx, "SELECT to_regclass('harness._status_log') IS NOT NULL").Scan(&logged); err != nil {
		return Report{}, err
	}
	if logged {
		res := Result{Schema: "harness", Name: StatusLogName, Severity: Gate}
		if res.Rows, res.Sample, err = Eval(ctx, tx, s.StatusLog.SQL, opts.Samples); err != nil {
			return Report{}, fmt.Errorf("%s: %w", StatusLogName, err)
		}
		rep.add(res)
	}
	return rep, nil
}

func (r *Report) add(res Result) {
	r.Results = append(r.Results, res)
	if res.Status() == "FAIL" {
		r.OK = false
	}
}

func skipReason(inv Invariant, opts Options) string {
	if inv.Phase == PhaseAfterQuiescence && opts.Phase != PhaseAfterQuiescence {
		if opts.DetectQuiescence {
			return SkippedNotQuiescent
		}
		return "only " + PhaseAfterQuiescence
	}
	for _, r := range inv.Requires {
		if r == RequireVectorIndexes && !opts.VectorIndexes {
			return "needs VECTOR_INDEX_MIN_ROWS=0"
		}
		if r == RequireLazyVectorIndexes && !opts.LazyVectorIndexes {
			return "needs VECTOR_INDEX_MIN_ROWS >= 1e9"
		}
	}
	return ""
}

// HindsightSchemas lists schemas that hold memory_units and async_operations, by name.
func HindsightSchemas(ctx context.Context, q Querier) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT n.nspname FROM pg_namespace n
		WHERE n.nspname <> 'harness'
		  AND EXISTS (SELECT 1 FROM pg_class c WHERE c.relnamespace = n.oid AND c.relname = 'memory_units' AND c.relkind IN ('r', 'p'))
		  AND EXISTS (SELECT 1 FROM pg_class c WHERE c.relnamespace = n.oid AND c.relname = 'async_operations' AND c.relkind IN ('r', 'p'))
		ORDER BY n.nspname`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Querier is the part of pgx.Tx and *pgx.Conn the package needs.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Configure points the transaction at schema (extensions stay reachable through public) and sets
// harness.now, harness.embedding_dims and harness.held_ops for the queries. All settings are
// transaction-local.
func Configure(ctx context.Context, q Querier, schema string, opts Options) error {
	opts = opts.withDefaults()
	now := "now()::text"
	var args []any
	if !opts.Now.IsZero() {
		now = "$1::text"
		args = append(args, opts.Now.UTC().Format(time.RFC3339Nano))
	}
	sql := fmt.Sprintf(`SELECT set_config('search_path', %s, true),
		set_config('harness.now', %s, true), set_config('harness.embedding_dims', %s, true),
		set_config('harness.held_ops', %s, true)`,
		quoteLiteral(pgx.Identifier{schema}.Sanitize()+", public"), now, quoteLiteral(strconv.Itoa(opts.Dims)),
		quoteLiteral(strings.Join(opts.HeldOps, ",")))
	_, err := q.Exec(ctx, sql, args...)
	return err
}

func quoteLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// Eval runs one invariant and returns its row count and up to samples rows in text form.
func Eval(ctx context.Context, q Querier, sql string, samples int) (int, []string, error) {
	rows, err := q.Query(ctx, sql, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	n := 0
	var sample []string
	for rows.Next() {
		n++
		if len(sample) < samples {
			raw := rows.RawValues()
			cols := make([]string, len(raw))
			for i, v := range raw {
				if v == nil {
					cols[i] = "NULL"
				} else {
					cols[i] = string(v)
				}
			}
			sample = append(sample, strings.Join(cols, " | "))
		}
	}
	return n, sample, rows.Err()
}

// InstallStatusLog creates harness._status_log and the harness_status_log trigger on every
// async_operations table present now. Test databases only.
func InstallStatusLog(ctx context.Context, conn *pgx.Conn, s *Suite) error {
	_, err := conn.Exec(ctx, s.InstallSQL)
	return err
}
