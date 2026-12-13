package queue

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

// goldenArgs turns the golden's {"datetime": iso} arguments into the JSON a time.Time marshals to.
func goldenArgs(t *testing.T, v any) any {
	t.Helper()
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = goldenArgs(t, e)
		}
		return out
	case map[string]any:
		if s, ok := x["datetime"].(string); ok && len(x) == 1 {
			tm, err := time.Parse(time.RFC3339, s)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := json.Marshal(tm)
			var out any
			_ = json.Unmarshal(b, &out)
			return out
		}
	}
	return v
}

func TestGoldenSQLPruneTerminalOperations(t *testing.T) {
	want := loadGolden(t, "prune_terminal_operations")
	rec := &recorder{answers: []answer{{"SELECT candidate_operation.operation_id", []Row{{OperationID: goldenOp}, {OperationID: goldenOp2}}}}}
	cutoff := time.Date(2026, 3, 1, 9, 30, 0, 0, time.UTC)
	n, err := PruneTerminalOperations(context.Background(), rec, `"public".async_operations`, cutoff, 500)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("deleted %d from canned empty RETURNING rows, want 0", n)
	}
	if len(rec.calls) != len(want) {
		t.Fatalf("%d statements, golden has %d", len(rec.calls), len(want))
	}
	for i, w := range want {
		g := rec.calls[i]
		if g.Method != w.Method {
			t.Errorf("statement %d: %s, golden %s", i+1, g.Method, w.Method)
		}
		if collapse(g.SQL) != collapse(w.SQL) {
			t.Errorf("statement %d SQL:\n go     %s\n golden %s", i+1, collapse(g.SQL), collapse(w.SQL))
		}
		if wa := goldenArgs(t, w.Args); !reflect.DeepEqual(g.Args, wa) {
			t.Errorf("statement %d args: go %v, golden %v", i+1, g.Args, wa)
		}
	}
}

func TestPruneTerminalOperationsNoCandidates(t *testing.T) {
	rec := &recorder{}
	n, err := PruneTerminalOperations(context.Background(), rec, `"public".async_operations`, time.Unix(0, 0), 10)
	if err != nil || n != 0 || len(rec.calls) != 1 {
		t.Fatalf("n=%d err=%v calls=%d, want one candidate query and nothing else", n, err, len(rec.calls))
	}
}
