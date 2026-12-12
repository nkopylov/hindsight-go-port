package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nkopylov/hindsight-go-port/internal/config"
)

const phase4SQLDir = "../../testdata/sql/phase4"

var (
	goldenOp  = uuid.MustParse("00000000-0000-4000-8000-000000000001")
	goldenOp2 = uuid.MustParse("00000000-0000-4000-8000-000000000002")
)

type statement struct {
	Method string
	Args   any
	SQL    string
}

var statementHeader = regexp.MustCompile(`^-- statement (\d+) (\w+) (.*)$`)

func loadGolden(t *testing.T, name string) []statement {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(phase4SQLDir, name+".sql"))
	if err != nil {
		t.Fatal(err)
	}
	var out []statement
	var body []string
	flush := func() {
		if len(out) > 0 {
			out[len(out)-1].SQL = strings.Join(body, "\n")
		}
		body = nil
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if m := statementHeader.FindStringSubmatch(line); m != nil {
			flush()
			var args any
			if err := json.Unmarshal([]byte(m[3]), &args); err != nil {
				t.Fatalf("%s: args %q: %v", name, m[3], err)
			}
			out = append(out, statement{Method: m[2], Args: args})
			continue
		}
		if len(out) > 0 {
			body = append(body, line)
		}
	}
	flush()
	return out
}

var spaces = regexp.MustCompile(`\s+`)

func collapse(s string) string {
	return strings.TrimSpace(spaces.ReplaceAllString(strings.ReplaceAll(s, `"public".`, "public."), " "))
}

type answer struct {
	needle string
	rows   []Row
}

// recorder is a querier that records every statement and answers the first canned rows whose
// needle the SQL contains, each answer used once.
type recorder struct {
	calls   []statement
	answers []answer
}

func (r *recorder) record(method, sql string, args []any) {
	b, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		panic(err)
	}
	r.calls = append(r.calls, statement{Method: method, Args: v, SQL: sql})
}

func (r *recorder) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.record("fetch", sql, args)
	for i, a := range r.answers {
		if strings.Contains(sql, a.needle) {
			r.answers = append(r.answers[:i:i], r.answers[i+1:]...)
			return &cannedRows{rows: a.rows, i: -1}, nil
		}
	}
	return &cannedRows{i: -1}, nil
}

func (r *recorder) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	r.record("execute", sql, args)
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

type cannedRows struct {
	rows []Row
	i    int
}

