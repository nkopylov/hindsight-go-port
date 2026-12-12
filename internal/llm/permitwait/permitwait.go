// Package permitwait keeps time queued for an LLM permit out of a time limit. A limit opts in by
// running its work under Excluding; the permit acquire marks its queueing with Waiting. While at
// least one call is queued the limit's deadline is held: it moves out by maxWait when queueing
// starts and back by whatever of maxWait went unused when it ends, so a wait longer than maxWait
// still runs the limit out. Overlapping waits of parallel calls hold the deadline once.
package permitwait

import (
	"context"
	"sync"
	"time"
)

// Limit is a deadline that can be moved; moving one that already fired or ended does nothing.
type Limit interface {
	Shift(d time.Duration)
}

type held struct {
	limit   Limit
	maxWait time.Duration
	now     func() time.Time

	mu     sync.Mutex
	queued int
	since  time.Time
}

type heldKey struct{}

// Excluding is ctx under which permit waits hold limit, up to maxWait per wait; now is the
// monotonic clock the waits are measured on.
func Excluding(ctx context.Context, limit Limit, maxWait time.Duration, now func() time.Time) context.Context {
	prev, _ := ctx.Value(heldKey{}).([]*held)
	limits := append(append([]*held(nil), prev...), &held{limit: limit, maxWait: maxWait, now: now})
	return context.WithValue(ctx, heldKey{}, limits)
}

// Waiting marks the time until done is called as queued for a permit.
func Waiting(ctx context.Context) (done func()) {
	limits, _ := ctx.Value(heldKey{}).([]*held)
	for _, h := range limits {
		h.mu.Lock()
		if h.queued == 0 {
			h.since = h.now()
			h.limit.Shift(h.maxWait)
		}
		h.queued++
		h.mu.Unlock()
	}
	return func() {
		for _, h := range limits {
			h.mu.Lock()
			h.queued--
			if h.queued == 0 {
				waited := h.now().Sub(h.since)
				h.limit.Shift(-max(0, h.maxWait-waited))
			}
			h.mu.Unlock()
		}
	}
}
