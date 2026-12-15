package invariants

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// drained is the baseline with an empty queue, as production is at night.
const drained = `DELETE FROM public.async_operations WHERE status IN ('pending', 'processing')`

func prodRun(t *testing.T, url string) (ProdReport, error) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "r.json")
	var text bytes.Buffer
	err := ProdCheck(context.Background(), ProdOptions{URL: url, Out: out}, &text)
	b, rerr := os.ReadFile(out)
	if rerr != nil {
		t.Fatalf("no report: %v (run: %v)", rerr, err)
	}
	var rep ProdReport
	if uerr := json.Unmarshal(b, &rep); uerr != nil {
		t.Fatal(uerr)
	}
	if !strings.Contains(text.String(), rep.Summary) {
		t.Errorf("text output lacks the summary %q:\n%s", rep.Summary, text.String())
	}
	if rep.OK != (err == nil) {
		t.Errorf("ok = %v, run error = %v", rep.OK, err)
	}
	return rep, err
}

func result(t *testing.T, rep ProdReport, name string) Result {
	t.Helper()
	i := slices.IndexFunc(rep.Results, func(r Result) bool { return r.Name == name })
	if i < 0 {
		t.Fatalf("no result for %s", name)
	}
	return rep.Results[i]
}

func mustExec(t *testing.T, conn *pgx.Conn, sql string) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
}

