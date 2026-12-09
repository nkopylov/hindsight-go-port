package worker

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors/errspec"
)

const matrixGolden = "../../testdata/errors/dispatch_matrix.json"

var updateMatrix = flag.Bool("update-matrix", false, "rewrite the dispatch matrix golden from the Python oracle")

var matrixNow = time.Date(2026, 3, 14, 12, 0, 0, 0, time.UTC)

// Cell is one task type × error × state of the dispatch matrix, in the oracle's argument names.
type Cell struct {
	TaskType     string         `json:"task_type"`
	Error        *errspec.Spec  `json:"error"`
	RetryCount   int            `json:"retry_count"`
	HasOperation bool           `json:"has_operation"`
	OtherPending *string        `json:"other_pending,omitempty"`
	DeferCounts  map[string]int `json:"defer_counts,omitempty"`
	Uniform      float64        `json:"uniform"`
}

// CellResult is what the engine and then the worker did, as worker.dispatch reports it.
type CellResult struct {
	Engine      map[string]any `json:"engine"`
	EngineCalls [][]any        `json:"engine_calls"`
	PollerCalls [][]any        `json:"poller_calls"`
}

type recEffects struct {
	calls [][]any
	other string
}

func (r *recEffects) MarkFailed(_ context.Context, msg string) {
	r.calls = append(r.calls, []any{"mark_failed", msg})
}
func (r *recEffects) ConsolidationFailed(_ context.Context, msg string) {
	r.calls = append(r.calls, []any{"webhook", "consolidation.completed", "failed", msg})
}
func (r *recEffects) RefreshFailed(_ context.Context, _ error, msg string) {
	r.calls = append(r.calls, []any{"webhook", "mental_model.refreshed", "failed", msg})
}
func (r *recEffects) OtherPendingConsolidation(context.Context) string {
	r.calls = append(r.calls, []any{"find_other_pending"})
	return r.other
}
func (r *recEffects) MarkSuperseded(_ context.Context, by, msg string) {
	r.calls = append(r.calls, []any{"mark_superseded", by, msg})
}

func iso(t time.Time) string { return pyfmt.Isoformat(t.UTC()) }

func plain(m *pyjson.OrderedMap) any {
	if m == nil {
		return nil
	}
	out := map[string]any{}
	for _, k := range m.Keys() {
		v, _ := m.Get(k)
		out[k] = v
	}
	return out
}

// runCell is the Go side of a cell: tasks.Classify, then the worker's Classifier on what escaped.
func runCell(t testing.TB, c Cell) CellResult {
	t.Helper()
	var err error
	if c.Error != nil {
		var berr error
		if err, berr = errspec.Build(*c.Error); berr != nil {
			t.Fatalf("%+v: %v", c, berr)
		}
	}
	fx := &recEffects{calls: [][]any{}}
	if c.OtherPending != nil {
		fx.other = *c.OtherPending
	}
	res := CellResult{EngineCalls: [][]any{}, PollerCalls: [][]any{}}
	var out error
	if err == nil {
		if c.HasOperation && c.TaskType != "file_convert_retain" {
			fx.calls = append(fx.calls, []any{"mark_completed"})
		}
	} else {
		out = tasks.Classify(context.Background(), tasks.Task{Type: c.TaskType, BankID: "bank-a", HasOperation: c.HasOperation,
			RetryCount: c.RetryCount, MaxRetries: 3, RetryBackoff: 60 * time.Second, Now: matrixNow}, err, fx)
	}
	res.EngineCalls = fx.calls
	switch o := out.(type) {
	case nil:
		res.Engine = map[string]any{"kind": "return"}
	case *tasks.RetryTaskAt:
		res.Engine = map[string]any{"kind": "retry", "at": iso(o.At), "message": o.Msg}
	case *tasks.DeferOperation:
		res.Engine = map[string]any{"kind": "defer", "at": iso(o.At), "reason": o.Reason}
	default:
		res.Engine = map[string]any{"kind": "raise", "error": pyerrors.FormatTaskError(out)}
	}
	cl := Classifier{Now: matrixNow, BackpressureDefer: 120 * time.Second,
		Uniform: func(float64, float64) float64 { return c.Uniform },
		DeferCount: func(key string) int {
			res.PollerCalls = append(res.PollerCalls, []any{"defer_count", key})
			return c.DeferCounts[key]
		}}
	a := cl.Classify(context.Background(), c.TaskType, out)
	switch a.Kind {
	case ActionCompleted:
		res.PollerCalls = append(res.PollerCalls, []any{"completed"})
	case ActionDefer:
		res.PollerCalls = append(res.PollerCalls, []any{"defer", iso(a.At), a.Message, plain(a.Metadata)})
	case ActionRetry:
		res.PollerCalls = append(res.PollerCalls, []any{"retry", iso(a.At), a.Message})
	case ActionFailed:
		res.PollerCalls = append(res.PollerCalls, []any{"failed", a.Message})
		if a.NotifyStage != "" {
			res.PollerCalls = append(res.PollerCalls, []any{"notify", a.Message, a.NotifyStage})
		}
	}
	return res
}

