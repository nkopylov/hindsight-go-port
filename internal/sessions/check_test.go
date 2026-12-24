package sessions

import (
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/reflect"
)

func TestTraceStepsShowTokensOfTheLLMOnly(t *testing.T) {
	steps := traceSteps(&reflect.ReflectResult{LLMTrace: []reflect.LLMCall{
		{Scope: "round_query", InputTokens: 7}, {Scope: "decision_sufficiency"}, {Scope: "agent_1_err"}}})
	for i, billed := range []bool{true, false, false} {
		if got := steps[i].InputTokens != nil; got != billed {
			t.Errorf("%s: tokens shown: %v", steps[i].Kind, got)
		}
	}
}
