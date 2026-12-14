package worker

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// TestTaskRunsMarkedAsBackgroundEvenWithoutStageHolder ports
// test_worker.py::TestWorkerOperationMetrics::test_task_runs_marked_as_background_even_without_stage_holder:
// every task the poller runs is marked background, so its LLM calls yield to live requests, and
// the mark does not leak out of the task.
func TestTaskRunsMarkedAsBackgroundEvenWithoutStageHolder(t *testing.T) {
	var seen []bool
	p := &Poller{Clock: clock.NewFixed(time.Unix(0, 0)), WorkerID: "w-test", rows: &recordedRows{},
		Execute: func(ctx context.Context, _ *Task) error {
			seen = append(seen, llm.InBackground(ctx))
			return nil
		}}
	payload := pyjson.NewOrderedMap()
	payload.Set("type", "batch_retain")
	ctx := context.Background()
	p.run(ctx, &Task{OperationID: "op-1", OperationType: "batch_retain", BankID: "bank-1", Payload: payload})
	if len(seen) != 1 || !seen[0] {
		t.Fatalf("seen %v, want [true]", seen)
	}
	if llm.InBackground(ctx) {
		t.Fatal("the mark leaked out of the task")
	}
}

// TestSigtermStopsPollerIntakeThenRunsPreviousHandler ports
// test_worker.py::test_sigterm_stops_poller_intake_then_runs_previous_handler: the API runs its
// embedded poller under the SIGTERM context (cmd/hindsight-api), so the signal stops the claims
// at once, and every other subscriber to the signal (the HTTP server's drain) still gets it.
func TestSigtermStopsPollerIntakeThenRunsPreviousHandler(t *testing.T) {
	server := make(chan os.Signal, 1)
	signal.Notify(server, syscall.SIGTERM)
	defer signal.Stop(server)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	p := &Poller{WorkerID: "w-sigterm"}
	loop, release := p.loopContext(ctx)
	defer release()
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-loop.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the signal did not stop the claim loop")
	}
	for deadline := clock.MonoNow().Add(5 * time.Second); !p.IsShutdown(); time.Sleep(5 * time.Millisecond) {
		if clock.MonoNow().After(deadline) {
			t.Fatal("the signal did not begin the shutdown")
		}
	}
	select {
	case s := <-server:
		if s != syscall.SIGTERM {
			t.Fatalf("server got %v", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the server's own handler did not run")
	}
}
