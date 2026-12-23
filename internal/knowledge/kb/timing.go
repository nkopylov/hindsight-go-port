package kb

import (
	"context"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

// Timing adds up where an operation's time goes, by phase; phases overlap.
type Timing struct {
	started time.Time
	mu      sync.Mutex
	phases  []Phase
}

// Phase is one phase's total; Calls counts its round trips.
type Phase struct {
	Name    string
	Seconds float64
	Calls   int
}

type timingKey struct{}

// WithTiming returns a context whose Timed calls add to the returned Timing.
func WithTiming(ctx context.Context) (context.Context, *Timing) {
	t := &Timing{started: clock.MonoNow()}
	return context.WithValue(ctx, timingKey{}, t), t
}

// Timed starts a phase of the operation timed in ctx, if any; the returned func ends it.
func Timed(ctx context.Context, phase string) func() {
	if ctx.Value(timingKey{}) == nil {
		return func() {}
	}
	start := clock.MonoNow()
	return func() { Record(ctx, phase, clock.Since(start).Seconds()) }
}

// Record adds one call of seconds to a phase of the operation timed in ctx, if any.
func Record(ctx context.Context, phase string, seconds float64) { RecordCalls(ctx, phase, seconds, 1) }

// RecordCalls is Record for several round trips timed as one.
func RecordCalls(ctx context.Context, phase string, seconds float64, calls int) {
	if t, ok := ctx.Value(timingKey{}).(*Timing); ok {
		t.add(phase, seconds, calls)
	}
}

// Wall is the time since WithTiming.
func (t *Timing) Wall() time.Duration { return clock.Since(t.started) }

func (t *Timing) add(name string, seconds float64, calls int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := range t.phases {
		if t.phases[i].Name == name {
			t.phases[i].Seconds += seconds
			t.phases[i].Calls += calls
			return
		}
	}
	t.phases = append(t.phases, Phase{name, seconds, calls})
}

// Phases are the totals in the order the phases first ended.
func (t *Timing) Phases() []Phase {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]Phase(nil), t.phases...)
}