func spec(cls, msg string) *errspec.Spec { return &errspec.Spec{Cls: cls, Msg: msg} }

func strp(s string) *string { return &s }

func boolp(b bool) *bool { return &b }

// matrixErrors are the error classes of the matrix, one of each branch of the classification.
func matrixErrors() []*errspec.Spec {
	at := "2026-03-14T13:00:00+00:00"
	return []*errspec.Spec{
		{Cls: "ProviderRateLimitResetError", Msg: "quota resets at 13:00", At: at},
		spec("EmbeddingsUnavailableError", "embeddings backend unavailable: Connection error."),
		{Cls: "RetryTaskAt", Msg: "handler asks for a retry", At: at},
		{Cls: "DeferOperation", Msg: "not yet", At: at},
		spec("BankDeletedError", "bank bank-a was deleted"),
		{Cls: "pg", Code: "HS503", Msg: "writes are shed: re-embedding"},
		{Cls: "pg", Code: "22000", Msg: "different vector dimensions 1536 and 384"},
		{Cls: "ValueError", Msg: "expected 1536 dimensions, not 384"},
		{Cls: "ValueError", Msg: "Embedding has the wrong Dimension: expected 1536"},
		{Cls: "RateLimitError", Status: 429, Msg: "Error code: 429 - Rate limit exceeded"},
		{Cls: "RuntimeError", Msg: "batch failed", Cause: &errspec.Spec{Cls: "RateLimitError", Status: 429, Msg: "Error code: 429"}},
		{Cls: "RuntimeError", Msg: "store write failed", Cause: spec("Exception", "fold behind by 12 segments")},
		{Cls: "RuntimeError", Msg: "store write failed", Context: spec("Exception", "StatusCode.UNAVAILABLE")},
		spec("InvalidRetainRequestError", "update_mode='append' requires a document_id"),
		{Cls: "pg", Code: "23505", Msg: "duplicate key value violates unique constraint \"pk\"", Detail: "Key (id)=(1) already exists."},
		{Cls: "pg", Code: "23503", Msg: "insert or update violates foreign key constraint \"fk\""},
		{Cls: "pg", Code: "23999", Msg: "unknown integrity code"},
		{Cls: "pg", Code: "40P01", Msg: "deadlock detected"},
		spec("ProviderContentPolicyError", "refused on content-policy grounds"),
		spec("ProviderAuthError", "credentials rejected"),
		{Cls: "AuthenticationError", Status: 401, Msg: "Error code: 401 - No auth credentials found"},
		{Cls: "PermissionDeniedError", Status: 403, Msg: "Error code: 403"},
		{Cls: "InternalServerError", Status: 500, Msg: "Error code: 500 - Internal Server Error"},
		{Cls: "APIConnectionError"},
		spec("ValueError", "bank_id is required for batch retain task"),
		spec("RuntimeError", "Fact extraction failed after 3 attempts"),
		{Cls: "TimeoutError"},
		spec("ConcurrentAppendConflict", "document doc-1 moved"),
		{Cls: "RuntimeError", Msg: "write lost", Cause: spec("StoreWriteConflict", "precondition failed")},
		{Cls: "MentalModelRefreshError", Msg: "validator rejected the document", Retryable: boolp(false)},
		{Cls: "MentalModelRefreshError", Msg: "no new facts", Retryable: boolp(true)},
		{Cls: "go-wrap", Msg: "insert units", Cause: &errspec.Spec{Cls: "pg", Code: "23505", Msg: "duplicate key"}},
		{Cls: "go-wrap", Msg: "retain", Cause: spec("ConcurrentAppendConflict", "moved")},
	}
}

var matrixTypes = []string{"batch_retain", "consolidation", "graph_maintenance", "refresh_mental_model",
	"knowledge_ingest", "file_convert_retain", "webhook_delivery"}

