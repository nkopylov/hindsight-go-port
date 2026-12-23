package kb

import (
	"context"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

// Timing adds up where an operation's time goes, by phase; phases overlap.
type Timing struct {
	mu     sync.Mutex
	phases []Phase
}

// Phase is one phase's total.
type Phase struct {
	Name    string
	Seconds float64
}

type timingKey struct{}

// WithTiming returns a context whose Timed calls add to the returned Timing.
func WithTiming(ctx context.Context) (context.Context, *Timing) {
	t := &Timing{}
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

// Record adds seconds to a phase of the operation timed in ctx, if any.
func Record(ctx context.Context, phase string, seconds float64) {
	if t, ok := ctx.Value(timingKey{}).(*Timing); ok {
		t.add(phase, seconds)
	}
}

func (t *Timing) add(name string, seconds float64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := range t.phases {
		if t.phases[i].Name == name {
			t.phases[i].Seconds += seconds
			return
		}
	}
	t.phases = append(t.phases, Phase{name, seconds})
}

// Phases are the totals in the order the phases first ended.
func (t *Timing) Phases() []Phase {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]Phase(nil), t.phases...)
}
