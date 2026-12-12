package consolidation

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

// perfPhases are the timed phases a log line names, in the order it names them.
var perfPhases = []string{"recall", "llm", "embedding", "db_write"}

// Perf is the timings and LLM counters of one batch or one job. A nil Perf records nothing.
type Perf struct {
	mu               sync.Mutex
	timings          map[string]float64
	timingCounts     map[string]int
	LLMCalls         int
	ObsInContext     int
	PromptChars      int
	LLMBatchFailures int
	Unresolved       int
}

// NewPerf is an empty Perf.
func NewPerf() *Perf { return &Perf{timings: map[string]float64{}, timingCounts: map[string]int{}} }

func (p *Perf) since(key string, start time.Time) {
	if p == nil {
		return
	}
	d := clock.Since(start).Seconds()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.timings[key] += d
	p.timingCounts[key]++
}

func (p *Perf) llmCall(r *BatchLLMResult) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.LLMCalls++
	p.ObsInContext += r.ObsCount
	p.PromptChars += r.PromptChars
	p.LLMBatchFailures += r.FailedAttempts
}

func (p *Perf) unresolved() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Unresolved++
}

// MergeFrom adds o's timings and counters to p.
func (p *Perf) MergeFrom(o *Perf) {
	if p == nil || o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, v := range o.timings {
		p.timings[k] += v
	}
	for k, v := range o.timingCounts {
		p.timingCounts[k] += v
	}
	p.LLMCalls += o.LLMCalls
	p.ObsInContext += o.ObsInContext
	p.PromptChars += o.PromptChars
	p.LLMBatchFailures += o.LLMBatchFailures
	p.Unresolved += o.Unresolved
}

// batchTimings is the per-batch log's timing list: "recall=0.012s, llm=…".
func (p *Perf) batchTimings() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var parts []string
	for _, k := range perfPhases {
		if v, ok := p.timings[k]; ok {
			parts = append(parts, fmt.Sprintf("%s=%.3fs", k, v))
		}
	}
	return strings.Join(parts, ", ")
}

// summaryTimings is the job summary's timing breakdown, with call counts where a phase ran more than once.
func (p *Perf) summaryTimings() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var parts []string
	for _, k := range perfPhases {
		v, ok := p.timings[k]
		if !ok {
			continue
		}
		if n := p.timingCounts[k]; n > 1 {
			parts = append(parts, fmt.Sprintf("%s=%.3fs (%d calls, avg=%.0fms)", k, v, n, v*1000/float64(n)))
		} else {
			parts = append(parts, fmt.Sprintf("%s=%.3fs", k, v))
		}
	}
	if p.LLMCalls > 0 {
		parts = append(parts, fmt.Sprintf("avg_obs=%.1f", float64(p.ObsInContext)/float64(p.LLMCalls)))
		parts = append(parts, fmt.Sprintf("avg_prompt_tokens=~%.0f", float64(p.PromptChars)/float64(p.LLMCalls)/4))
	}
	return parts
}