func (c *cannedRows) Close()                                       {}
func (c *cannedRows) Err() error                                   { return nil }
func (c *cannedRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("SELECT") }
func (c *cannedRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (c *cannedRows) Values() ([]any, error)                       { return nil, nil }
func (c *cannedRows) RawValues() [][]byte                          { return nil }
func (c *cannedRows) Conn() *pgx.Conn                              { return nil }
func (c *cannedRows) TypeMap() *pgtype.Map                         { return nil }
func (c *cannedRows) Next() bool                                   { c.i++; return c.i < len(c.rows) }

func (c *cannedRows) Scan(dest ...any) error {
	r := c.rows[c.i]
	retry := r.RetryCount
	vals := []any{r.OperationID, r.OperationType, r.TaskPayload, &retry, r.SerializationKey, r.BankID, r.CreatedAt, r.tier}
	if len(dest) == 3 {
		vals = []any{r.OperationID, r.TaskPayload, &retry}
	}
	for i, d := range dest {
		reflect.ValueOf(d).Elem().Set(reflect.ValueOf(vals[i]))
	}
	return nil
}

func claimedRow(id uuid.UUID, opType string, tier int) Row {
	return Row{OperationID: id, OperationType: opType, TaskPayload: "{}", BankID: "bank-a",
		CreatedAt: time.Date(2026, 3, 14, 12, 0, 0, 0, time.UTC), tier: tier}
}

func TestGoldenSQLClaim(t *testing.T) {
	const table = "async_operations"
	ctx := context.Background()
	priority := config.BankPriority{{Pattern: "shadow-*", Priority: 1}, {Pattern: "prod-*", Priority: 10},
		{Pattern: "*", Priority: 5}, {Pattern: "vip-*", Priority: 10}}
	cases := []struct {
		name    string
		answers []answer
		run     func(q querier) error
	}{
		{"claim_reserved", nil, func(q querier) error { _, err := claimReserved(ctx, q, table, 2, "retain", nil); return err }},
		{"claim_shared", nil, func(q querier) error { _, err := claimShared(ctx, q, table, nil, 3, "", nil); return err }},
		{"claim_shared_excluding", nil, func(q querier) error {
			_, err := claimShared(ctx, q, table, []uuid.UUID{goldenOp}, 3, "bank-a", nil)
			return err
		}},
		{"claim_consolidation_plain", nil, func(q querier) error { _, err := claimConsolidationPlain(ctx, q, table, nil, 2); return err }},
		{"claim_consolidation_plain_excluding", nil, func(q querier) error {
			_, err := claimConsolidationPlain(ctx, q, table, []uuid.UUID{goldenOp}, 2)
			return err
		}},
		{"claim_consolidation_like", nil, func(q querier) error {
			_, err := claimConsolidationLike(ctx, q, table, nil, 2, []string{"prod-%", "vip-%"})
			return err
		}},
		{"claim_consolidation_like_excluding", nil, func(q querier) error {
			_, err := claimConsolidationLike(ctx, q, table, []uuid.UUID{goldenOp}, 2, []string{"prod-%"})
			return err
		}},
		{"claim_consolidation_not_like", nil, func(q querier) error {
			_, err := claimConsolidationNotLike(ctx, q, table, nil, 2, []string{"prod-%", "shadow-%"})
			return err
		}},
		{"claim_consolidation_not_like_excluding", nil, func(q querier) error {
			_, err := claimConsolidationNotLike(ctx, q, table, []uuid.UUID{goldenOp}, 2, []string{"prod-%"})
			return err
		}},
		{"claim_consolidation_not_like_bare", nil, func(q querier) error {
			_, err := claimConsolidationNotLike(ctx, q, table, nil, 2, nil)
			return err
		}},
		{"claim_tasks_pools",
			[]answer{{"o.operation_type = $1", []Row{claimedRow(goldenOp, "retain", 0)}}, {"WITH rot AS", []Row{claimedRow(goldenOp2, "retain", 1)}}},
			func(q querier) error {
				_, err := claimTasks(ctx, q, table, "worker-1", []Reservation{{"consolidation", 2}, {"retain", 1}}, 3, "", nil, nil)
				return err
			}},
		{"claim_tasks_priority", []answer{{"LIKE ANY", []Row{claimedRow(goldenOp, "consolidation", 0)}}}, func(q querier) error {
			_, err := claimTasks(ctx, q, table, "worker-1", []Reservation{{"consolidation", 2}}, 0, "", priority, nil)
			return err
		}},
		{"claim_tasks_priority_catch_all_only", nil, func(q querier) error {
			_, err := claimTasks(ctx, q, table, "worker-1", []Reservation{{"consolidation", 1}}, 0, "",
				config.BankPriority{{Pattern: "*", Priority: 3}}, nil)
			return err
		}},
		{"mark_operations_processing", nil, func(q querier) error {
			return markOperationsProcessing(ctx, q, table, "worker-1", []uuid.UUID{goldenOp, goldenOp2})
		}},
		{"fetch_foldable_retain_peers", nil, func(q querier) error {
			_, err := fetchFoldableRetainPeers(ctx, q, table, "bank-a", "doc:d1", 7)
			return err
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want := loadGolden(t, c.name)
			rec := &recorder{answers: c.answers}
			if err := c.run(rec); err != nil {
				t.Fatal(err)
			}
			if len(rec.calls) != len(want) {
				t.Fatalf("%d statements, golden has %d: %+v", len(rec.calls), len(want), rec.calls)
			}
			for i, w := range want {
				g := rec.calls[i]
				if g.Method != w.Method {
					t.Errorf("statement %d: %s, golden %s", i+1, g.Method, w.Method)
				}
				if collapse(g.SQL) != collapse(w.SQL) {
					t.Errorf("statement %d SQL:\n go     %s\n golden %s", i+1, collapse(g.SQL), collapse(w.SQL))
				}
				if !reflect.DeepEqual(g.Args, w.Args) {
					t.Errorf("statement %d args: go %s, golden %s", i+1, fmt.Sprint(g.Args), fmt.Sprint(w.Args))
				}
			}
		})
	}
}
