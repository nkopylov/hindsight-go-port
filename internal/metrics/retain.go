package metrics

import (
	"context"
	"sync"
	"time"
)

// retainStore is the store label of the retain phases: the reference's class name for the Postgres store.
const retainStore = "PostgresMemories"

type phaseTotal struct {
	d     time.Duration
	calls int
}

type retainTimer struct {
	mu     sync.Mutex
	phases map[string]phaseTotal
}

type retainKey struct{}

// WithRetain returns ctx collecting the phases of one retain, and the call that records their totals.
func WithRetain(ctx context.Context) (context.Context, func(context.Context)) {
	r := Default()
	if r == nil {
		return ctx, func(context.Context) {}
	}
	t := &retainTimer{phases: map[string]phaseTotal{}}
	return context.WithValue(ctx, retainKey{}, t), func(ctx context.Context) {
		t.mu.Lock()
		defer t.mu.Unlock()
		for name, p := range t.phases {
			r.recordRetainPhase(ctx, name, p.d, p.calls)
		}
	}
}

func (r *Registry) recordRetainPhase(ctx context.Context, phase string, d time.Duration, calls int) {
	vals := r.values(ctx, phase, retainStore)
	r.retainPhaseDuration.WithLabelValues(vals...).Observe(d.Seconds())
	r.retainPhaseCalls.WithLabelValues(vals...).Add(float64(calls))
}

// AddRetainPhase adds one run of phase to the retain of ctx, if there is one.
func AddRetainPhase(ctx context.Context, phase string, d time.Duration) {
	t, _ := ctx.Value(retainKey{}).(*retainTimer)
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.phases[phase]
	t.phases[phase] = phaseTotal{p.d + d, p.calls + 1}
}
