package doc

import (
	"context"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// scriptedMember answers with its replies in turn.
type scriptedMember struct {
	replies []string
	calls   int
}

func (m *scriptedMember) Call(context.Context, llm.CallParams) (llm.Result, error) {
	m.calls++
	return llm.Result{Content: m.replies[m.calls-1]}, nil
}
func (m *scriptedMember) VerifyConnection(context.Context) error { return nil }
func (m *scriptedMember) SupportsAttemptScopedConcurrency() bool { return true }
func (m *scriptedMember) Cleanup() error                         { return nil }

// The delta tests of the original's test_chain_failover_delta.py.
func TestDeltaRequestOnAChain(t *testing.T) {
	const (
		bad  = `{"operations": [{"op": "append_block", "section_id": "gone", "text": "ok"}]}`
		good = `{"operations": [{"op": "append_block", "section_id": "prefs", "text": "ok"}]}`
	)
	d := Document{Sections: []Section{{ID: "prefs", Heading: "Preferences", Blocks: []Block{{ID: "b1", Text: "x"}}}}}
	for _, c := range []struct {
		name          string
		first, second scriptedMember
		calls         [2]int
	}{
		{"an unusable reply goes to the next member", scriptedMember{replies: []string{bad, bad}}, scriptedMember{replies: []string{good}}, [2]int{1, 1}},
		{"every member refused still gets the correction", scriptedMember{replies: []string{bad, good}}, scriptedMember{replies: []string{bad, bad}}, [2]int{2, 1}},
	} {
		chain, err := llm.NewChain([]*llm.Provider{{Impl: &c.first}, {Impl: &c.second}}, config.LLMStrategy{Mode: config.LLMFailover, CooldownSeconds: 60})
		if err != nil {
			t.Fatal(err)
		}
		ops, err := RequestDeltaOperations(context.Background(), chain, DeltaRequest{SystemPrompt: "sys", UserPrompt: "usr", Scope: "test", Document: &d})
		if err != nil || len(ops.Operations) != 1 || [2]int{c.first.calls, c.second.calls} != c.calls {
			t.Errorf("%s: %v, %v after calls %d and %d", c.name, ops, err, c.first.calls, c.second.calls)
		}
	}
}
