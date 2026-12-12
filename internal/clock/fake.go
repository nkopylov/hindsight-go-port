package clock

import (
	"sort"
	"sync"
	"time"
)

// Timer is a call scheduled by AfterFunc.
type Timer interface {
	// Stop cancels the call; false when it already ran or was stopped.
	Stop() bool
}

// Timers is a monotonic clock that schedules calls; its values are never timestamps.
type Timers interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) Timer
}

// Monotonic is the process's monotonic clock.
type Monotonic struct{}

func (Monotonic) Now() time.Time { return time.Now() }

func (Monotonic) AfterFunc(d time.Duration, f func()) Timer { return time.AfterFunc(d, f) }

// Fake is a virtual monotonic clock for tests: time moves only by Advance, which runs the calls
// that fall due in the order of their due times (ties in scheduling order).
type Fake struct {
	mu      sync.Mutex
	now     time.Time
	seq     int
	pending []*fakeTimer
}

type fakeTimer struct {
	f    *Fake
	when time.Time
	seq  int
	fn   func()
}

// NewFake is a virtual clock reading t.
func NewFake(t time.Time) *Fake { return &Fake{now: t} }

func (f *Fake) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

// AfterFunc schedules fn at Now()+d; a d <= 0 is due at once and runs on the next Advance.
func (f *Fake) AfterFunc(d time.Duration, fn func()) Timer {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	t := &fakeTimer{f: f, when: f.now.Add(d), seq: f.seq, fn: fn}
	f.pending = append(f.pending, t)
	sort.SliceStable(f.pending, func(i, j int) bool {
		a, b := f.pending[i], f.pending[j]
		return a.when.Before(b.when) || (a.when.Equal(b.when) && a.seq < b.seq)
	})
	return t
}

func (t *fakeTimer) Stop() bool {
	f := t.f
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, p := range f.pending {
		if p == t {
			f.pending = append(f.pending[:i], f.pending[i+1:]...)
			return true
		}
	}
	return false
}

// Next is the due time of the earliest scheduled call.
func (f *Fake) Next() (time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.pending) == 0 {
		return time.Time{}, false
	}
	return f.pending[0].when, true
}

// Advance moves the clock by d, running each call that falls due at its due time, outside the
// clock's lock, so a call may schedule or stop others.
func (f *Fake) Advance(d time.Duration) {
	f.mu.Lock()
	target := f.now.Add(d)
	for len(f.pending) > 0 && !f.pending[0].when.After(target) {
		t := f.pending[0]
		f.pending = f.pending[1:]
		if t.when.After(f.now) {
			f.now = t.when
		}
		f.mu.Unlock()
		t.fn()
		f.mu.Lock()
	}
	f.now = target
	f.mu.Unlock()
}
