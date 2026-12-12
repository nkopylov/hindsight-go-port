//go:build integration

package worker

import (
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
)

// TestFinishedTaskWakesTheIdlePollAtOnce ports test_worker.py::test_finished_task_wakes_the_idle_poll_at_once:
// a slot freed while the poller waits out a 60 s poll interval is refilled at once.
func TestFinishedTaskWakesTheIdlePollAtOnce(t *testing.T) {
	e := newUpEnv(t, dbtest.URL(t), "worker_upstream_wake_it")
	b := e.bank()
	run := newBlockingRun()
	p := e.poller("w-wake", run.exec)
	p.MaxSlots, p.Reservations, p.PollInterval = 1, nil, 60*time.Second
	e.insert(op{Bank: b, Payload: map[string]any{"type": "test_task", "bank_id": b}})
	stop := runPoller(t, p, run)
	defer stop()
	if !waitUntil(5*time.Second, func() bool { return run.count("") == 1 }) {
		t.Fatal("the first task was not claimed")
	}
	second := e.insert(op{Bank: b, Payload: map[string]any{"type": "test_task", "bank_id": b}})
	time.Sleep(300 * time.Millisecond)
	if run.count("") != 1 {
		t.Fatal("the full worker claimed past its one slot")
	}
	run.release(1)
	if !waitUntil(5*time.Second, func() bool { return run.count("") == 2 }) {
		t.Fatalf("the freed slot was not refilled before the 60 s interval; second task %s", e.status(second))
	}
}
