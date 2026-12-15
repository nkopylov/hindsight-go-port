package worker

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

// recordedRows stands in for the queue's terminal statements and keeps the order of the writes
// and of the wall-timeout notifications.
type recordedRows struct {
	mu       sync.Mutex
	events   []string
	messages []string
}

func (r *recordedRows) add(e string) {
	r.mu.Lock()
	r.events = append(r.events, e)
	r.mu.Unlock()
}

func (r *recordedRows) completed(context.Context, string) error { r.add("completed"); return nil }

func (r *recordedRows) failed(_ context.Context, _ string, msg string) error {
	r.mu.Lock()
	r.messages = append(r.messages, msg)
	r.mu.Unlock()
	r.add("failed")
	return nil
}

func (r *recordedRows) retry(context.Context, string, time.Time, string) error {
	r.add("retry")
	return nil
}

func (r *recordedRows) deferred(context.Context, string, time.Time, string, *pyjson.OrderedMap) error {
	r.add("deferred")
	return nil
}

func (r *recordedRows) count(e string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, x := range r.events {
		if x == e {
			n++
		}
	}
	return n
}

func (r *recordedRows) message(t *testing.T) string {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.messages) != 1 {
		t.Fatalf("%d failed writes, want 1 (events %v)", len(r.messages), r.events)
	}
	return r.messages[0]
}

type wallRun struct {
	p    *Poller
	clk  *clock.Fake
	rows *recordedRows
	task *Task
	done chan struct{}
}

func loadStatic(t *testing.T, env ...string) *config.StaticConfig {
	t.Helper()
	cfg, err := config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	return &cfg.Static
}

// startWall runs one task of taskType through the poller on a virtual monotonic clock.
func startWall(t *testing.T, env []string, taskType, schema string, exec func(context.Context, *Task) error,
	notify func(context.Context, *Task, string, string)) *wallRun {
	t.Helper()
	w := &wallRun{clk: clock.NewFake(time.Unix(1000, 0)), rows: &recordedRows{}, done: make(chan struct{})}
	w.p = &Poller{Clock: clock.NewFixed(time.Date(2026, 3, 14, 12, 0, 0, 0, time.UTC)), WorkerID: "w-test",
		Config: loadStatic(t, env...), Execute: exec, OnWallTimeout: notify, Uniform: NoJitter}
	w.p.timers, w.p.rows = w.clk, w.rows
	payload := pyjson.NewOrderedMap()
	payload.Set("type", taskType)
	payload.Set("operation_type", taskType)
	payload.Set("bank_id", "bank-1")
	w.task = &Task{OperationID: "op-1", OperationType: taskType, BankID: "bank-1", Schema: schema, Payload: payload}
	go func() {
		defer close(w.done)
		w.p.run(context.Background(), w.task)
	}()
	return w
}

func (w *wallRun) wait(t *testing.T) {
	t.Helper()
	select {
	case <-w.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the task never finished")
	}
}

// wedged blocks until its context is cancelled, telling started when it runs.
func wedged(started chan<- struct{}, cancelled *bool) func(context.Context, *Task) error {
	return func(ctx context.Context, _ *Task) error {
		started <- struct{}{}
		<-ctx.Done()
		*cancelled = true
		return ctx.Err()
	}
}

