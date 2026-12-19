package scenario

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/harness/dump"
	"github.com/nkopylov/hindsight-go-port/internal/harness/invariants"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
)

const schemaFile = "../../../docs/research/03-schema-public-1.3.0-dim1536.sql"

var (
	pg     *pgctl.Server
	pgSkip string
	dbSeq  int
)

func TestMain(m *testing.M) { os.Exit(runMain(m)) }

func runMain(m *testing.M) int {
	bin, err := pgctl.FindBinDir()
	if err != nil {
		pgSkip = err.Error()
		return m.Run()
	}
	dir, err := os.MkdirTemp("", "scenario-test-")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	port, err := pgctl.FreePort()
	if err != nil {
		panic(err)
	}
	conf, _ := filepath.Abs("../../../harness/pg/postgresql.exact.conf")
	cfg := pgctl.Config{BinDir: bin, DataDir: filepath.Join(dir, "data"), ConfFile: conf, Port: port, LogPath: filepath.Join(dir, "pg.log")}
	ctx := context.Background()
	if err := pgctl.Initdb(ctx, cfg); err != nil {
		panic(err)
	}
	if pg, err = pgctl.Start(ctx, cfg); err != nil {
		panic(err)
	}
	defer func() { _ = pg.Stop() }()
	return m.Run()
}

// newDB creates a database with the 1.3.0 schema of research note 03, migrated with the port's chain.
func newDB(t *testing.T) *pgx.Conn {
	t.Helper()
	if pg == nil {
		t.Skip(pgSkip)
	}
	ctx := context.Background()
	dbSeq++
	name := fmt.Sprintf("scenario_%d", dbSeq)
	admin, err := pgx.Connect(ctx, pg.URL("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	ddl, err := os.ReadFile(schemaFile)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, pg.URL(name))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, string(ddl)+";\nINSERT INTO public.alembic_version VALUES ('kbtok1a2b3c4')"); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close(ctx)
	if _, err := schema.Startup(ctx, pg.URL(name), schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	if conn, err = pgx.Connect(ctx, pg.URL(name)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	return conn
}

// fakeServer stands in for the server under test: an http.Handler with its own DB connection.
type fakeServer struct {
	srv     *httptest.Server
	handler http.Handler
	starts  int
}

func (f *fakeServer) Start(context.Context, map[string]string) (string, error) {
	f.starts++
	if f.srv == nil {
		f.srv = httptest.NewServer(f.handler)
	}
	return f.srv.URL, nil
}

func (f *fakeServer) Stop() error                        { return nil }
func (f *fakeServer) ClockChanged(context.Context) error { return nil }

func repoDumpConfig(t *testing.T) *dump.Config {
	t.Helper()
	cfg, err := dump.LoadConfig("../../../harness/dump/tables.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// runFake runs a scenario against handler on a fresh database and returns the run dir and error.
func runFake(t *testing.T, doc string, handler func(db *pgx.Conn, recv *Receiver, clockFile string) http.Handler) (string, error) {
	t.Helper()
	return runFakeClock(t, doc, handler, false)
}

func runFakeClock(t *testing.T, doc string, handler func(db *pgx.Conn, recv *Receiver, clockFile string) http.Handler, realClock bool) (string, error) {
	t.Helper()
	return runFakeWith(t, doc, handler, func(r *Runner) { r.RealClock = realClock })
}

func runFakeWith(t *testing.T, doc string, handler func(db *pgx.Conn, recv *Receiver, clockFile string) http.Handler, set func(*Runner)) (string, error) {
	t.Helper()
	db := newDB(t)
	sc, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	clockFile := filepath.Join(dir, "clock.txt")
	if err := clock.WriteFile(clockFile, sc.T0); err != nil {
		t.Fatal(err)
	}
	recv, err := StartReceiver()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = recv.Close() })
	// the handler writes through its own connection: the runner's is busy polling.
	hconn, err := pgx.Connect(context.Background(), db.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hconn.Close(context.Background()) })
	fs := &fakeServer{handler: handler(hconn, recv, clockFile)}
	t.Cleanup(func() {
		if fs.srv != nil {
			fs.srv.Close()
		}
	})
	r := &Runner{Scenario: sc, Dir: dir, DB: db, Schema: "public", ClockFile: clockFile, Server: fs,
		Receiver: recv, DumpConfig: repoDumpConfig(t), Timeout: 20 * time.Second}
	set(r)
	res, err := r.Run(context.Background())
	rf := &RunFile{Profile: "fake", Server: "fake", Mode: "none"}
	if res != nil {
		rf.Result = *res
	}
	if err != nil {
		rf.Error = err.Error()
	}
	if werr := writeJSON(filepath.Join(dir, "run.json"), rf); werr != nil {
		t.Fatal(werr)
	}
	return dir, err
}

// The test cluster runs on the real clock: rows that two runs compare carry fixed times.
const bankSQL = `INSERT INTO banks (bank_id, created_at, updated_at) VALUES ('b1', '2026-03-01 09:00:00+00', '2026-03-01 09:00:00+00')
	ON CONFLICT DO NOTHING`

// TestFutureRetryFailsFast: a pending row whose next_retry_at lies after the clock file never
// becomes ready under a frozen clock; the run must stop at once and name the operation (P0.8).
func TestFutureRetryFailsFast(t *testing.T) {
	doc := `
t0: "2026-03-01 09:00:00"
steps:
  - name: enqueue
    http: {method: POST, path: /enqueue}
`
	var start time.Time
	_, err := runFake(t, doc, func(db *pgx.Conn, _ *Receiver, _ string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			start = clock.MonoNow()
			if _, err := db.Exec(ctx, bankSQL); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			_, err := db.Exec(ctx, `INSERT INTO async_operations (bank_id, operation_type, status, retry_count, error_message,
				task_payload, next_retry_at) VALUES ('b1', 'consolidation', 'pending', 2, 'TimeoutError: upstream slow',
				'{"type": "consolidation"}', '2026-03-01 09:00:20+00')`)
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			_, _ = w.Write([]byte(`{"ok": true}`))
		})
	})
	elapsed := clock.Since(start)
	var fr *FutureRetryError
	if !errors.As(err, &fr) {
		t.Fatalf("want FutureRetryError, got %v", err)
	}
	msg := err.Error()
	for _, want := range []string{"operation=consolidation", "retry_count=2", "TimeoutError: upstream slow", "2026-03-01 09:00:20"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error lacks %q:\n%s", want, msg)
		}
	}
	if elapsed > 15*time.Second { // the quiescence timeout is 20 s
		t.Errorf("took %s, want < 15 s", elapsed)
	}
}

