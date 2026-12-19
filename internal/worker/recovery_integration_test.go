//go:build integration

package worker

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
)

const (
	killURLEnv    = "HS_TEST_KILL_URL"
	killSchemaEnv = "HS_TEST_KILL_SCHEMA"
	killWorker    = "w-killed"
	killMarker    = "KILL-RUNNING retry_count="
)

func (e *terminalEnv) waitRow(id string, ok func(opRow) bool) opRow {
	e.t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		r := e.row(id)
		if ok(r) {
			return r
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("row %s stuck at %+v", id, r)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (e *terminalEnv) errorMessage(id string) string {
	e.t.Helper()
	c, err := e.db.Acquire(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer c.Release()
	var msg *string
	if err := c.QueryRow(e.ctx, `SELECT error_message FROM `+e.table+` WHERE operation_id = $1`, id).Scan(&msg); err != nil {
		e.t.Fatal(err)
	}
	if msg == nil {
		return ""
	}
	return *msg
}

// startKilledWorker starts a worker process with id w-killed that claims the row and blocks in it;
// it returns once the executor runs, with the retry_count the task carries, or -1 when killAfter
// elapses without a claim.
func startKilledWorker(t *testing.T, url, schemaName string, killAfter time.Duration) (int, func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperKilledWorker$", "-test.v", "-test.count=1")
	cmd.Env = append(os.Environ(), killURLEnv+"="+url, killSchemaEnv+"="+schemaName)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	kill := func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	got := make(chan int, 1)
	go func() {
		s := bufio.NewScanner(out)
		for s.Scan() {
			if rest, ok := strings.CutPrefix(s.Text(), killMarker); ok {
				var n int
				fmt.Sscan(rest, &n)
				got <- n
			}
		}
	}()
	select {
	case n := <-got:
		return n, kill
	case <-time.After(killAfter):
		return -1, kill
	}
}

// TestRecoveryAfterKill: a worker killed with SIGKILL mid-task leaves its row processing; each
// restart under the same id puts it back to pending with retry_count+1 and runs it again, and the
// restart that finds it at retry_count 3 fails it (the cap is 3 whatever WORKER_MAX_RETRIES says).
func TestRecoveryAfterKill(t *testing.T) {
	const schemaName = "worker_recovery_kill_it"
	e := newTerminalEnv(t, dbtest.URL(t), schemaName)
	id := e.insert("pending", "")

	for want := 0; want <= 3; want++ {
		got, kill := startKilledWorker(t, e.url, schemaName, 2*time.Minute)
		kill()
		if got != want {
			t.Fatalf("run %d: the task ran with retry_count %d, want %d", want+1, got, want)
		}
		if r := e.row(id); r.status != "processing" || r.worker != killWorker || r.retries != want {
			t.Fatalf("after kill %d the row is %+v", want+1, r)
		}
	}
	_, kill := startKilledWorker(t, e.url, schemaName, 0)
	r := e.waitRow(id, func(r opRow) bool { return r.status != "processing" })
	kill()
	if r.status != "failed" || r.worker != "" || r.retries != 3 {
		t.Fatalf("after the fourth kill recovery left %+v, want failed with retry_count 3", r)
	}
	if msg := e.errorMessage(id); msg != "exceeded max recovery attempts (retry_count >= 3)" {
		t.Fatalf("error_message = %q", msg)
	}
}

// TestHelperKilledWorker is the worker process of TestRecoveryAfterKill.
func TestHelperKilledWorker(t *testing.T) {
	dbURL, schemaName := os.Getenv(killURLEnv), os.Getenv(killSchemaEnv)
	if dbURL == "" {
		t.Skip("runs as the worker process of TestRecoveryAfterKill")
	}
	ctx := context.Background()
	db, err := pool.Open(ctx, pool.Options{URL: dbURL, MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	p := &Poller{Pool: db, Clock: clock.Real{}, WorkerID: killWorker, Schema: schemaName, PollInterval: 20 * time.Millisecond,
		MaxSlots: 1, Execute: func(ctx context.Context, task *Task) error {
			fmt.Printf("%s%d\n", killMarker, task.RetryCount)
			<-ctx.Done()
			select {}
		}}
	_ = p.Run(ctx)
}

// TestRecoveryLeavesOtherWorkerRows: a restart under another id neither recovers nor claims the
// row a dead worker holds (no stale-claim reclaim, F5).
func TestRecoveryLeavesOtherWorkerRows(t *testing.T) {
	const schemaName = "worker_recovery_other_it"
	e := newTerminalEnv(t, dbtest.URL(t), schemaName)
	id := e.insert("pending", "")
	got, kill := startKilledWorker(t, e.url, schemaName, 2*time.Minute)
	kill()
	if got != 0 {
		t.Fatalf("the task ran with retry_count %d", got)
	}

	ran := make(chan struct{}, 1)
	p := e.poller(nil)
	p.WorkerID, p.PollInterval, p.MaxSlots, p.Clock = "w-other", 20*time.Millisecond, 1, clock.Real{}
	p.Execute = func(context.Context, *Task) error { ran <- struct{}{}; return nil }
	ctx, stop := context.WithCancel(e.ctx)
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	time.Sleep(time.Second)
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	p.Shutdown(time.Second)
	select {
	case <-ran:
		t.Fatal("another worker ran the dead worker's row")
	default:
	}
	if r := e.row(id); r.status != "processing" || r.worker != killWorker || r.retries != 0 {
		t.Fatalf("the row is %+v, want processing under %s", r, killWorker)
	}
}

// TestRecoveryReconcilesParents: startup recovery finishes payload-less batch parents whose
// children are all completed or failed, fails a parent without children, and leaves one with a
// cancelled child pending (F11), as it leaves one with a live child.
func TestRecoveryReconcilesParents(t *testing.T) {
	const schemaName = "worker_recovery_parents_it"
	e := newTerminalEnv(t, dbtest.URL(t), schemaName)
	parent := func(children ...string) string {
		id := e.insertRow("pending", "batch_retain", nil, `{}`)
		for _, s := range children {
			child := e.insertRow(s, "retain", nil, `{"parent_operation_id": "`+id+`"}`)
			if s == "failed" {
				e.exec(`UPDATE `+e.table+` SET error_message = 'child broke' WHERE operation_id = $1`, child)
			}
		}
		return id
	}
	cancelledChild := parent("completed", "cancelled")
	allCompleted := parent("completed", "completed")
	oneFailed := parent("completed", "failed")
	orphan := parent()
	live := parent("completed", "pending")

	p := e.poller(nil)
	p.recover(e.ctx, time.Now().UTC().Add(time.Hour))

	for id, want := range map[string]string{cancelledChild: "pending", allCompleted: "completed", oneFailed: "failed", orphan: "failed", live: "pending"} {
		if r := e.row(id); r.status != want {
			t.Errorf("parent %s is %s, want %s", id, r.status, want)
		}
	}
	if msg := e.errorMessage(orphan); !strings.HasPrefix(msg, "orphaned batch_retain parent: no child sub-batches were persisted") {
		t.Errorf("orphan error_message = %q", msg)
	}
}

type shutdownCase struct {
	e      *terminalEnv
	p      *Poller
	id     string
	stop   context.CancelFunc
	done   chan error
	unlock chan struct{}
}

// startBlocked claims one pending row with a worker whose executor blocks: until its context is
// cancelled, or, with ignoreCancel, until the test ends.
func startBlocked(t *testing.T, schemaName string, retries int, ignoreCancel bool) *shutdownCase {
	t.Helper()
	e := newTerminalEnv(t, dbtest.URL(t), schemaName)
	c := &shutdownCase{e: e, id: e.insert("pending", ""), done: make(chan error, 1), unlock: make(chan struct{})}
	t.Cleanup(func() { close(c.unlock) })
	if retries > 0 {
		e.exec(`UPDATE `+e.table+` SET retry_count = $2 WHERE operation_id = $1`, c.id, retries)
	}
	started := make(chan struct{}, 1)
	c.p = e.poller(nil)
	c.p.WorkerID, c.p.PollInterval, c.p.MaxSlots, c.p.Clock = "w-release", 20*time.Millisecond, 1, clock.Real{}
	c.p.Execute = func(ctx context.Context, _ *Task) error {
		started <- struct{}{}
		if ignoreCancel {
			<-c.unlock
			return nil
		}
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, stop := context.WithCancel(e.ctx)
	c.stop = stop
	go func() { c.done <- c.p.Run(ctx) }()
	select {
	case <-started:
	case <-time.After(30 * time.Second):
		t.Fatal("the row was never claimed")
	}
	return c
}

func (c *shutdownCase) stopClaiming(t *testing.T) {
	t.Helper()
	c.stop()
	if err := <-c.done; err != nil {
		t.Fatal(err)
	}
}

// TestShutdownReleasesCancelledTask: a task still running when the drain ends is cancelled and
// its row goes back to pending; a signalled stop spends no retry (upstream #7060).
func TestShutdownReleasesCancelledTask(t *testing.T) {
	c := startBlocked(t, "worker_shutdown_release_it", 0, false)
	c.stopClaiming(t)
	c.p.Shutdown(100 * time.Millisecond)
	if r := c.e.row(c.id); r.status != "pending" || r.worker != "" || r.retries != 0 {
		t.Fatalf("after shutdown the row is %+v, want pending with retry_count 0", r)
	}
}

// stopAtRetryCount stops a worker running one blocked task at retries, on a signal or, with
// selfExit, the way a terminal write that never landed stops it.
func stopAtRetryCount(t *testing.T, schemaName string, retries int, selfExit bool) *shutdownCase {
	t.Helper()
	c := startBlocked(t, schemaName, retries, false)
	c.p.SetMaxRetries(2)
	if selfExit {
		c.p.exitProcess = func() {}
		c.p.exitSelf()
	}
	c.stopClaiming(t)
	c.p.Shutdown(100 * time.Millisecond)
	return c
}

// TestShutdownSignalledStopHandsBackRowAtRetryBudget: an ordinary restart never fails work, even
// a row already at the retry limit.
func TestShutdownSignalledStopHandsBackRowAtRetryBudget(t *testing.T) {
	c := stopAtRetryCount(t, "worker_shutdown_signal_it", 2, false)
	if r := c.e.row(c.id); r.status != "pending" || r.worker != "" || r.retries != 2 {
		t.Fatalf("after shutdown the row is %+v, want pending with retry_count 2", r)
	}
}

// TestShutdownSelfExitCountsAgainstRetryBudget: a worker that stops itself over a task still
// charges it, as a crash would.
func TestShutdownSelfExitCountsAgainstRetryBudget(t *testing.T) {
	c := stopAtRetryCount(t, "worker_shutdown_selfexit_it", 0, true)
	if r := c.e.row(c.id); r.status != "pending" || r.retries != 1 {
		t.Fatalf("after shutdown the row is %+v, want pending with retry_count 1", r)
	}
}

// TestShutdownFailsRowOverRetryBudget: on a self-exit, a released row already at the cap is failed.
func TestShutdownFailsRowOverRetryBudget(t *testing.T) {
	c := stopAtRetryCount(t, "worker_shutdown_budget_it", 2, true)
	if r := c.e.row(c.id); r.status != "failed" || r.worker != "" {
		t.Fatalf("after shutdown the row is %+v, want failed", r)
	}
	if msg := c.e.errorMessage(c.id); msg != "exceeded max recovery attempts (retry_count >= 2)" {
		t.Fatalf("error_message = %q", msg)
	}
}

// TestShutdownDrainCountsFromBegin: the drain budget runs from the moment claiming stopped, not
// from the Shutdown call.
func TestShutdownDrainCountsFromBegin(t *testing.T) {
	c := startBlocked(t, "worker_shutdown_begin_it", 0, false)
	c.stopClaiming(t)
	if !c.p.IsShutdown() {
		t.Fatal("the cancelled run context did not begin the shutdown")
	}
	time.Sleep(2 * time.Second)
	t0 := time.Now()
	c.p.Shutdown(2 * time.Second)
	if d := time.Since(t0); d > 1500*time.Millisecond {
		t.Fatalf("Shutdown took %s: the drain restarted its clock", d)
	}
	if r := c.e.row(c.id); r.status != "pending" || r.worker != "" {
		t.Fatalf("after shutdown the row is %+v, want pending", r)
	}
}

// TestShutdownCancelWaitIsBounded: a task that ignores its cancellation holds the shutdown 5 s at
// most, then its row is released anyway.
func TestShutdownCancelWaitIsBounded(t *testing.T) {
	c := startBlocked(t, "worker_shutdown_bounded_it", 0, true)
	c.stopClaiming(t)
	t0 := time.Now()
	c.p.Shutdown(100 * time.Millisecond)
	if d := time.Since(t0); d < cancelDrainTimeout || d > cancelDrainTimeout+3*time.Second {
		t.Fatalf("Shutdown took %s, want about 100ms + %s", d, cancelDrainTimeout)
	}
	if r := c.e.row(c.id); r.status != "pending" || r.retries != 0 {
		t.Fatalf("after shutdown the row is %+v, want pending with retry_count 0", r)
	}
}

// TestShutdownKeepsFinishedAndForeignRows: a task done within the drain keeps its terminal state
// and costs no retry; a row of another worker is not touched.
func TestShutdownKeepsFinishedAndForeignRows(t *testing.T) {
	const schemaName = "worker_shutdown_keep_it"
	e := newTerminalEnv(t, dbtest.URL(t), schemaName)
	foreign := e.insert("pending", "")
	e.exec(`UPDATE `+e.table+` SET status = 'processing', worker_id = 'w-foreign', claimed_at = now() WHERE operation_id = $1`, foreign)
	id := e.insert("pending", "")
	p := e.poller(nil)
	p.WorkerID, p.PollInterval, p.MaxSlots, p.Clock = "w-release", 20*time.Millisecond, 1, clock.Real{}
	ctx, stop := context.WithCancel(e.ctx)
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	e.waitRow(id, func(r opRow) bool { return r.status == "completed" })
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	p.Shutdown(5 * time.Second)
	if r := e.row(id); r.status != "completed" || r.retries != 0 {
		t.Fatalf("finished row is %+v", r)
	}
	if r := e.row(foreign); r.status != "processing" || r.worker != "w-foreign" {
		t.Fatalf("foreign row is %+v", r)
	}

	idle := e.poller(nil)
	idle.WorkerID = "w-foreign"
	idle.Shutdown(100 * time.Millisecond)
	if r := e.row(foreign); r.status != "processing" {
		t.Fatalf("a worker that never claimed released %+v", r)
	}
}

type recordedLogs struct {
	mu   *sync.Mutex
	msgs *[]string
}

func (h recordedLogs) Enabled(context.Context, slog.Level) bool { return true }
func (h recordedLogs) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h recordedLogs) WithGroup(string) slog.Handler            { return h }
func (h recordedLogs) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	*h.msgs = append(*h.msgs, r.Level.String()+" "+r.Message)
	h.mu.Unlock()
	return nil
}

// captureLogs routes the default logger into a list until the test ends; the elapsed times
// in the lines are replaced by X.
func captureLogs(t *testing.T) func() []string {
	var mu sync.Mutex
	var msgs []string
	prev := slog.Default()
	slog.SetDefault(slog.New(recordedLogs{mu: &mu, msgs: &msgs}))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := make([]string, 0, len(msgs))
		for _, m := range msgs {
			if i := strings.Index(m, "elapsed="); i >= 0 {
				m = m[:i] + "elapsed=X"
			}
			if i := strings.Index(m, "schemas in "); i >= 0 {
				m = m[:i] + "schemas in X)"
			}
			out = append(out, m)
		}
		return out
	}
}

func TestRecoveryLogLines(t *testing.T) {
	const schemaName = "worker_recovery_logs_it"
	e := newTerminalEnv(t, dbtest.URL(t), schemaName)
	payload := `{"type": "retain"}`
	batch := e.insertRow("processing", "retain", &payload, `{"batch_id": "bt-1"}`)
	spent := e.insertRow("processing", "retain", &payload, `{}`)
	e.exec(`UPDATE `+e.table+` SET worker_id = 'w-terminal', retry_count = 3 WHERE operation_id = $1`, spent)
	e.insertRow("pending", "batch_retain", nil, `{}`)

	logs := captureLogs(t)
	e.poller(nil).recover(e.ctx, time.Now().UTC().Add(time.Hour))
	s := `"` + schemaName + `"`
	want := []string{
		"INFO Worker w-terminal recovering stale tasks across 1 schemas",
		"INFO Recovering batch operation: operation_id=" + batch + ", batch_id=bt-1, provider=openai",
		"INFO Batch operation " + batch + " reset to pending for re-processing",
		"WARN Worker w-terminal moved 1 tasks to 'failed' (exceeded 3 recovery attempts in schema " + s + ")",
		"INFO Worker w-terminal batch parent recovery in schema " + s + ": candidates=1, reconciled=1, elapsed=X",
		"WARN Worker w-terminal reconciled 1 stranded batch_retain parent(s) in schema " + s,
		"INFO Worker w-terminal recovered 1 stale tasks from previous run (1 schemas in X)",
	}
	if got := logs(); !slices.Equal(got, want) {
		t.Errorf("log lines:\n got %q\nwant %q", got, want)
	}

	logs = captureLogs(t)
	e.poller(nil).recover(e.ctx, time.Now().UTC().Add(time.Hour))
	want = []string{
		"INFO Worker w-terminal recovering stale tasks across 1 schemas",
		"DEBUG Worker w-terminal batch parent recovery in schema " + s + ": candidates=0, reconciled=0, elapsed=X",
		"INFO Worker w-terminal recovered 0 stale tasks from previous run (1 schemas in X)",
	}
	if got := logs(); !slices.Equal(got, want) {
		t.Errorf("second pass log lines:\n got %q\nwant %q", got, want)
	}
}

func TestRecoveryBatchMetadataShapes(t *testing.T) {
	const schemaName = "worker_recovery_batch_md_it"
	e := newTerminalEnv(t, dbtest.URL(t), schemaName)
	payload := `{"type": "retain"}`
	failed := `ERROR Failed to recover batch operations for schema "` + schemaName + `": `
	cases := []struct{ md, line string }{
		{`{"batch_id": {"a": [1, {"b": null}], "c": "it's"}, "batch_provider": 2.5}`,
			`, batch_id={'a': [1, {'b': None}], 'c': "it's"}, provider=2.5`},
		{`["batch_id"]`, failed + "'list' object has no attribute 'get'"},
		{`"batch_id"`, failed + "'str' object has no attribute 'get'"},
	}
	for _, c := range cases {
		id := e.insertRow("processing", "retain", &payload, c.md)
		logs := captureLogs(t)
		e.poller(nil).recover(e.ctx, time.Now().UTC().Add(time.Hour))
		if got := logs(); !slices.ContainsFunc(got, func(l string) bool { return strings.HasSuffix(l, c.line) }) {
			t.Errorf("metadata %s: no line ending in %q in %q", c.md, c.line, got)
		}
		e.exec(`DELETE FROM `+e.table+` WHERE operation_id = $1`, id)
	}
}