func matrixCells() []Cell {
	var cells []Cell
	for _, tt := range matrixTypes {
		cells = append(cells, Cell{TaskType: tt, HasOperation: true, Uniform: 1})
		for _, e := range matrixErrors() {
			for _, rc := range []int{0, 3} {
				cells = append(cells, Cell{TaskType: tt, Error: e, RetryCount: rc, HasOperation: true, Uniform: 0.75})
			}
		}
		cells = append(cells, Cell{TaskType: tt, Error: spec("RuntimeError", "boom"), RetryCount: 1, Uniform: 1})
	}
	shed := &errspec.Spec{Cls: "RuntimeError", Msg: "x", Cause: spec("Exception", "writes are shed")}
	for _, n := range []int{0, 179, 180, 500} {
		cells = append(cells, Cell{TaskType: "batch_retain", Error: shed, RetryCount: 0, HasOperation: true, Uniform: 1,
			DeferCounts: map[string]int{StoreBackpressureDefersKey: n}})
	}
	for _, n := range []int{0, 1, 7, 9, 40} {
		cells = append(cells,
			Cell{TaskType: "batch_retain", Error: spec("ConcurrentAppendConflict", "moved"), RetryCount: 3, HasOperation: true,
				Uniform: 1.3, DeferCounts: map[string]int{AppendConflictDefersKey: n}},
			Cell{TaskType: "knowledge_ingest", Error: &errspec.Spec{Cls: "RateLimitError", Status: 429, Msg: "Error code: 429"},
				HasOperation: true, Uniform: 0.6180339887, DeferCounts: map[string]int{RateLimitDefersKey: n}})
	}
	for _, rc := range []int{0, 1, 5, 8, 9, 10, 40} {
		cells = append(cells, Cell{TaskType: "consolidation", Error: spec("RuntimeError", "LLM down"), RetryCount: rc,
			HasOperation: true, Uniform: 1})
	}
	other := "00000000-0000-4000-8000-0000000000c2"
	for _, e := range []*errspec.Spec{spec("RuntimeError", "LLM down"), spec("ProviderAuthError", "bad key")} {
		cells = append(cells,
			Cell{TaskType: "consolidation", Error: e, RetryCount: 2, HasOperation: true, OtherPending: strp(other), Uniform: 1},
			Cell{TaskType: "consolidation", Error: e, RetryCount: 2, HasOperation: false, OtherPending: strp(other), Uniform: 1})
	}
	return cells
}

type goldenCell struct {
	Cell   Cell            `json:"cell"`
	Result json.RawMessage `json:"result"`
}

func normalize(t testing.TB, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestDispatchMatrix compares every cell with the outcome Python's _dispatch_task and the
// poller's _execute_task_inner gave for it (golden from the oracle, -update-matrix with HS_ORACLE=1).
func TestDispatchMatrix(t *testing.T) {
	data, err := os.ReadFile(matrixGolden)
	if err != nil {
		t.Fatal(err)
	}
	var golden []goldenCell
	if err := json.Unmarshal(data, &golden); err != nil {
		t.Fatal(err)
	}
	cells := matrixCells()
	if len(golden) != len(cells) {
		t.Fatalf("golden has %d cells, the matrix %d: regenerate with HS_ORACLE=1 -tags oracle -update-matrix", len(golden), len(cells))
	}
	for i, c := range cells {
		if !reflect.DeepEqual(normalize(t, c), normalize(t, golden[i].Cell)) {
			t.Fatalf("cell %d differs from the golden's: regenerate", i)
		}
		var want any
		if err := json.Unmarshal(golden[i].Result, &want); err != nil {
			t.Fatal(err)
		}
		if got := normalize(t, runCell(t, c)); !reflect.DeepEqual(got, want) {
			cj, _ := json.Marshal(c)
			gj, _ := json.Marshal(got)
			t.Errorf("cell %d %s\n go     %s\n python %s", i, cj, gj, golden[i].Result)
		}
	}
	t.Logf("%d cells", len(cells))
}

func TestTimedeltaSeconds(t *testing.T) {
	for _, c := range []struct {
		x    float64
		want time.Duration
	}{
		{0.5, 500 * time.Millisecond}, {1.0000005, time.Second + time.Microsecond}, {1.0000015, time.Second + time.Microsecond},
		{2.5e-7, 0}, {299.99999999, 300 * time.Second}, {19.5, 19500 * time.Millisecond},
	} {
		if got := TimedeltaSeconds(c.x); got != c.want {
			t.Errorf("TimedeltaSeconds(%v) = %v, want %v", c.x, got, c.want)
		}
	}
}

func TestCancelledWritesNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := Classifier{Now: matrixNow}
	if a := c.Classify(ctx, "batch_retain", context.Canceled); a.Kind != ActionNone {
		t.Errorf("cancelled run: %+v", a)
	}
	if a := c.Classify(context.Background(), "batch_retain", context.Canceled); a.Kind != ActionFailed {
		t.Errorf("canceled error without a cancelled run: %+v", a)
	}
}
