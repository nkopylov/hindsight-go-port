package clock

import (
	"context"
	"sync"
	"time"
)

const (
	deadlineArmed = iota
	deadlineFired
	deadlineExited
)

// Deadline cancels an execution when its monotonic clock reaches when. Moving it after it fired
// or after the execution ended does nothing.
type Deadline struct {
	timers Timers
	cancel context.CancelFunc

	mu    sync.Mutex
	state int
	when  time.Time
	timer Timer
	gen   int
}

// NewDeadline calls cancel once after has passed on timers, unless it is moved or ended first.
func NewDeadline(timers Timers, after time.Duration, cancel context.CancelFunc) *Deadline {
	d := &Deadline{timers: timers, cancel: cancel}
	d.mu.Lock()
	d.arm(timers.Now().Add(after))
	d.mu.Unlock()
	return d
}

func (d *Deadline) arm(when time.Time) {
	if d.timer != nil {
		d.timer.Stop()
	}
	d.gen++
	gen := d.gen
	d.when = when
	d.timer = d.timers.AfterFunc(when.Sub(d.timers.Now()), func() { d.fire(gen) })
}

func (d *Deadline) fire(gen int) {
	d.mu.Lock()
	if d.state != deadlineArmed || gen != d.gen {
		d.mu.Unlock()
		return
	}
	d.state = deadlineFired
	d.mu.Unlock()
	d.cancel()
}

// Reschedule moves the deadline to when.
func (d *Deadline) Reschedule(when time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state == deadlineArmed {
		d.arm(when)
	}
}

// Shift moves the deadline by delta.
func (d *Deadline) Shift(delta time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state == deadlineArmed {
		d.arm(d.when.Add(delta))
	}
}

// Exit ends the deadline and reports whether it fired.
func (d *Deadline) Exit() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state == deadlineArmed {
		d.state = deadlineExited
		d.timer.Stop()
	}
	return d.state == deadlineFired
}