func TestProdSet(t *testing.T) {
	ctx := context.Background()
	conn, _ := newDB(t, false)
	mustExec(t, conn, drained)
	var template string
	if err := conn.QueryRow(ctx, "SELECT current_database()").Scan(&template); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close(ctx)
	admin, err := pgx.Connect(ctx, srv.URL("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	// mutated copies the drained baseline and applies sql to the copy.
	mutated := func(t *testing.T, sql string) string {
		name := fmt.Sprintf("inv_%d", dbSeq.Add(1))
		mustExec(t, admin, "CREATE DATABASE "+name+" TEMPLATE "+template)
		t.Cleanup(func() { mustExec(t, admin, "DROP DATABASE "+name+" WITH (FORCE)") })
		c, err := pgx.Connect(ctx, srv.URL(name))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close(ctx) }()
		mustExec(t, c, "SET session_replication_role = replica; "+sql) // a dangling link needs its foreign key off
		return srv.URL(name)
	}

	base, err := ProdSuite()
	if err != nil {
		t.Fatal(err)
	}
	t.Run("positive", func(t *testing.T) {
		rep, err := prodRun(t, mutated(t, ""))
		if err != nil || rep.Error != "" || !rep.Quiescent {
			t.Fatalf("baseline: %+v, %v", rep, err)
		}
		if len(rep.Results) != len(base.Invariants) {
			t.Errorf("%d results, want %d", len(rep.Results), len(base.Invariants))
		}
		for _, r := range rep.Results {
			if r.Status() != "PASS" {
				t.Errorf("%s: %s %s %v", r.Name, r.Status(), r.Skipped, r.Sample)
			}
		}
	})

	cases := []negCase{{"links_semantic_self_max_one", "two semantic self-links", "public", ""}}
	for _, c := range negatives() {
		if c.inv == "links_semantic_self_once" && c.name == "two self-links" {
			cases[0].sql = c.sql
		}
		if c.inv == "mm_one_submitted_refresh" { // the drained baseline has no first submit
			c.sql += "; " + strings.ReplaceAll(c.sql, id("public", 0x20c), id("public", 0x30c))
		}
		if c.schema == "public" {
			cases = append(cases, c)
		}
	}
	covered := map[string]bool{"cross_schema_refs": true} // TestNegative; production has one schema
	for _, inv := range base.Invariants {
		for _, c := range cases {
			if c.inv != inv.Name {
				continue
			}
			covered[inv.Name] = true
			t.Run(c.inv+"/"+c.name, func(t *testing.T) {
				rep, err := prodRun(t, mutated(t, c.sql))
				r := result(t, rep, c.inv)
				if r.Rows != 1 || r.Skipped != "" {
					t.Fatalf("rows = %d, skipped %q, want 1 row", r.Rows, r.Skipped)
				}
				if failed := errors.Is(err, ErrViolated); failed != (inv.Severity == Gate) && !otherGateFails(rep, c.inv) {
					t.Errorf("severity %s: run error %v", inv.Severity, err)
				}
			})
		}
		if !covered[inv.Name] {
			t.Errorf("%s has no negative fixture", inv.Name)
		}
	}

	t.Run("report-only self-link rule", func(t *testing.T) {
		rep, err := prodRun(t, mutated(t, `DELETE FROM memory_links WHERE from_unit_id = to_unit_id`))
		if err != nil || result(t, rep, "links_semantic_self_once").Status() != "INFO" {
			t.Errorf("a missing self-link must be reported and not fail: %+v, %v", rep, err)
		}
	})
	t.Run("queue not empty", func(t *testing.T) {
		stranded := ""
		for _, c := range negatives() {
			if c.inv == "queue_i9_parent_terminal" {
				stranded = c.sql
			}
		}
		url := mutated(t, stranded+`; INSERT INTO async_operations (operation_id, bank_id, operation_type, status, task_payload) VALUES ('`+id("public", 0x300)+`', 'b1', 'retain', 'pending', '{}')`)
		rep, err := prodRun(t, url)
		if err != nil || rep.Quiescent {
			t.Fatalf("%+v, %v", rep, err)
		}
		for _, inv := range base.Invariants {
			r := result(t, rep, inv.Name)
			if got := r.Skipped == SkippedNotQuiescent; got != (inv.Phase == PhaseAfterQuiescence) || (got && r.Rows != 0) {
				t.Errorf("%s: skipped %q, rows %d", inv.Name, r.Skipped, r.Rows)
			}
		}
	})
	t.Run("a row waiting for its retry leaves the queue quiescent", func(t *testing.T) {
		rep, err := prodRun(t, mutated(t, `INSERT INTO async_operations (operation_id, bank_id, operation_type, status, task_payload, next_retry_at) VALUES ('`+id("public", 0x301)+`', 'b1', 'retain', 'pending', '{}', now() + interval '1 hour')`))
		if err != nil || !rep.Quiescent {
			t.Fatalf("%+v, %v", rep, err)
		}
	})
}

// otherGateFails: the mutation also breaks another gate invariant.
func otherGateFails(rep ProdReport, name string) bool {
	return slices.ContainsFunc(rep.Results, func(r Result) bool { return r.Name != name && r.Status() == "FAIL" })
}

func TestProdSuite(t *testing.T) {
	prod, err := ProdSuite()
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]Invariant{}
	for _, inv := range prod.Invariants {
		have[inv.Name] = inv
	}
	for _, inv := range suite(t).Invariants {
		_, ok := have[inv.Name]
		if want := inv.Name != "queue_no_future_retry" && inv.Name != "bank_vector_indexes_lazy"; ok != want {
			t.Errorf("%s in the production set: %v, want %v", inv.Name, ok, want)
		}
	}
	for _, name := range []string{"chunks_index_dense", "queue_i9_parent_terminal"} {
		if have[name].Phase != PhaseAfterQuiescence {
			t.Errorf("%s runs before quiescence", name)
		}
	}
	if have["links_semantic_self_once"].Severity != Info || have["links_semantic_self_max_one"].Severity != Gate {
		t.Error("the self-link rule gates, or its upper bound does not")
	}
}

func TestProdSessionIsReadOnly(t *testing.T) {
	_, url := newDB(t, false)
	ctx := context.Background()
	conn, err := connectReadOnly(ctx, url, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	_, err = conn.Exec(ctx, "INSERT INTO banks (bank_id) VALUES ('w')")
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "25006" {
		t.Fatalf("INSERT outside a transaction: %v, want 25006", err)
	}
}

func TestProdCheckReportsAnUnreachableDatabase(t *testing.T) {
	start := time.Now()
	out := filepath.Join(t.TempDir(), "r.json")
	err := ProdCheck(context.Background(), ProdOptions{URL: "postgres://hindsight:secret@127.0.0.1:1/hindsight", Out: out, Wait: time.Second}, &bytes.Buffer{})
	if err == nil || errors.Is(err, ErrViolated) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) < time.Second {
		t.Error("did not wait for the database")
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var rep ProdReport
	if err := json.Unmarshal(b, &rep); err != nil || rep.OK || rep.Error == "" || strings.Contains(string(b), "secret") {
		t.Fatalf("%v %s", err, b)
	}
}
