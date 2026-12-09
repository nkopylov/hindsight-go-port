//go:build integration

package worker

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/dburl"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/harness/invariants"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

type terminalEnv struct {
	t      *testing.T
	ctx    context.Context
	url    string
	db     *pool.Pool
	schema string
	table  string
}

func newTerminalEnv(t *testing.T, url, schemaName string) *terminalEnv {
	t.Helper()
	ctx := context.Background()
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{schemaName}, Configured: schemaName, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	db, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	e := &terminalEnv{t: t, ctx: ctx, url: url, db: db, schema: schemaName, table: fq.TableExplicit("async_operations", schemaName)}
	e.exec(`DELETE FROM ` + e.table)
	e.exec(`INSERT INTO ` + fq.TableExplicit("banks", schemaName) + ` (bank_id) VALUES ('b') ON CONFLICT DO NOTHING`)
	return e
}

func (e *terminalEnv) exec(q string, args ...any) {
	e.t.Helper()
	c, err := e.db.Acquire(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(e.ctx, q, args...); err != nil {
		e.t.Fatal(err)
	}
}

// insert adds an operation of bank b in status; parent, when set, makes it that batch's child.
func (e *terminalEnv) insert(status, parent string) string {
	e.t.Helper()
	payload, md := `{"type": "batch_retain"}`, `{}`
	if parent != "" {
		md = `{"parent_operation_id": "` + parent + `"}`
	}
	return e.insertRow(status, "retain", &payload, md)
}

func (e *terminalEnv) insertRow(status, opType string, payload *string, md string) string {
	e.t.Helper()
	c, err := e.db.Acquire(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer c.Release()
	var id string
	if err := c.QueryRow(e.ctx, `INSERT INTO `+e.table+` (bank_id, operation_type, status, task_payload, result_metadata)
		VALUES ('b', $1, $2, $3::jsonb, $4::jsonb) RETURNING operation_id::text`, opType, status, payload, md).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

type opRow struct {
	status, worker string
	retries        int
}

func (e *terminalEnv) row(id string) opRow {
	e.t.Helper()
	c, err := e.db.Acquire(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer c.Release()
	var r opRow
	var w *string
	if err := c.QueryRow(e.ctx, `SELECT status, worker_id, retry_count FROM `+e.table+` WHERE operation_id = $1`, id).Scan(&r.status, &w, &r.retries); err != nil {
		e.t.Fatal(err)
	}
	if w != nil {
		r.worker = *w
	}
	return r
}

func (e *terminalEnv) poller(err error) *Poller {
	return &Poller{Pool: e.db, Clock: clock.NewFixed(time.Date(2026, 3, 14, 12, 0, 0, 0, time.UTC)), WorkerID: "w-terminal",
		Schema: e.schema, BackpressureDefer: 120 * time.Second, Uniform: func(float64, float64) float64 { return 1 },
		Execute: func(context.Context, *Task) error { return err }}
}

func (e *terminalEnv) run(err error, id string, folded ...string) {
	e.t.Helper()
	payload := pyjson.NewOrderedMap()
	payload.Set("type", "batch_retain")
	e.poller(err).run(e.ctx, &Task{OperationID: id, OperationType: "retain", BankID: "b", Schema: e.schema, Payload: payload, Folded: folded})
}

// TestTerminalWritesKeepAllowedTransitions runs every terminal write of the worker, on its own,
// on folded members, under a batch parent and on a cancelled row, and after each one checks the
// status journal against the allowed transitions.
func TestTerminalWritesKeepAllowedTransitions(t *testing.T) {
	const schemaName = "worker_terminal_it"
	e := newTerminalEnv(t, dbtest.URL(t), schemaName)
	libpq, err := dburl.ToLibpqURL(e.url)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(e.ctx, libpq)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	suite, err := invariants.LoadSuite(filepath.Join(dbtest.RepoRoot(), "harness", "sql"))
	if err != nil {
		t.Fatal(err)
	}
	if err := invariants.InstallStatusLog(e.ctx, conn, suite); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(e.ctx, `DELETE FROM harness._status_log WHERE schema_name = $1`, schemaName); err != nil {
		t.Fatal(err)
	}
	check := `SELECT count(*) FROM (` + suite.StatusLog.SQL + `
) v WHERE schema_name = $1`
	violations := func() int {
		t.Helper()
		var n int
		if err := conn.QueryRow(e.ctx, check, schemaName).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	logged := func() int {
		t.Helper()
		var n int
		if err := conn.QueryRow(e.ctx, `SELECT count(*) FROM harness._status_log WHERE schema_name = $1`, schemaName).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	expect := func(step string, want map[string]string) {
		t.Helper()
		for id, status := range want {
			if got := e.row(id).status; got != status {
				t.Errorf("%s: %s is %s, want %s", step, id, got, status)
			}
		}
		if n := violations(); n != 0 {
			t.Fatalf("%s: %d disallowed transitions in the status journal", step, n)
		}
	}
	now := time.Date(2026, 3, 14, 12, 0, 0, 0, time.UTC)
	failures := []struct {
		name string
		err  error
		want string
	}{
		{"completed", nil, "completed"},
		{"failed", &pyerrors.Error{Class: "ValueError", Msg: "bad"}, "failed"},
		{"retry", &RetryAt{At: now.Add(time.Minute), Msg: "RuntimeError: x"}, "pending"},
		{"defer", &Defer{At: now.Add(time.Minute), Reason: "rate limited"}, "pending"},
		{"append conflict defer", &pipeline.ConcurrentAppendConflictError{Msg: "document moved"}, "pending"},
		{"store backpressure defer", &pyerrors.Error{Class: "RuntimeError", Msg: "writes are shed"}, "pending"},
		{"wall timeout", &WallTimeoutError{Message: "retain exceeded its wall-clock ceiling", Stage: "executor.batch_retain"}, "failed"},
	}
	for _, f := range failures {
		id := e.insert("processing", "")
		e.run(f.err, id)
		expect(f.name, map[string]string{id: f.want})

		cancelled := e.insert("cancelled", "")
		before := logged()
		e.run(f.err, cancelled)
		expect(f.name+" on a cancelled row", map[string]string{cancelled: "cancelled"})
		if after := logged(); after != before {
			t.Fatalf("%s on a cancelled row changed its status (%d journal rows)", f.name, after-before)
		}

		primary, a, b := e.insert("processing", ""), e.insert("processing", ""), e.insert("processing", "")
		e.run(f.err, primary, a, b)
		expect(f.name+" on a fold", map[string]string{primary: f.want, a: f.want, b: f.want})
	}

	for _, c := range []struct {
		name, sibling string
		err           error
		parent        string
	}{
		{"batch completed", "completed", nil, "completed"},
		{"batch failed", "completed", &pyerrors.Error{Class: "ValueError", Msg: "bad"}, "failed"},
		{"batch cancelled", "cancelled", nil, "cancelled"},
		{"batch with a child still pending", "pending", nil, "pending"},
	} {
		parent := e.insertRow("pending", "batch_retain", nil, `{}`)
		sibling := e.insert(c.sibling, parent)
		child := e.insert("processing", parent)
		e.run(c.err, child)
		want := "completed"
		if c.err != nil {
			want = "failed"
		}
		expect(c.name, map[string]string{parent: c.parent, sibling: c.sibling, child: want})
	}

	control := e.insert("cancelled", "")
	e.exec(`UPDATE `+e.table+` SET status = 'completed' WHERE operation_id = $1`, control)
	if n := violations(); n != 1 {
		t.Fatalf("the journal check found %d violations in a cancelled -> completed write, want 1", n)
	}
	if _, err := conn.Exec(e.ctx, `DELETE FROM harness._status_log WHERE schema_name = $1`, schemaName); err != nil {
		t.Fatal(err)
	}
}

// TestTerminalWriteDroppedSchema: a write that cannot land because the task's schema was dropped
// drops the task at once; a missing relation while the operations table is there is retried.
func TestTerminalWriteDroppedSchema(t *testing.T) {
	const schemaName = "worker_terminal_drop_it"
	e := newTerminalEnv(t, dbtest.URL(t), schemaName)
	id := e.insert("processing", "")

	p := e.poller(nil)
	v := &virtualTime{now: time.Unix(1000, 0)}
	v.install(p)
	fails := 1
	landed := p.writeTerminal(e.ctx, &Task{OperationID: id, Schema: schemaName}, "completed", func(string) error {
		if fails > 0 {
			fails--
			return fmt.Errorf("lookup: %w", &pgconn.PgError{Code: "42P01", Message: `relation "x" does not exist`})
		}
		return nil
	})
	if !landed || len(v.sleeps) != 1 || v.exits != 0 {
		t.Fatalf("missing relation elsewhere: landed %v, sleeps %v, exits %d", landed, v.sleeps, v.exits)
	}

	e.exec(`DROP SCHEMA "` + schemaName + `" CASCADE`)
	v = &virtualTime{now: time.Unix(1000, 0)}
	v.install(p)
	landed = p.writeTerminal(e.ctx, &Task{OperationID: id, Schema: schemaName}, "completed", func(id string) error {
		return queue.MarkCompleted(e.ctx, e.db, e.table, id)
	})
	if landed || len(v.sleeps) != 0 || v.exits != 0 {
		t.Fatalf("dropped schema: landed %v, sleeps %v, exits %d", landed, v.sleeps, v.exits)
	}
}

const (
	dbDownURLEnv    = "HS_WORKER_DBDOWN_URL"
	dbDownSchemaEnv = "HS_WORKER_DBDOWN_SCHEMA"
	dbDownWorker    = "w-dbdown"
	dbDownMarker    = "DBDOWN-STOPPED"
)

// TestTerminalWriteDatabaseDown: a worker process whose database goes away after a task ran keeps
// retrying the completion past the 300 s deadline, then stops itself through SIGTERM and exits; the
// row stays processing under its id, and a restart with the same id recovers and finishes it.
func TestTerminalWriteDatabaseDown(t *testing.T) {
	const schemaName = "worker_terminal_down_it"
	e := newTerminalEnv(t, dbtest.URL(t), schemaName)
	id := e.insert("pending", "")

	ctx, cancel := context.WithTimeout(e.ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHelperTerminalDatabaseDown$", "-test.v", "-test.count=1")
	cmd.Env = append(os.Environ(), dbDownURLEnv+"="+e.url, dbDownSchemaEnv+"="+schemaName)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("worker process: %v\n%s", err, out)
	}
	for _, want := range []string{"shutting worker " + dbDownWorker + " down so the task is recovered on restart", dbDownMarker + " virtual=271s"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("worker output lacks %q:\n%s", want, out)
		}
	}
	if r := e.row(id); r.status != "processing" || r.worker != dbDownWorker || r.retries != 0 {
		t.Fatalf("after the stop the row is %+v, want processing under %s", r, dbDownWorker)
	}

	seen := make(chan int, 1)
	p := e.poller(nil)
	p.WorkerID, p.PollInterval, p.MaxSlots = dbDownWorker, 50*time.Millisecond, 1
	p.Clock = clock.Real{}
	p.Execute = func(_ context.Context, task *Task) error {
		select {
		case seen <- task.RetryCount:
		default:
		}
		return nil
	}
	runCtx, stop := context.WithCancel(e.ctx)
	done := make(chan error, 1)
	go func() { done <- p.Run(runCtx) }()
	deadline := time.Now().Add(30 * time.Second)
	for e.row(id).status != "completed" {
		if time.Now().After(deadline) {
			t.Fatalf("the restarted worker did not finish the row: %+v", e.row(id))
		}
		time.Sleep(50 * time.Millisecond)
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	p.Shutdown(time.Second)
	if r := e.row(id); r.retries != 1 || <-seen != 1 {
		t.Fatalf("recovered row %+v, want retry_count 1", r)
	}
}

// TestHelperTerminalDatabaseDown is the worker process of TestTerminalWriteDatabaseDown.
func TestHelperTerminalDatabaseDown(t *testing.T) {
	dbURL, schemaName := os.Getenv(dbDownURLEnv), os.Getenv(dbDownSchemaEnv)
	if dbURL == "" {
		t.Skip("runs as the worker process of TestTerminalWriteDatabaseDown")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	proxy := startProxy(t, dbURL)
	db, err := pool.Open(ctx, pool.Options{URL: proxy.url, MinSize: 0, MaxSize: 2, AcquireTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	v := &virtualTime{now: time.Unix(1000, 0)}
	p := &Poller{Pool: db, Clock: clock.Real{}, WorkerID: dbDownWorker, Schema: schemaName, PollInterval: 50 * time.Millisecond,
		MaxSlots: 1, BackpressureDefer: 120 * time.Second,
		Execute: func(context.Context, *Task) error {
			proxy.cut()
			return nil
		}}
	p.monoNow = func() time.Time { return v.now }
	p.sleep = func(_ context.Context, d time.Duration) { v.now = v.now.Add(d) }
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	select {
	case <-ctx.Done():
	case <-time.After(90 * time.Second):
		t.Fatal("the worker never stopped itself")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	p.Shutdown(time.Second)
	fmt.Printf("%s virtual=%.0fs\n", dbDownMarker, v.now.Sub(time.Unix(1000, 0)).Seconds())
}

type tcpProxy struct {
	url   string
	ln    net.Listener
	mu    sync.Mutex
	conns []net.Conn
	down  bool
}

// startProxy forwards a local port to the database of dbURL until cut.
func startProxy(t *testing.T, dbURL string) *tcpProxy {
	t.Helper()
	libpq, err := dburl.ToLibpqURL(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(libpq)
	if err != nil || u.Host == "" {
		t.Fatalf("database URL %q has no host", libpq)
	}
	target := u.Host
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	u.Host = ln.Addr().String()
	p := &tcpProxy{url: u.String(), ln: ln}
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", target)
			if err != nil {
				_ = in.Close()
				continue
			}
			p.mu.Lock()
			if p.down {
				p.mu.Unlock()
				_ = in.Close()
				_ = out.Close()
				continue
			}
			p.conns = append(p.conns, in, out)
			p.mu.Unlock()
			go func() { _, _ = io.Copy(out, in); _ = out.Close() }()
			go func() { _, _ = io.Copy(in, out); _ = in.Close() }()
		}
	}()
	t.Cleanup(p.cut)
	return p
}

func (p *tcpProxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down {
		return
	}
	p.down = true
	_ = p.ln.Close()
	for _, c := range p.conns {
		_ = c.Close()
	}
}
