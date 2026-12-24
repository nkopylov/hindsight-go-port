package reflect

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/decision"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// decider answers each sufficiency question from enough in turn, the last one again once it runs out.
type decider struct {
	enough   []bool
	err      error
	evidence []string
}

func (d *decider) Rank(_ context.Context, _ string, docs []string, _ decision.RankOptions) ([]float64, error) {
	return slices.Repeat([]float64{1}, len(docs)), d.err
}

func (d *decider) Sufficient(_ context.Context, _, evidence string, _ []decision.Picture) (bool, error) {
	d.evidence = append(d.evidence, evidence)
	return d.enough[min(len(d.evidence), len(d.enough))-1], d.err
}

func scopesOf(r *Result) string {
	var out []string
	for _, c := range r.LLMTrace {
		out = append(out, c.Scope)
	}
	return strings.Join(out, " ")
}

func TestOrchestratedRounds(t *testing.T) {
	for _, c := range []struct {
		name     string
		model    *decider
		turns    []turn
		scopes   string
		searches int
	}{
		{"the first round answers", &decider{enough: []bool{true}}, []turn{{calls: []llm.ToolCall{done("d")}}},
			"round_query decision_prune decision_sufficiency closing_done", 2},
		{"a second round finds nothing new", &decider{enough: []bool{false}},
			[]turn{{calls: []llm.ToolCall{recallCall("r")}}, {calls: []llm.ToolCall{done("d")}}},
			"round_query decision_prune decision_sufficiency agent_2 decision_prune closing_done", 4},
		{"the model is down", &decider{enough: []bool{true}, err: errors.New("down")},
			[]turn{{calls: []llm.ToolCall{done("d")}}, {calls: []llm.ToolCall{done("d")}}},
			"round_query decision_prune decision_sufficiency agent_2 closing_done", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, ft := &scripted{turns: c.turns, plain: []any{"what Ilse grows"}}, &fakeTools{}
			p := newParams(s, ft)
			p.Decision = c.model
			res, err := Run(context.Background(), p)
			if err != nil {
				t.Fatal(err)
			}
			if got := scopesOf(res); got != c.scopes {
				t.Errorf("scopes %s, want %s", got, c.scopes)
			}
			if res.Text != "pumpkins" || len(ft.calls) != c.searches {
				t.Errorf("%q after %v", res.Text, ft.calls)
			}
			if !slices.ContainsFunc(ft.calls, func(s string) bool { return strings.HasPrefix(s, "recall(what Ilse grows,8192,") }) {
				t.Errorf("the rewritten query was not searched: %v", ft.calls)
			}
			if !strings.Contains(c.model.evidence[0], "Ilse gave a pumpkin away.") {
				t.Errorf("evidence %s", c.model.evidence[0])
			}
		})
	}
}
