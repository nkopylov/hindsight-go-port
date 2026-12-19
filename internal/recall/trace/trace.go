// Package trace is the recall search tracer. Every recall records its phase timings, which feed
// the [phases] log line; a recall with trace=true also records the candidates of each stage and
// answers them as its trace.
package trace

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// Phase is one timed recall phase.
type Phase struct {
	Name     string
	Duration time.Duration
	Details  *pyjson.OrderedMap // nil for none
}

// Diagnostic reports whether the phase is a subset of other phases, left out of the accounted sum.
func (p Phase) Diagnostic() bool {
	if p.Details == nil {
		return false
	}
	v, _ := p.Details.Get("diagnostic")
	d, _ := v.(bool)
	return d
}

// Tracer collects the phases of one recall and, when enabled, its trace payload. Only AddPhase and
// Phases are safe for concurrent use.
type Tracer struct {
	enabled bool
	mu      sync.Mutex
	phases  []Phase
	p       payload
}

// New starts a tracer; enabled is the request's trace flag.
func New(enabled bool, q Query) *Tracer { return &Tracer{enabled: enabled, p: payload{query: q}} }

// Enabled reports whether the request asked for a trace.
func (t *Tracer) Enabled() bool { return t.enabled }

// AddPhase records a phase in call order; details are alternating keys and values.
func (t *Tracer) AddPhase(name string, d time.Duration, details ...any) {
	p := Phase{Name: name, Duration: d}
	if len(details) > 0 {
		p.Details = object(details...)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.phases = append(t.phases, p)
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

func head(s string, n int) string {
	r := []rune(s)
	return string(r[:min(len(r), n)])
}

// RecallID is the id a recall's log lines carry: the bank's first 8 characters, the wall-clock
// milliseconds modulo 100000 and the first 6 digits of hex.
func RecallID(bankID string, now time.Time, hex string) string {
	return head(bankID, 8) + "-" + strconv.FormatInt(now.UnixMilli()%100000, 10) + "-" + head(hex, 6)
}

// StartLine announces a recall before it waits for its turn.
func StartLine(id, query string, tags []string, tagsMatch string) string {
	info := ""
	if len(tags) > 0 {
		info = ", tags=" + pyval.ReprStrings(tags) + " (" + tagsMatch + ")"
	}
	return fmt.Sprintf("[RECALL %s] Starting recall, query_length=%d%s", id, utf8.RuneCountInString(query), info)
}

// QueryPreviewLine is the DEBUG line with the start of the query; INFO lines carry only its length.
func QueryPreviewLine(id, query string) string {
	return fmt.Sprintf("[RECALL %s] query preview: %s", id, pyval.Repr(head(query, 50)))
}

// QueryLine opens the recall log.
func QueryLine(id, query string, thinkingBudget, maxTokens int, tags []string, tagsMatch string) string {
	info := ""
	if len(tags) > 0 {
		info = ", tags=" + pyval.ReprStrings(tags) + ", tags_match=" + tagsMatch
	}
	return fmt.Sprintf("[RECALL %s] query_length=%d (budget=%d, max_tokens=%d%s)", id, utf8.RuneCountInString(query), thinkingBudget, maxTokens, info)
}

// Summary is what the closing line of the recall log reports.
type Summary struct {
	Facts, FactTokens      int
	Chunks, ChunkTokens    int
	Entities, EntityTokens int
	// FactTypes are the returned facts' types, one per fact.
	FactTypes     []string
	Total         time.Duration
	SemaphoreWait time.Duration
}

// CompleteLine closes the recall log: counts, the fact-type distribution in type order, the total
// and a semaphore wait over 10ms.
func CompleteLine(id string, s Summary) string {
	counts := map[string]int{}
	for _, ft := range s.FactTypes {
		counts[ft]++
	}
	types := make([]string, 0, len(counts))
	for ft := range counts {
		types = append(types, ft)
	}
	slices.Sort(types)
	dist := make([]string, len(types))
	for i, ft := range types {
		dist[i] = ft + "=" + strconv.Itoa(counts[ft])
	}
	wait := ""
	if w := s.SemaphoreWait.Seconds(); w > 0.01 {
		wait = fmt.Sprintf(" | waits: sem=%.3fs", w)
	}
	return fmt.Sprintf("[RECALL %s] Complete: %d facts (%d tok), %d chunks (%d tok), %d entities (%d tok) | %s | %.3fs%s",
		id, s.Facts, s.FactTokens, s.Chunks, s.ChunkTokens, s.Entities, s.EntityTokens, strings.Join(dist, ", "), s.Total.Seconds(), wait)
}
