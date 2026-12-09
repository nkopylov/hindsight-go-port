package scenario

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
)

var parkedT0 = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)

func parkedQuiescer(db *pgx.Conn) *Quiescer {
	return &Quiescer{DB: db, Schema: "public", Now: func() (time.Time, error) { return parkedT0, nil },
		Poll: 50 * time.Millisecond, Timeout: 1500 * time.Millisecond}
}

func insertOp(t *testing.T, db *pgx.Conn, status, payload string, retryAt *time.Time) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.Exec(ctx, bankSQL); err != nil {
		t.Fatal(err)
	}
	var p any
	if payload != "" {
		p = payload
	}
	if _, err := db.Exec(ctx, `INSERT INTO async_operations (bank_id, operation_type, status, task_payload, next_retry_at)
		VALUES ('b1', 'retain', $1, $2::jsonb, $3)`, status, p, retryAt); err != nil {
		t.Fatal(err)
	}
}

// TestParkedFutureRetryDoesNotBlock: pending rows with a next_retry_at after the clock, or without a
// task payload, are parked: the wait returns and lists them.
func TestParkedFutureRetryDoesNotBlock(t *testing.T) {
	db := newDB(t)
	future := parkedT0.Add(time.Minute)
	insertOp(t, db, "pending", `{"type": "retain"}`, &future)
	insertOp(t, db, "pending", "", nil)
	parked, err := parkedQuiescer(db).WaitParked(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(parked) != 2 || parked[0].NoPayload == parked[1].NoPayload {
		t.Fatalf("parked %+v, want the future-retry row and the payload-less row", parked)
	}
}

// TestParkedClaimableRowBlocks: a pending row a claim could take (ready by the frozen clock, with a
// payload) and a processing row keep the server from being parked.
func TestParkedClaimableRowBlocks(t *testing.T) {
	past := parkedT0.Add(-time.Second)
	for name, ins := range map[string]func(*testing.T, *pgx.Conn){
		"null-retry": func(t *testing.T, db *pgx.Conn) { insertOp(t, db, "pending", `{}`, nil) },
		"past-retry": func(t *testing.T, db *pgx.Conn) { insertOp(t, db, "pending", `{}`, &past) },
		"processing": func(t *testing.T, db *pgx.Conn) { insertOp(t, db, "processing", `{}`, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			db := newDB(t)
			ins(t, db)
			future := parkedT0.Add(time.Hour)
			insertOp(t, db, "pending", `{}`, &future)
			_, err := parkedQuiescer(db).WaitParked(context.Background(), false)
			if !errors.Is(err, ErrNotQuiescent) {
				t.Fatalf("want ErrNotQuiescent, got %v", err)
			}
		})
	}
}

// TestParkedStepThenAdvance: wait_until_parked returns with a future retry pending, writes it to
// parked.json, and a clock step after it lets the (fake) worker run the row.
func TestParkedStepThenAdvance(t *testing.T) {
	doc := `
t0: "2026-03-01 09:00:00"
steps:
  - name: enqueue
    http: {method: POST, path: /enqueue}
    quiesce: false
  - wait_until_parked:
  - advance_clock: {by: 2m}
`
	retryAt := parkedT0.Add(time.Minute)
	dir, err := runFake(t, doc, func(db *pgx.Conn, _ *Receiver, clockFile string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			_, _ = db.Exec(ctx, bankSQL)
			if _, err := db.Exec(ctx, `INSERT INTO async_operations (bank_id, operation_type, status, task_payload, next_retry_at, retry_count)
				VALUES ('b1', 'retain', 'pending', '{}', $1, 1)`, retryAt); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			go func() {
				ck, _ := clock.NewFile(clockFile)
				for range 400 {
					time.Sleep(25 * time.Millisecond)
					if now, err := ck.Read(); err == nil && now.After(retryAt) {
						_, _ = db.Exec(context.Background(), `UPDATE async_operations SET status = 'completed', next_retry_at = NULL`)
						return
					}
				}
			}()
			_, _ = w.Write([]byte(`{}`))
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "steps", "02-wait_until_parked", "parked.json"))
	if err != nil {
		t.Fatal(err)
	}
	var parked []Op
	if err := json.Unmarshal(raw, &parked); err != nil {
		t.Fatal(err)
	}
	if len(parked) != 1 || parked[0].RetryCount != 1 || !parked[0].NextRetryAt.Equal(retryAt) {
		t.Fatalf("parked.json %s", raw)
	}
}

// barrierServer is a fake server whose POST /append makes one chat request through the proxy in the
// background, as a worker would; GET /done says whether that request has been answered.
func barrierServer(proxyURL string) func(*pgx.Conn, *Receiver, string) http.Handler {
	return func(*pgx.Conn, *Receiver, string) http.Handler {
		var done atomic.Bool
		mux := http.NewServeMux()
		mux.HandleFunc("POST /append", func(w http.ResponseWriter, r *http.Request) {
			go func() {
				body := `{"model":"openai/gpt-6-luna","messages":[{"role":"system","content":"You extract facts."},` +
					`{"role":"user","content":"append"}],"max_completion_tokens":16000,"temperature":1}`
				resp, err := http.Post(proxyURL+"/v1/chat/completions", "application/json", strings.NewReader(body))
				if err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
				done.Store(true)
			}()
			_, _ = w.Write([]byte(`{}`))
		})
		mux.HandleFunc("GET /done", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]bool{"done": done.Load()})
		})
		return mux
	}
}