func TestWallTimeoutResolution(t *testing.T) {
	cases := []struct {
		name     string
		env      []string
		types    []string
		want     int
		bounded  bool
		envNamed string
	}{
		{"retain variants are bounded", []string{"HINDSIGHT_API_RETAIN_WALL_TIMEOUT=1800"},
			[]string{"retain", "batch_retain", "file_convert_retain"}, 1800, true, "HINDSIGHT_API_RETAIN_WALL_TIMEOUT"},
		{"zero disables", []string{"HINDSIGHT_API_RETAIN_WALL_TIMEOUT=0"}, []string{"batch_retain"}, 0, false, ""},
		{"consolidation is bounded", []string{"HINDSIGHT_API_CONSOLIDATION_WALL_TIMEOUT=7200"},
			[]string{"consolidation"}, 7200, true, "HINDSIGHT_API_CONSOLIDATION_WALL_TIMEOUT"},
		{"consolidation default is two hours", nil, []string{"consolidation"}, 7200, true, "HINDSIGHT_API_CONSOLIDATION_WALL_TIMEOUT"},
		{"zero disables consolidation", []string{"HINDSIGHT_API_CONSOLIDATION_WALL_TIMEOUT=0"}, []string{"consolidation"}, 0, false, ""},
		{"mental model refresh follows the reflect wall timeout", []string{"HINDSIGHT_API_REFLECT_WALL_TIMEOUT=240"},
			[]string{"refresh_mental_model"}, 240, true, "HINDSIGHT_API_REFLECT_WALL_TIMEOUT"},
		{"unknown task types are unbounded", nil, []string{"graph_maintenance", "reflect"}, 0, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := loadStatic(t, c.env...)
			for _, typ := range c.types {
				got, ceiling, ok := wallTimeoutFor(s, typ)
				if ok != c.bounded || (ok && (got != c.want || ceiling.envVar != c.envNamed)) {
					t.Errorf("%s: %d %v %q, want %d %v %q", typ, got, ok, ceiling.envVar, c.want, c.bounded, c.envNamed)
				}
			}
		})
	}
}

func TestWedgedRetainIsCancelledAndMarkedFailed(t *testing.T) {
	started, cancelled := make(chan struct{}), false
	w := startWall(t, []string{"HINDSIGHT_API_RETAIN_WALL_TIMEOUT=1"}, "batch_retain", "", wedged(started, &cancelled), nil)
	<-started
	w.clk.Advance(time.Second)
	w.wait(t)
	if !cancelled {
		t.Fatal("executor was not cancelled")
	}
	msg := w.rows.message(t)
	if w.rows.count("completed") != 0 || !strings.Contains(msg, "wall-clock limit") ||
		!strings.Contains(msg, "HINDSIGHT_API_RETAIN_WALL_TIMEOUT") {
		t.Fatalf("events %v, message %q", w.rows.events, msg)
	}
}

func TestWallTimeoutMessageIsPython(t *testing.T) {
	started, cancelled := make(chan struct{}), false
	exec := func(ctx context.Context, tk *Task) error {
		stage.Set(ctx, "llm.openrouter.retain_extract_facts.attempt=1/4.backoff")
		return wedged(started, &cancelled)(ctx, tk)
	}
	w := startWall(t, []string{"HINDSIGHT_API_RETAIN_WALL_TIMEOUT=2"}, "batch_retain", "", exec, nil)
	<-started
	w.clk.Advance(2 * time.Second)
	w.wait(t)
	const want = "Task exceeded the 2s wall-clock limit for 'batch_retain' " +
		"(stage=llm.openrouter.retain_extract_facts.attempt=1/4.backoff) and was cancelled. Raise " +
		"HINDSIGHT_API_RETAIN_WALL_TIMEOUT if this is a legitimately long operation, or set it to 0 to disable the limit."
	if msg := w.rows.message(t); msg != want {
		t.Fatalf("%q", msg)
	}
}

func TestFailureMessageCarriesTheStage(t *testing.T) {
	started, cancelled := make(chan struct{}), false
	exec := func(ctx context.Context, tk *Task) error {
		stage.Set(ctx, "llm.bedrock.retain_extract_facts+structured.queued")
		return wedged(started, &cancelled)(ctx, tk)
	}
	w := startWall(t, []string{"HINDSIGHT_API_RETAIN_WALL_TIMEOUT=1"}, "batch_retain", "", exec, nil)
	<-started
	w.clk.Advance(time.Second)
	w.wait(t)
	if msg := w.rows.message(t); !strings.Contains(msg, "llm.bedrock.retain_extract_facts+structured.queued") {
		t.Fatalf("%q", msg)
	}
}

func TestFastTaskIsUntouched(t *testing.T) {
	w := startWall(t, []string{"HINDSIGHT_API_RETAIN_WALL_TIMEOUT=60"}, "batch_retain", "",
		func(context.Context, *Task) error { return nil }, nil)
	w.wait(t)
	if !slices.Equal(w.rows.events, []string{"completed"}) {
		t.Fatalf("%v", w.rows.events)
	}
	if _, pending := w.clk.Next(); pending {
		t.Fatal("the ceiling's timer outlived the task")
	}
}