// TestAdvancePastRetry: advance_clock_past_retry waits until only future retries remain, moves the
// clock to max(next_retry_at)+1 s, and the run is quiescent once the (fake) worker runs the row.
func TestAdvancePastRetry(t *testing.T) {
	doc := `
t0: "2026-03-01 09:00:00"
steps:
  - name: enqueue
    http: {method: POST, path: /enqueue}
    quiesce: false
  - advance_clock_past_retry:
  - wait_quiescent:
`
	retryAt := time.Date(2026, 3, 1, 9, 5, 0, 500_000_000, time.UTC)
	dir, err := runFake(t, doc, func(db *pgx.Conn, _ *Receiver, clockFile string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			_, _ = db.Exec(ctx, bankSQL)
			_, err := db.Exec(ctx, `INSERT INTO async_operations (bank_id, operation_type, status, task_payload, next_retry_at)
				VALUES ('b1', 'consolidation', 'pending', '{}', $1)`, retryAt)
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			go func() { // the worker: runs the row once the clock file has passed next_retry_at
				ck, _ := clock.NewFile(clockFile)
				for range 200 {
					time.Sleep(50 * time.Millisecond)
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
	got, err := os.ReadFile(filepath.Join(dir, "clock.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != "2026-03-01 09:05:01.500000" {
		t.Errorf("clock file %q, want 2026-03-01 09:05:01.500000", got)
	}
}

// TestRealClockMode: in production mode clock steps are skipped, a pending row with a future
// next_retry_at is waited for instead of failing, and a status mismatch is recorded, not fatal.
func TestRealClockMode(t *testing.T) {
	doc := `
steps:
  - name: enqueue
    http: {method: POST, path: /enqueue, expect: 201}
  - advance_clock: {by: 3d}
  - advance_clock_past_retry:
  - wait_quiescent:
`
	dir, err := runFakeClock(t, doc, func(db *pgx.Conn, _ *Receiver, _ string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			_, _ = db.Exec(ctx, bankSQL)
			_, err := db.Exec(ctx, `INSERT INTO async_operations (bank_id, operation_type, status, task_payload, next_retry_at)
				VALUES ('b1', 'consolidation', 'pending', '{}', now() + interval '1 second')`)
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			go func() {
				time.Sleep(1500 * time.Millisecond)
				_, _ = db.Exec(context.Background(), `UPDATE async_operations SET status = 'completed', next_retry_at = NULL`)
			}()
			_, _ = w.Write([]byte(`{}`))
		})
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	rf, err := LoadRun(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rf.StatusMismatches) != 1 || !strings.Contains(rf.StatusMismatches[0], "status 200, want 201") {
		t.Errorf("status_mismatches = %q", rf.StatusMismatches)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "clock.txt")); strings.TrimSpace(string(got)) != "2026-03-01 09:00:00" {
		t.Errorf("clock file moved on the real clock: %q", got)
	}
}

// TestWebhookReceiver: a fake delivery is recorded under the step that caused it, normalised with
// the dump's labels (the receiver URL and a uuid.hex id included), and two runs compare equal.
func TestWebhookReceiver(t *testing.T) {
	doc := `
t0: "2026-03-01 09:00:00"
steps:
  - name: register
    http: {method: POST, path: /register, body: {url: "${webhook_url}"}}
  - name: fire
    http: {method: POST, path: /fire}
  - dump:
`
	handler := func(db *pgx.Conn, recv *Receiver, _ string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			switch r.URL.Path {
			case "/register":
				var body bytes.Buffer
				_, _ = body.ReadFrom(r.Body)
				_, _ = db.Exec(ctx, bankSQL)
				var id string
				err := db.QueryRow(ctx, `INSERT INTO webhooks (bank_id, url, event_types, created_at, updated_at)
					VALUES ('b1', $1, '{retain.completed}', '2026-03-01 09:00:00+00', '2026-03-01 09:00:00+00') RETURNING id::text`,
					recv.URL).Scan(&id)
				if err != nil {
					http.Error(w, err.Error(), 500)
					return
				}
				_, _ = fmt.Fprintf(w, `{"id": %q, "url": %q}`, id, recv.URL)
			case "/fire":
				var op string
				if err := db.QueryRow(ctx, `INSERT INTO async_operations (bank_id, operation_type, status, created_at, updated_at)
					VALUES ('b1', 'retain', 'completed', '2026-03-01 09:00:00+00', '2026-03-01 09:00:00+00') RETURNING replace(operation_id::text, '-', '')`).Scan(&op); err != nil {
					http.Error(w, err.Error(), 500)
					return
				}
				req, _ := http.NewRequest(http.MethodPost, recv.URL, strings.NewReader(
					`{"event":"retain.completed","operation_id":"`+op+`","event_id":"0b3c6f0e-8f53-4a0e-9d61-3f1d2f3c4b5a"}`))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-Hindsight-Event", "retain.completed")
				req.Header.Set("User-Agent", "not-recorded")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					http.Error(w, err.Error(), 500)
					return
				}
				_ = resp.Body.Close()
				_, _ = w.Write([]byte(`{"fired": true}`))
			}
		})
	}
	a, err := runFake(t, doc, handler)
	if err != nil {
		t.Fatal(err)
	}
	b, err := runFake(t, doc, handler)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := loadLines(filepath.Join(a, "steps", "02-fire", "webhooks.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 {
		t.Fatalf("%d deliveries in 02-fire, want 1", len(lines))
	}
	d := lines[0].(map[string]any)
	body := d["body"].(map[string]any)
	if !strings.HasPrefix(body["operation_id"].(string), "OP") || body["event_id"] != "U?1" {
		t.Errorf("delivery body not labelled: %v", body)
	}
	headers, _ := json.Marshal(d["headers"])
	if string(headers) != `[["content-type","application/json"],["x-hindsight-event","retain.completed"]]` {
		t.Errorf("headers %s", headers)
	}
	if raw := d["body_raw"]; raw != `{"event":"retain.completed","operation_id":"<id>","event_id":"<id>"}` {
		t.Errorf("body_raw %v", raw)
	}
	reg, err := loadExchange(filepath.Join(a, "steps", "01-register", "exchange.json"))
	if err != nil {
		t.Fatal(err)
	}
	if reg.NormBody.(map[string]any)["url"] != WebhookURLPlaceholder || reg.NormReq.(map[string]any)["url"] != WebhookURLPlaceholder {
		t.Errorf("receiver URL not replaced: %v / %v", reg.NormReq, reg.NormBody)
	}
	rep, err := Compare(a, b, repoDumpConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Identical {
		t.Errorf("two runs differ: %+v", rep.Diffs)
	}
}

// TestCompareDetectsDifferences: a changed status, response field and dump row are reported.
func TestCompareDetectsDifferences(t *testing.T) {
	doc := `
steps:
  - name: get
    http: {method: GET, path: /v}
  - name: put
    http: {method: PUT, path: /v}
  - dump:
`
	run := func(v string) string {
		dir, err := runFake(t, doc, func(db *pgx.Conn, _ *Receiver, _ string) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPut {
					if _, err := db.Exec(r.Context(), `INSERT INTO banks (bank_id, name) VALUES ('b1', $1)`, v); err != nil {
						http.Error(w, err.Error(), 500)
						return
					}
				}
				_, _ = fmt.Fprintf(w, `{"v": %q}`, v)
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	a, b := run("x"), run("y")
	rep, err := Compare(a, b, repoDumpConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	what := map[string]bool{}
	for _, d := range rep.Diffs {
		what[d.Step+"/"+d.What] = true
	}
	for _, want := range []string{"01-get/response", "02-put/response", "03-dump/dump", "final/dump"} {
		if !what[want] {
			t.Errorf("diff %s not reported; got %v", want, what)
		}
	}
	if rep.Identical {
		t.Error("identical despite differences")
	}
}

// TestCompareAcceptedStep: a step listed in accepted_steps is reported as accepted; other steps still differ.
func TestCompareAcceptedStep(t *testing.T) {
	doc := `
name: tie
steps:
  - name: get
    http: {method: GET, path: /v}
  - name: other
    http: {method: GET, path: /w}
`
	run := func(v, w string) string {
		dir, err := runFake(t, doc, func(*pgx.Conn, *Receiver, string) http.Handler {
			return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/w" {
					v = w
				}
				_, _ = fmt.Fprintf(rw, `{"v": %q}`, v)
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	cfg := repoDumpConfig(t)
	cfg.AcceptedSteps = []dump.AcceptedStep{{Scenario: "tie", Step: "01-get", What: "response", Reason: "test"}}
	rep, err := Compare(run("x", "same"), run("y", "same"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Identical || len(rep.Accepted) != 1 || rep.Accepted[0].Step != "01-get" {
		t.Errorf("identical %v, diffs %+v, accepted %+v", rep.Identical, rep.Diffs, rep.Accepted)
	}
	rep, err = Compare(run("x", "w1"), run("y", "w2"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Identical || len(rep.Diffs) != 1 || rep.Diffs[0].Step != "02-other" {
		t.Errorf("identical %v, diffs %+v", rep.Identical, rep.Diffs)
	}
}

func TestCheckInvariants(t *testing.T) {
	rep := invariants.Report{Results: []invariants.Result{
		{Name: "links_semantic_self_once", Severity: invariants.Gate, Rows: 10},
		{Name: "queue_i1", Severity: invariants.Gate},
	}}
	exp := map[string]string{"links_semantic_self_once": "H-20"}
	if err := checkInvariants(rep, nil); err == nil || !strings.Contains(err.Error(), "links_semantic_self_once") {
		t.Fatalf("unexpected violation: %v", err)
	}
	if err := checkInvariants(rep, exp); err != nil {
		t.Fatalf("expected violation: %v", err)
	}
	rep.Results[0].Rows = 0
	if err := checkInvariants(rep, exp); err == nil || !strings.Contains(err.Error(), "not seen") {
		t.Fatalf("stale expectation: %v", err)
	}
	if err := checkInvariants(rep, map[string]string{"no_such_invariant": "H-20"}); err == nil {
		t.Fatal("unknown invariant accepted")
	}
}

// TestHeldOperations: rows of a held type get HeldRetryAt on insert, so no worker claims them; they
// count as settled for quiescence, queue_no_future_retry and advance_clock_past_retry (H-37).
func TestHeldOperations(t *testing.T) {
	doc := `
t0: "2026-03-01 09:00:00"
steps:
  - name: enqueue
    http: {method: POST, path: /enqueue}
    quiesce: false
  - advance_clock_past_retry:
  - wait_quiescent:
  - invariants:
`
	suite, err := invariants.LoadSuite("../../../harness/sql")
	if err != nil {
		t.Fatal(err)
	}
	retryAt := time.Date(2026, 3, 1, 9, 5, 0, 0, time.UTC)
	var held *time.Time
	dir, err := runFakeWith(t, doc, func(db *pgx.Conn, _ *Receiver, clockFile string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			_, _ = db.Exec(ctx, bankSQL)
			if err := db.QueryRow(ctx, `INSERT INTO async_operations (bank_id, operation_type, status, task_payload)
				VALUES ('b1', 'consolidation', 'pending', '{}') RETURNING next_retry_at`).Scan(&held); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			if _, err := db.Exec(ctx, `INSERT INTO async_operations (bank_id, operation_type, status, task_payload, next_retry_at)
				VALUES ('b1', 'retain', 'pending', '{}', $1)`, retryAt); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			go func() {
				ck, _ := clock.NewFile(clockFile)
				for range 200 {
					time.Sleep(50 * time.Millisecond)
					if now, err := ck.Read(); err == nil && now.After(retryAt) {
						_, _ = db.Exec(context.Background(), `UPDATE async_operations SET status = 'completed', next_retry_at = NULL,
							completed_at = now() WHERE operation_type = 'retain'`)
						return
					}
				}
			}()
			_, _ = w.Write([]byte(`{}`))
		})
	}, func(r *Runner) { r.Held = []string{"consolidation"}; r.Invariants = suite })
	if err != nil {
		t.Fatal(err)
	}
	if held == nil || !held.Equal(HeldRetryAt) {
		t.Errorf("held row next_retry_at = %v, want %s", held, HeldRetryAt)
	}
	got, err := os.ReadFile(filepath.Join(dir, "clock.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != "2026-03-01 09:05:01" {
		t.Errorf("clock file %q, want 2026-03-01 09:05:01", got)
	}
}

// TestHeldOffByDefault: without Held no trigger is installed and an inserted row keeps NULL.
func TestHeldOffByDefault(t *testing.T) {
	doc := `
t0: "2026-03-01 09:00:00"
steps:
  - name: enqueue
    http: {method: POST, path: /enqueue}
    quiesce: false
`
	var next *time.Time
	_, err := runFake(t, doc, func(db *pgx.Conn, _ *Receiver, _ string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			_, _ = db.Exec(ctx, bankSQL)
			if err := db.QueryRow(ctx, `INSERT INTO async_operations (bank_id, operation_type, status, task_payload)
				VALUES ('b1', 'consolidation', 'completed', '{}') RETURNING next_retry_at`).Scan(&next); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if next != nil {
		t.Errorf("next_retry_at = %v, want NULL", next)
	}
}
