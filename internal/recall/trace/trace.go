// Package trace is the recall search tracer. Every recall records its phase timings, which feed
// the [phases] log line; the trace=true payload is not built yet (P3-D15), so a traced recall
// answers trace: null.
package trace

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Phase is one timed recall phase.
type Phase struct {
	Name     string
	Duration time.Duration
	Details  map[string]any
}

// Diagnostic reports whether the phase is a subset of other phases, left out of the accounted sum.
func (p Phase) Diagnostic() bool {
	d, _ := p.Details["diagnostic"].(bool)
	return d
}

// Tracer collects the phases of one recall. It is safe for concurrent use.
type Tracer struct {
	enabled bool
	mu      sync.Mutex
	phases  []Phase
}

// New starts a tracer; enabled is the request's trace flag.
func New(enabled bool) *Tracer { return &Tracer{enabled: enabled} }

// Enabled reports whether the request asked for a trace.
func (t *Tracer) Enabled() bool { return t.enabled }

// AddPhase records a phase in call order.
func (t *Tracer) AddPhase(name string, d time.Duration, details map[string]any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.phases = append(t.phases, Phase{Name: name, Duration: d, Details: details})
}

// Phases returns the recorded phases in call order.
func (t *Tracer) Phases() []Phase {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.phases)
}

func ms(seconds float64) string {
	return strconv.FormatFloat(seconds*1000, 'f', 0, 64)
}

func joinDescending(ph []Phase) string {
	slices.SortStableFunc(ph, func(a, b Phase) int {
		switch da, db := a.Duration.Seconds(), b.Duration.Seconds(); {
		case da > db:
			return -1
		case da < db:
			return 1
		}
		return 0
	})
	parts := make([]string, len(ph))
	for i, p := range ph {
		parts[i] = p.Name + "=" + ms(p.Duration.Seconds()) + "ms"
	}
	return strings.Join(parts, ", ")
}

// LogLines are the [phases] and [phases:subsets] lines of the recall log for a recall that took
// total; none when no non-diagnostic phase was recorded.
func (t *Tracer) LogLines(total time.Duration) []string {
	var main, diags []Phase
	for _, p := range t.Phases() {
		if p.Diagnostic() {
			diags = append(diags, p)
		} else {
			main = append(main, p)
		}
	}
	if len(main) == 0 {
		return nil
	}
	accounted := 0.0
	for _, p := range main {
		accounted += p.Duration.Seconds()
	}
	lines := []string{"  [phases] " + joinDescending(main) + " | accounted=" + ms(accounted) + "ms of " + ms(total.Seconds()) + "ms"}
	if len(diags) > 0 {
		lines = append(lines, "  [phases:subsets] "+joinDescending(diags))
	}
	return lines
}
