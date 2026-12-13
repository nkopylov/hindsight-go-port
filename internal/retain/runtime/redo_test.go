package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

func TestAppendRedoPause(t *testing.T) {
	old := redoUniform
	t.Cleanup(func() { redoUniform = old })
	for _, c := range []struct {
		u       float64
		attempt int
		want    time.Duration
	}{
		{0.05, 1, 50 * time.Millisecond},
		{0.25, 1, 250 * time.Millisecond},
		{0.05, 2, 100 * time.Millisecond},
		{0.25, 2, 500 * time.Millisecond},
	} {
		var lo, hi float64
		redoUniform = func(a, b float64) float64 { lo, hi = a, b; return c.u }
		got := appendRedoPause(c.attempt)
		if lo != 0.05 || hi != 0.25 {
			t.Errorf("uniform(%v, %v), want uniform(0.05, 0.25)", lo, hi)
		}
		if d := got - c.want; d < -time.Microsecond || d > time.Microsecond {
			t.Errorf("u=%v attempt %d: pause %v, want %v", c.u, c.attempt, got, c.want)
		}
	}
	redoUniform = old
	for range 1000 {
		if p := appendRedoPause(1); p < 50*time.Millisecond || p > 250*time.Millisecond {
			t.Fatalf("pause %v outside [50ms, 250ms]", p)
		}
	}
}

func TestAppendRedoWaitStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := clock.MonoNow()
	if err := appendRedoWait(ctx, 3); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want context.Canceled", err)
	}
	if el := clock.Since(start); el > 100*time.Millisecond {
		t.Fatalf("waited %v after cancel", el)
	}
	if err := appendRedoWait(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
}