func newTestProxy(t *testing.T) (*replay.Proxy, string) {
	t.Helper()
	p, err := replay.New(replay.Options{Store: replay.Store{Root: t.TempDir(), Corpus: "synthetic"}, Mode: replay.ModeReplay})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(p.Handler())
	t.Cleanup(srv.Close)
	t.Cleanup(func() { _ = p.Close() }) // before srv.Close, which waits for held requests
	if err := p.StartSession("barrier", replay.ModeReplay); err != nil {
		t.Fatal(err)
	}
	return p, srv.URL
}

// The worker's request may reach the proxy after the next step was announced, so the rule matches
// the request body, not the step.
const barrierFaults = `
faults:
  - name: hold-append
    scope: llm
    match: '"content":"append"'
    hold: gate
`

// TestBarrierSteps: wait_held returns once the background request reaches the barrier, which does
// not answer it until the release step.
func TestBarrierSteps(t *testing.T) {
	doc := barrierFaults + `
steps:
  - name: append
    http: {method: POST, path: /append}
    quiesce: false
  - wait_held: gate
  - name: before
    http: {method: GET, path: /done}
  - release: gate
  - name: after
    http: {method: GET, path: /done}
`
	p, url := newTestProxy(t)
	dir, err := runFakeWith(t, doc, barrierServer(url), func(r *Runner) { r.Proxy = p })
	if err != nil {
		t.Fatal(err)
	}
	for step, want := range map[string]string{"03-before": `{"done":false}`, "05-after": `{"done":true}`} {
		raw, err := os.ReadFile(filepath.Join(dir, "steps", step, "exchange.json"))
		if err != nil {
			t.Fatal(err)
		}
		var ex struct{ Body json.RawMessage }
		if err := json.Unmarshal(raw, &ex); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(strings.Fields(string(ex.Body)), ""); got != want {
			t.Errorf("%s: body %s, want %s", step, got, want)
		}
	}
	held := 0
	for _, e := range p.Log() {
		if e.Held == "gate" {
			held++
		}
	}
	if held != 1 {
		t.Errorf("%d log entries passed barrier gate, want 1: %+v", held, p.Log())
	}
}

// TestBarrierHeldFailsWaitFast: a quiescence wait with a request held at a barrier fails at once.
func TestBarrierHeldFailsWaitFast(t *testing.T) {
	doc := barrierFaults + `
steps:
  - name: append
    http: {method: POST, path: /append}
`
	p, url := newTestProxy(t)
	_, err := runFakeWith(t, doc, barrierServer(url), func(r *Runner) { r.Proxy, r.Timeout = p, time.Hour })
	if !errors.Is(err, ErrBarrierHeld) {
		t.Fatalf("want ErrBarrierHeld, got %v", err)
	}
}

// TestParkedPastHeldRequest: wait_until_parked {held: true} counts a request held at a barrier as settled
// (a task whose wall-clock ceiling abandons the held call), so the barrier is released after the wait.
func TestParkedPastHeldRequest(t *testing.T) {
	doc := barrierFaults + `
steps:
  - name: append
    http: {method: POST, path: /append}
    quiesce: false
  - wait_held: gate
  - wait_until_parked: {held: true}
  - name: before
    http: {method: GET, path: /done}
  - release: gate
`
	p, url := newTestProxy(t)
	dir, err := runFakeWith(t, doc, barrierServer(url), func(r *Runner) { r.Proxy = p })
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "steps", "04-before", "exchange.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(strings.Fields(string(raw)), ""), `"done":false`) {
		t.Fatalf("before release: %s", raw)
	}
	if _, err := Parse([]byte("steps:\n  - wait_until_parked: {other: true}\n")); err == nil {
		t.Error("parsed an unknown wait_until_parked key")
	}
}

// TestWaitSQL: the wait returns once another session's commit makes the query true, and fails at its
// deadline when the query stays false.
func TestWaitSQL(t *testing.T) {
	db := newDB(t)
	ctx := context.Background()
	other, err := pgx.Connect(ctx, db.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close(ctx) }()
	done := make(chan error, 1)
	go func() {
		time.Sleep(200 * time.Millisecond)
		_, err := other.Exec(ctx, bankSQL)
		done <- err
	}()
	if err := waitSQL(ctx, db, "SELECT EXISTS (SELECT 1 FROM banks)", 20*time.Millisecond, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := waitSQL(ctx, db, "SELECT false", 20*time.Millisecond, 200*time.Millisecond); err == nil {
		t.Error("a query that stays false ended the wait without an error")
	}
}

// TestParseBarrierSteps: a rule's step label resolves to the full step name, and barrier steps must
// name a barrier of the rules.
func TestParseBarrierSteps(t *testing.T) {
	stepFaults := "faults:\n  - {name: hold-append, step: append, scope: llm, hold: gate}\n"
	sc, err := Parse([]byte(stepFaults + `
steps:
  - name: append
    http: {method: POST, path: /append}
  - wait_held: {name: gate, count: 2}
  - release: gate
`))
	if err != nil {
		t.Fatal(err)
	}
	if sc.Faults[0].Step != "01-append" || sc.Steps[1].Barrier.Count != 2 || sc.Steps[2].Barrier.Count != 1 {
		t.Fatalf("faults %+v steps %+v %+v", sc.Faults, sc.Steps[1].Barrier, sc.Steps[2].Barrier)
	}
	for _, bad := range []string{
		"steps:\n  - release: gate\n",
		stepFaults + "steps:\n  - name: other\n    http: {method: GET, path: /x}\n",
		barrierFaults + "steps:\n  - name: append\n    http: {method: GET, path: /x}\n  - release: {name: gate, count: 2}\n",
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("parsed %q", bad)
		}
	}
}
