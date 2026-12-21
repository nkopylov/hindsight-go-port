package reflect

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// test_reflect_llm_call_cap.py on agent turns: the port has no decision model, so the first two of
// a session check's three calls name a search each.
func TestLLMCallCap(t *testing.T) {
	answer := func(s string) turn {
		return turn{calls: []llm.ToolCall{call("d", "done", "answer", s, "memory_ids", []any{})}}
	}
	search, recall := turn{calls: []llm.ToolCall{obsCall("s")}}, turn{calls: []llm.ToolCall{recallCall("r")}}
	down := turn{err: errors.New("provider down")}
	budget := 50
	for _, c := range []struct {
		name  string
		cap   int
		turns []turn
		setup func(*Params)
		// calls are the tool turns made, plain the tool-less calls.
		calls, plain int
		limited      bool
		check        func(*testing.T, *Result)
	}{
		{name: "three calls buy two searches and the answer", cap: 3, turns: []turn{search, recall, answer("A")}, calls: 3,
			check: func(t *testing.T, r *Result) {
				if r.Text != "A" {
					t.Errorf("text %q", r.Text)
				}
			}},
		{name: "an empty answer abstains instead of asking again", cap: 2, turns: []turn{search, answer("")}, calls: 2,
			setup: func(p *Params) { p.Abstain = true },
			check: func(t *testing.T, r *Result) {
				if !r.Abstained || r.Text != "" {
					t.Errorf("%+v", r)
				}
			}},
		{name: "a failed closing call fails the run", cap: 2, turns: []turn{search, down}, calls: 2, limited: true},
		{name: "a retried turn spends the answer's call", cap: 2, turns: []turn{down, search}, calls: 2, limited: true},
		{name: "an answer over the length budget is kept", cap: 2, turns: []turn{search, answer(strings.Repeat("word ", 400))}, calls: 2,
			setup: func(p *Params) { p.MaxTokens = &budget },
			check: func(t *testing.T, r *Result) {
				if !strings.HasPrefix(r.Text, "word word") {
					t.Errorf("text %.40q", r.Text)
				}
				if slices.ContainsFunc(r.LLMTrace, func(c LLMCall) bool { return c.Scope == "final_rewrite" }) {
					t.Error("a rewrite is in the trace")
				}
			}},
		{name: "a rejected document rewrite is not asked again", cap: 3,
			turns: []turn{search, {calls: []llm.ToolCall{call("d", "done", "markdown", "# H\n\n"+strings.Repeat("word ", 400))}}},
			calls: 2, plain: 1,
			setup: func(p *Params) {
				p.MaxTokens, p.AnswerAsDocument, p.IncludeRecall = &budget, true, false
				p.MaxIterations = 2
			},
			check: func(t *testing.T, r *Result) {
				if r.Document == nil || !strings.Contains(r.Text, "word word") {
					t.Errorf("text %.40q", r.Text)
				}
			}},
		{name: "the structured output reports the cap", cap: 2, turns: []turn{search, answer("A")}, calls: 2,
			setup: func(p *Params) {
				p.ResponseSchema = object("type", "object", "properties", object("x", object("type", "string")))
			},
			check: func(t *testing.T, r *Result) {
				if r.StructuredOutputError == nil || *r.StructuredOutputError != "ReflectLLMCallLimitError: Reflect reached its cap of 2 LLM call(s)." {
					t.Errorf("structured output error %v", r.StructuredOutputError)
				}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := &scripted{turns: c.turns}
			p := newParams(s, &fakeTools{})
			p.MaxIterations, p.MaxLLMCalls = 5, &c.cap
			if c.setup != nil {
				c.setup(&p)
			}
			res, err := Run(context.Background(), p)
			var limit *LLMCallLimitError
			if errors.As(err, &limit) != c.limited || (err != nil && !c.limited) {
				t.Fatalf("err = %v", err)
			}
			if len(s.seen) != c.calls || len(s.calls) != c.plain {
				t.Errorf("%d tool turns and %d plain calls, want %d and %d", len(s.seen), len(s.calls), c.calls, c.plain)
			}
			if c.check != nil {
				c.check(t, res)
			}
		})
	}
}
