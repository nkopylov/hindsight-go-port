//go:build integration

package queue

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const terminalSchema = "queue_terminal_it"

type sqlTracer struct {
	mu    sync.Mutex
	calls []statement
}

func (r *sqlTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	switch strings.ToLower(strings.TrimSpace(d.SQL)) {
	case "begin", "commit", "rollback":
		return ctx
	}
	args := make([]any, len(d.Args))
	for i, a := range d.Args {
		switch v := a.(type) {
		case time.Time:
			args[i] = map[string]any{"datetime": v.UTC().Format("2006-01-02T15:04:05") + "+00:00"}
		default:
			b, _ := json.Marshal(v)
			var x any
			_ = json.Unmarshal(b, &x)
			args[i] = x
		}
	}
	r.mu.Lock()
	r.calls = append(r.calls, statement{SQL: d.SQL, Args: args})
	r.mu.Unlock()
	return ctx
}

func (r *sqlTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *sqlTracer) take() []statement {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.calls
	r.calls = nil
	return out
}

// TestGoldenSQLTerminalWrites runs each terminal write on rows shaped like the golden's canned
// answers and compares every statement it sends, parent rollup included, with its golden.
func TestGoldenSQLTerminalWrites(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{terminalSchema}, Configured: terminalSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	direct, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(direct.Close)
	tr := &sqlTracer{}
	traced, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 0, MaxSize: 1, Tracer: tr})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(traced.Close)
	table := fq.TableExplicit("async_operations", terminalSchema)
	exec := func(q string, args ...any) {
		t.Helper()
		c, err := direct.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		if _, err := c.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	child := func(id, status, errMsg string) {
		exec(`INSERT INTO `+table+` (operation_id, bank_id, operation_type, status, error_message, task_payload, result_metadata)
			VALUES ($1, 'bank-a', 'retain', $2, NULLIF($3, ''), '{}'::jsonb, $4::jsonb)`,
			id, status, errMsg, `{"parent_operation_id": "`+goldenParent+`"}`)
	}
	setup := func(siblings ...[2]string) {
		exec(`DELETE FROM ` + table)
		exec(`INSERT INTO ` + fq.TableExplicit("banks", terminalSchema) + ` (bank_id) VALUES ('bank-a') ON CONFLICT DO NOTHING`)
		exec(`INSERT INTO `+table+` (operation_id, bank_id, operation_type, status) VALUES ($1, 'bank-a', 'batch_retain', 'pending')`, goldenParent)
		child(goldenOp.String(), "processing", "")
		for i, s := range siblings {
			child("00000000-0000-4000-8000-00000000010"+string(rune('0'+i)), s[0], s[1])
		}
	}
	t2 := time.Date(2026, 3, 2, 10, 45, 0, 0, time.UTC)
	retryMeta := pyjson.NewOrderedMap()
	retryMeta.Set("rate_limit_defer_count", int64(1))
	cases := []struct {
		name     string
		siblings [][2]string
		run      func() error
	}{
		{"mark_completed_parent_completed", [][2]string{{"completed", ""}}, func() error {
			return MarkCompleted(ctx, traced, table, goldenOp.String())
		}},
		{"mark_completed_parent_cancelled", [][2]string{{"cancelled", ""}}, func() error {
			return MarkCompleted(ctx, traced, table, goldenOp.String())
		}},
		{"mark_failed_parent_failed", [][2]string{{"failed", "boom"}, {"failed", "boom"}}, func() error {
			return MarkFailed(ctx, traced, table, goldenOp.String(), "RuntimeError: boom")
		}},
		{"schedule_retry", nil, func() error {
			return ScheduleRetry(ctx, traced, table, goldenOp.String(), t2, "RuntimeError: boom")
		}},
		{"defer_operation", nil, func() error {
			return Defer(ctx, traced, table, goldenOp.String(), t2, "rate limited", retryMeta)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			setup(c.siblings...)
			tr.take()
			if err := c.run(); err != nil {
				t.Fatal(err)
			}
			got := tr.take()
			want := loadGolden(t, c.name)
			if len(got) != len(want) {
				t.Fatalf("%d statements, golden has %d: %+v", len(got), len(want), got)
			}
			for i, w := range want {
				g := got[i]
				if c.name == "mark_failed_parent_failed" && i == 4 { // P2-FC-8
					w.SQL = strings.Replace(w.SQL, "updated_at = now()", "updated_at = now(), completed_at = now()", 1)
				}
				if gs, ws := collapse(strings.ReplaceAll(g.SQL, table, "async_operations")), collapse(w.SQL); gs != ws {
					t.Errorf("statement %d SQL:\n go     %s\n golden %s", i+1, gs, ws)
				}
				if !reflect.DeepEqual(g.Args, w.Args) {
					t.Errorf("statement %d args: go %v, golden %v", i+1, g.Args, w.Args)
				}
			}
		})
	}
	t.Run("operations_table_dropped", func(t *testing.T) {
		tr.take()
		if err := ProbeOperationsTable(ctx, traced, table); err != nil {
			t.Fatal(err)
		}
		got := tr.take()
		want := loadGolden(t, "operations_table_dropped")
		if len(got) != 1 || collapse(strings.ReplaceAll(got[0].SQL, table, `"tenant_a".async_operations`)) != collapse(want[0].SQL) {
			t.Fatalf("probe sent %+v, golden %+v", got, want)
		}
	})
}

const goldenParent = "00000000-0000-4000-8000-0000000000aa"
