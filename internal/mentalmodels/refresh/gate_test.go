package refresh

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	rt "github.com/nkopylov/hindsight-go-port/internal/mentalmodels/refreshtypes"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
	pgstore "github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

type judge func(ctx context.Context, memory string) (bool, error)

func (j judge) CouldChangePage(ctx context.Context, topic, page, memory string) (bool, error) {
	if topic != "What does Dan like?" || page != plainDoc {
		return false, fmt.Errorf("asked about %q, %q", topic, page)
	}
	return j(ctx, memory)
}

func likes(_ context.Context, memory string) (bool, error) {
	return strings.Contains(memory, "likes"), nil
}

const relevant, unrelated = "Dan likes Rust", "The build took 4 minutes"

func gatedBase(j judge) *scenario {
	s := deltaBase()
	s.store.memories = []pgstore.StoredMemory{{UnitID: u2, Text: unrelated, FactType: "experience"},
		{UnitID: u3, Text: relevant, FactType: "world", MentionedAt: &newest}}
	s.gate = &Gate{Model: j, MaxMemories: 200, Directives: func(context.Context, Params, NewestQuery) ([]reflect.Directive, error) {
		return []reflect.Directive{{ID: "d1", Name: "Tone", Content: "Write dates as YYYY-MM-DD."}}, nil
	}}
	return s
}

func gateCounts(t *testing.T, r *Run) string {
	t.Helper()
	v, _ := r.ReflectResponse.Get("delta_gate")
	text, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func prompts(s *scenario) string {
	var b strings.Builder
	for _, r := range s.llm.reqs {
		for _, m := range r.Messages {
			b.WriteString(m.Content)
		}
	}
	return b.String()
}

func TestGateReplacesReflect(t *testing.T) {
	s := gatedBase(likes)
	r, err := s.run(t)
	if err != nil {
		t.Fatal(err)
	}
	noReflect(t, s)
	p := prompts(s)
	if len(s.llm.reqs) != 1 || !strings.Contains(p, relevant) || strings.Contains(p, unrelated) || !strings.Contains(p, "YYYY-MM-DD") {
		t.Errorf("%d LLM calls: %s", len(s.llm.reqs), p)
	}
	if got := gateCounts(t, r); got != `{"memories": 2, "kept": 1}` {
		t.Error(got)
	}
	retrieved, _ := pyjson.Dumps(r.Facts.Retrieved, pyjson.Options{})
	used, _ := pyjson.Dumps(r.Facts.Used, pyjson.Options{})
	if retrieved != `{"experience": 1, "world": 1}` || used != `{"world": 1, "directives": 1}` || r.Outcome != rt.OutcomeContentWritten {
		t.Errorf("retrieved %s, used %s, %s", retrieved, used, r.Outcome)
	}
}

func TestGateThatKeepsNothingNeedsNoLLM(t *testing.T) {
	s := gatedBase(func(context.Context, string) (bool, error) { return false, nil })
	r, err := s.run(t)
	if err != nil {
		t.Fatal(err)
	}
	noReflect(t, s)
	payloadHas(t, r, "delta_skipped_reason", "no_new_facts")
	if len(s.llm.reqs) != 0 || gateCounts(t, r) != `{"memories": 2, "kept": 0}` || r.ProcessedWatermark == nil || !r.ProcessedWatermark.Equal(newest) {
		t.Errorf("%d LLM calls, %s, watermark %v", len(s.llm.reqs), gateCounts(t, r), r.ProcessedWatermark)
	}
}

func TestGateGivesWayToReflect(t *testing.T) {
	for name, change := range map[string]func(*scenario){
		"no decision model": func(s *scenario) { s.gate = nil },
		"bank opted out":    func(s *scenario) { s.gateOff = true },
		"too many memories": func(s *scenario) { s.gate.MaxMemories = 1 },
		"model is down": func(s *scenario) {
			s.gate.Model = judge(func(context.Context, string) (bool, error) { return false, errDown })
		},
		"full refresh": func(s *scenario) { s.params.Mode = rt.ModeFull },
	} {
		t.Run(name, func(t *testing.T) {
			s := gatedBase(likes)
			change(s)
			r, err := s.run(t)
			if err != nil {
				t.Fatal(err)
			}
			if len(s.reflect.reqs) != 1 {
				t.Errorf("reflect ran %d times", len(s.reflect.reqs))
			}
			payloadLacks(t, r, "delta_gate")
		})
	}
}

func TestGateKeepsTheMemoryOfALateFailure(t *testing.T) {
	answered := make(chan struct{})
	s := gatedBase(func(_ context.Context, memory string) (bool, error) {
		if memory == relevant {
			defer time.AfterFunc(20*time.Millisecond, func() { close(answered) })
			return true, nil
		}
		<-answered
		return false, errDown
	})
	r, err := s.run(t)
	if err != nil {
		t.Fatal(err)
	}
	noReflect(t, s)
	if got := gateCounts(t, r); got != `{"memories": 2, "kept": 2}` {
		t.Error(got)
	}
}

func TestGateBoundsItsQuestions(t *testing.T) {
	var mu sync.Mutex
	inFlight, peak := 0, 0
	s := gatedBase(func(context.Context, string) (bool, error) {
		mu.Lock()
		inFlight++
		peak = max(peak, inFlight)
		mu.Unlock()
		time.Sleep(time.Millisecond)
		mu.Lock()
		inFlight--
		mu.Unlock()
		return false, nil
	})
	s.store.memories = make([]pgstore.StoredMemory, 100)
	if _, err := s.run(t); err != nil {
		t.Fatal(err)
	}
	if peak == 0 || peak > gateSlots {
		t.Errorf("%d questions at once", peak)
	}
}

func TestFailedGatedEdit(t *testing.T) {
	s := gatedBase(likes)
	s.llm.replies[deltaScope] = []any{errBad}
	r, err := s.run(t)
	if err != nil {
		t.Fatal(err)
	}
	if r.Outcome != rt.OutcomeRefreshFailedDeltaNotApplied || r.ModeFallbackReason == nil || *r.ModeFallbackReason != rt.FallbackDeltaOpsFailed {
		t.Errorf("%s, %v", r.Outcome, r.ModeFallbackReason)
	}
	s = gatedBase(likes)
	limited := &llm.StatusError{Status: 429, Class: "RateLimitError", Msg: "slow down"}
	s.llm.replies[deltaScope] = []any{limited}
	if _, err := s.run(t); !errors.Is(err, limited) {
		t.Errorf("a rate limit ended as %v", err)
	}
}
