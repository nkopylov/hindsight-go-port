//go:build integration

package consolidation_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// decisionServer answers triage: a fact's first word is its relation, and a restatement matches and is covered.
func decisionServer(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			State struct {
				NewFact struct{ Text string } `json:"new_fact"`
			}
			Questions map[string]struct{ Criteria map[string]any }
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		relation, _, _ := strings.Cut(req.State.NewFact.Text, " ")
		answers := map[string]any{}
		for key := range req.Questions {
			switch {
			case key == "relation":
				answers[key] = map[string]any{"probabilities": map[string]float64{relation: 1}}
			case key == "match":
				answers[key] = map[string]any{"probabilities": map[string]float64{"o0": 1}}
			case strings.HasPrefix(key, "covers_"):
				answers[key] = map[string]any{"probabilities": map[string]float64{"yes": 1, "no": 0}}
			default:
				answers[key] = map[string]any{"probabilities": map[string]float64{"yes": 0, "no": 1}}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers, "usage": map[string]any{"input_tokens": 5}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestTriage(t *testing.T) {
	s := newStack(t, "HINDSIGHT_API_DECISION_MODEL_PROVIDER=typesafe", "HINDSIGHT_API_DECISION_MODEL_API_KEY=k",
		"HINDSIGHT_API_DECISION_MODEL_BASE_URL="+decisionServer(t), "HINDSIGHT_API_CONSOLIDATION_LLM_BATCH_SIZE=8")
	defer s.setLLM(nil)
	// known is a bank with one observation, written by the LLM.
	known := func() string {
		b := s.bank("triage")
		first := s.insert(b, "new Alice lives in Oslo.", nil)
		s.setLLM(func(_ []llm.Message, scope string) (any, error) {
			return factAnswer([]create{{text: "Alice lives in Oslo.", sources: []string{first}}}, nil, nil), nil
		})
		s.run(b, nil)
		if len(s.observations(b)) != 1 {
			t.Fatalf("observations %+v", s.observations(b))
		}
		return b
	}
	t.Run("RestatementsAndChatterNeedNoLLM", func(t *testing.T) {
		b := known()
		restated := s.insert(b, "restates Alice lives in Oslo.", nil)
		s.insert(b, "chatter Alice says hi.", nil)
		before := s.observations(b)[0]
		l := s.setLLM(raising(&providerStatusError{400}))
		s.run(b, nil)
		if n := l.scopeCalls("consolidation"); n != 0 {
			t.Errorf("%d LLM calls", n)
		}
		after := s.observations(b)
		if len(after) != 1 || after[0].Text != before.Text || after[0].ProofCount != 2 || !strings.Contains(strings.Join(after[0].Sources, " "), restated) {
			t.Errorf("observations %+v", after)
		}
		for _, f := range s.factStates(b) {
			if !f.Consolidated || f.Failed {
				t.Errorf("fact %+v", f)
			}
		}
	})
	t.Run("AFailedLLMCallWritesNoVerdict", func(t *testing.T) {
		b := known()
		s.insert(b, "restates Alice lives in Oslo.", nil)
		s.insert(b, "changes Alice moved to Rome.", nil)
		s.setLLM(raising(&providerStatusError{503}))
		if _, err := s.runErr(b, nil); err == nil {
			t.Fatal("the outage did not stop the run")
		}
		if o := s.observations(b); len(o) != 1 {
			t.Errorf("observations %+v", o)
		}
	})
	t.Run("ABankCanOptOut", func(t *testing.T) {
		b := known()
		s.setBankConfig(b, "consolidation_use_decision_model", false)
		s.insert(b, "chatter Alice says hi.", nil)
		l := s.setLLM(raising(nil))
		s.run(b, nil)
		if l.scopeCalls("consolidation") == 0 {
			t.Error("the LLM was not asked")
		}
	})
}