type timeoutError struct{ msg string }

func (e *timeoutError) Error() string   { return e.msg }
func (e *timeoutError) PyClass() string { return "TimeoutError" }

func TestInnerTimeoutIsNotReportedAsAWedge(t *testing.T) {
	w := startWall(t, []string{"HINDSIGHT_API_RETAIN_WALL_TIMEOUT=600"}, "batch_retain", "",
		func(context.Context, *Task) error { return &timeoutError{"statement timeout"} }, nil)
	w.wait(t)
	msg := w.rows.message(t)
	if strings.Contains(msg, "wall-clock limit") || !strings.Contains(msg, "statement timeout") {
		t.Fatalf("%q", msg)
	}
}

func TestUnboundedTypeIsNotCancelled(t *testing.T) {
	tick := make(chan struct{})
	exec := func(ctx context.Context, _ *Task) error {
		select {
		case <-tick:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	w := startWall(t, []string{"HINDSIGHT_API_RETAIN_WALL_TIMEOUT=1"}, "graph_maintenance", "", exec, nil)
	w.clk.Advance(5 * time.Second)
	tick <- struct{}{}
	w.wait(t)
	if !slices.Equal(w.rows.events, []string{"completed"}) {
		t.Fatalf("%v", w.rows.events)
	}
}

func TestWedgedConsolidationIsCancelledAndMarkedFailed(t *testing.T) {
	started, cancelled := make(chan struct{}), false
	w := startWall(t, []string{"HINDSIGHT_API_CONSOLIDATION_WALL_TIMEOUT=1"}, "consolidation", "", wedged(started, &cancelled), nil)
	<-started
	w.clk.Advance(time.Second)
	w.wait(t)
	msg := w.rows.message(t)
	if !cancelled || w.rows.count("completed") != 0 || !strings.Contains(msg, "made no progress") ||
		!strings.Contains(msg, "HINDSIGHT_API_CONSOLIDATION_WALL_TIMEOUT") {
		t.Fatalf("cancelled %v, events %v, message %q", cancelled, w.rows.events, msg)
	}
}

// batches is an executor that names stages on demand: each receive on tick is one "sleep" that
// ends with Set(name), acknowledged on ack. It ends when tick is closed or its context is done.
func batches(tick <-chan string, ack chan<- struct{}, cancelled *bool) func(context.Context, *Task) error {
	return func(ctx context.Context, _ *Task) error {
		for {
			select {
			case name, ok := <-tick:
				if !ok {
					return nil
				}
				stage.Set(ctx, name)
				ack <- struct{}{}
			case <-ctx.Done():
				*cancelled = true
				return ctx.Err()
			}
		}
	}
}

func TestCommittedBatchesPushTheDeadlineOut(t *testing.T) {
	tick, ack, cancelled := make(chan string), make(chan struct{}), false
	w := startWall(t, []string{"HINDSIGHT_API_CONSOLIDATION_WALL_TIMEOUT=1"}, "consolidation", "", batches(tick, ack, &cancelled), nil)
	waitNext(t, w.clk, w.clk.Now().Add(time.Second))
	for b := range 6 {
		w.clk.Advance(300 * time.Millisecond)
		tick <- "consolidation.llm_batch." + string(rune('0'+b))
		<-ack
	}
	close(tick)
	w.wait(t)
	if cancelled || !slices.Equal(w.rows.events, []string{"completed"}) {
		t.Fatalf("cancelled %v, events %v", cancelled, w.rows.events)
	}
}

func TestAJobThatStopsCommittingIsStillCancelled(t *testing.T) {
	tick, ack, cancelled := make(chan string), make(chan struct{}), false
	w := startWall(t, []string{"HINDSIGHT_API_CONSOLIDATION_WALL_TIMEOUT=1"}, "consolidation", "", batches(tick, ack, &cancelled), nil)
	waitNext(t, w.clk, w.clk.Now().Add(time.Second))
	for _, name := range []string{"consolidation.llm_batch.0", "consolidation.llm_batch.1"} {
		w.clk.Advance(300 * time.Millisecond)
		tick <- name
		<-ack
	}
	w.clk.Advance(999 * time.Millisecond)
	select {
	case <-w.done:
		t.Fatal("cancelled before a full ceiling passed since the last batch")
	default:
	}
	w.clk.Advance(time.Millisecond)
	w.wait(t)
	msg := w.rows.message(t)
	if !cancelled || !strings.Contains(msg, "made no progress") || !strings.Contains(msg, "consolidation.llm_batch.1") ||
		!strings.Contains(msg, "HINDSIGHT_API_CONSOLIDATION_WALL_TIMEOUT") {
		t.Fatalf("cancelled %v, message %q", cancelled, msg)
	}
}

func TestRetainCeilingStaysAbsolute(t *testing.T) {
	tick, ack, cancelled := make(chan string), make(chan struct{}), false
	w := startWall(t, []string{"HINDSIGHT_API_RETAIN_WALL_TIMEOUT=1"}, "batch_retain", "", batches(tick, ack, &cancelled), nil)
	waitNext(t, w.clk, w.clk.Now().Add(time.Second))
	for range 4 {
		w.clk.Advance(200 * time.Millisecond)
		tick <- "retain.facts.llm"
		<-ack
	}
	w.clk.Advance(200 * time.Millisecond)
	w.wait(t)
	msg := w.rows.message(t)
	if !cancelled || !strings.Contains(msg, "exceeded the") || strings.Contains(msg, "made no progress") {
		t.Fatalf("cancelled %v, message %q", cancelled, msg)
	}
}

func TestALateStageChangeDoesNotRaiseIntoEngineCode(t *testing.T) {
	started := make(chan struct{})
	exec := func(ctx context.Context, _ *Task) error {
		started <- struct{}{}
		<-ctx.Done()
		stage.Set(ctx, "consolidation.cleanup")
		return ctx.Err()
	}
	w := startWall(t, []string{"HINDSIGHT_API_CONSOLIDATION_WALL_TIMEOUT=1"}, "consolidation", "", exec, nil)
	<-started
	w.clk.Advance(time.Second)
	w.wait(t)
	if msg := w.rows.message(t); !strings.Contains(msg, "stage=consolidation.cleanup") {
		t.Fatalf("%q", msg)
	}
	if _, pending := w.clk.Next(); pending {
		t.Fatal("a late stage change re-armed the ceiling")
	}
}

type notification struct {
	schema, message, stage string
	taskType               string
}

func TestEngineIsToldAfterTheOperationIsFailed(t *testing.T) {
	started, cancelled := make(chan struct{}), false
	var w *wallRun
	var got []notification
	notify := func(_ context.Context, tk *Task, msg, stageName string) {
		w.rows.add("notified")
		got = append(got, notification{schema: tk.Schema, message: msg, stage: stageName, taskType: payloadString(tk, "type")})
	}
	w = startWall(t, []string{"HINDSIGHT_API_CONSOLIDATION_WALL_TIMEOUT=1"}, "consolidation", "tenant_x", wedged(started, &cancelled), notify)
	<-started
	w.clk.Advance(time.Second)
	w.wait(t)
	if !slices.Equal(w.rows.events, []string{"failed", "notified"}) || len(got) != 1 {
		t.Fatalf("events %v, notifications %v", w.rows.events, got)
	}
	n := got[0]
	if n.taskType != "consolidation" || n.schema != "tenant_x" || !strings.Contains(n.message, "wall-clock limit") ||
		!strings.Contains(n.message, n.stage) || n.stage != "executor.consolidation" {
		t.Fatalf("%+v", n)
	}
}

func TestNotificationIsNotFiredForOrdinaryFailures(t *testing.T) {
	notified := 0
	w := startWall(t, []string{"HINDSIGHT_API_CONSOLIDATION_WALL_TIMEOUT=600"}, "consolidation", "",
		func(context.Context, *Task) error { return errors.New("nope") },
		func(context.Context, *Task, string, string) { notified++ })
	w.wait(t)
	if w.rows.count("failed") != 1 || notified != 0 {
		t.Fatalf("events %v, notified %d", w.rows.events, notified)
	}
}

func TestAFailingNotificationDoesNotSwallowTheFailure(t *testing.T) {
	started, cancelled := make(chan struct{}), false
	notified := 0
	w := startWall(t, []string{"HINDSIGHT_API_CONSOLIDATION_WALL_TIMEOUT=1"}, "consolidation", "", wedged(started, &cancelled),
		func(context.Context, *Task, string, string) { notified++; panic("webhook down") })
	<-started
	w.clk.Advance(time.Second)
	w.wait(t)
	if w.rows.count("failed") != 1 || notified != 1 {
		t.Fatalf("events %v, notified %d", w.rows.events, notified)
	}
}

// queuedLLMCall is a task whose one LLM permit acquire queues behind a permit another operation
// holds: queued tells the test it is about to acquire, acquired that it holds the permit, and a
// receive on work ends the task.
func queuedLLMCall(permits *llm.Permits, queued, acquired, work chan struct{}) func(context.Context, *Task) error {
	return func(ctx context.Context, _ *Task) error {
		queued <- struct{}{}
		release, err := permits.Acquire(ctx, "refresh_mental_model")
		if err != nil {
			return err
		}
		defer release()
		acquired <- struct{}{}
		select {
		case <-work:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func heldPermits(t *testing.T) (*llm.Permits, func()) {
	t.Helper()
	permits, err := llm.NewPermits(&config.StaticConfig{LLMMaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	release, err := permits.Acquire(context.Background(), "other")
	if err != nil {
		t.Fatal(err)
	}
	return permits, release
}

// waitNext waits until the clock's earliest timer is due at want.
func waitNext(t *testing.T, clk *clock.Fake, want time.Time) {
	t.Helper()
	for range 2000 {
		if next, ok := clk.Next(); ok && next.Equal(want) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	next, _ := clk.Next()
	t.Fatalf("next timer at %v, want %v", next, want)
}

func TestARefreshQueuedPastItsLimitStillFinishes(t *testing.T) {
	permits, releaseHeld := heldPermits(t)
	queued, acquired, work := make(chan struct{}), make(chan struct{}), make(chan struct{})
	w := startWall(t, []string{"HINDSIGHT_API_REFLECT_WALL_TIMEOUT=1"}, "refresh_mental_model", "",
		queuedLLMCall(permits, queued, acquired, work), nil)
	start := w.clk.Now()
	<-queued
	waitNext(t, w.clk, start.Add(2*time.Second))
	w.clk.Advance(1500 * time.Millisecond)
	releaseHeld()
	<-acquired
	waitNext(t, w.clk, start.Add(2*time.Second))
	w.clk.Advance(300 * time.Millisecond)
	work <- struct{}{}
	w.wait(t)
	if !slices.Equal(w.rows.events, []string{"completed"}) {
		t.Fatalf("%v", w.rows.events)
	}
}

func TestAPermitThatNeverFreesIsStillAWedge(t *testing.T) {
	permits, _ := heldPermits(t)
	queued, acquired, work := make(chan struct{}), make(chan struct{}), make(chan struct{})
	w := startWall(t, []string{"HINDSIGHT_API_REFLECT_WALL_TIMEOUT=1"}, "refresh_mental_model", "",
		queuedLLMCall(permits, queued, acquired, work), nil)
	start := w.clk.Now()
	<-queued
	waitNext(t, w.clk, start.Add(2*time.Second))
	w.clk.Advance(2 * time.Second)
	w.wait(t)
	if w.rows.count("failed") != 1 {
		t.Fatalf("%v", w.rows.events)
	}
}

func TestRetainCeilingStillCountsTheQueue(t *testing.T) {
	permits, releaseHeld := heldPermits(t)
	queued, acquired, work := make(chan struct{}), make(chan struct{}), make(chan struct{})
	w := startWall(t, []string{"HINDSIGHT_API_RETAIN_WALL_TIMEOUT=1"}, "batch_retain", "",
		queuedLLMCall(permits, queued, acquired, work), nil)
	<-queued
	w.clk.Advance(1500 * time.Millisecond)
	releaseHeld()
	select {
	case <-acquired:
	case <-w.done:
	}
	w.wait(t)
	if w.rows.count("failed") != 1 {
		t.Fatalf("%v", w.rows.events)
	}
}
