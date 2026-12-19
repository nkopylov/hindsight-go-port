package observationtree

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Upstream test_observation_tree_builds_one_at_a_time_per_bank_and_stops_when_abandoned, the
// lock part: a second build of a bank waits, one of another bank does not, and a waiter whose
// request ends leaves the queue.
func TestTreeBuildsOneAtATimePerBank(t *testing.T) {
	s := &Service{locks: map[string]*bankLock{}}
	ctx := context.Background()
	unlock, err := s.lock(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.lock(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	other()

	gone, cancel := context.WithCancel(ctx)
	waiting := make(chan error, 1)
	go func() {
		_, err := s.lock(gone, "a")
		waiting <- err
	}()
	got := make(chan func(), 1)
	go func() {
		u, err := s.lock(ctx, "a")
		if err != nil {
			t.Error(err)
		}
		got <- u
	}()
	select {
	case <-got:
		t.Fatal("a second build of the bank did not wait")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	if err := <-waiting; !errors.Is(err, context.Canceled) {
		t.Fatalf("abandoned waiter: %v", err)
	}
	unlock()
	(<-got)()
	if len(s.locks) != 0 {
		t.Fatalf("%d locks left", len(s.locks))
	}
}
