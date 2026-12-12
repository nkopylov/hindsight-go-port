package llm

import (
	"context"
	"errors"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

type scriptedImpl struct {
	steps []func(CallParams) (Result, error)
	seen  []CallParams
}

func (s *scriptedImpl) Call(_ context.Context, p CallParams) (Result, error) {
	s.seen = append(s.seen, p)
	return s.steps[len(s.seen)-1](p)
}
func (s *scriptedImpl) VerifyConnection(context.Context) error { return nil }
func (s *scriptedImpl) SupportsAttemptScopedConcurrency() bool { return true }
func (s *scriptedImpl) Cleanup() error                         { return nil }

func reply(text string) func(CallParams) (Result, error) {
	return func(CallParams) (Result, error) {
		v, err := pyjson.LoadsString(text)
		return Result{Content: v, Usage: TokenUsage{InputTokens: 3, OutputTokens: 2}}, err
	}
}

func fail(err error) func(CallParams) (Result, error) {
	return func(CallParams) (Result, error) { return Result{}, err }
}

func searchTool() Tool {
	params, _ := pyjson.LoadsString(`{"type": "object", "properties": {"reason": {"type": "string"}, "query": {"type": "string"}}, "required": ["query"]}`)
	return Tool{Name: "recall", Description: "Search raw memories. More.", Parameters: params.(*pyjson.OrderedMap)}
}

func TestCallWithToolsLadder(t *testing.T) {
	tooLong := &OutputTooLongError{Msg: "cap"}
	named := ToolChoice{Mode: ToolChoiceNamed, FunctionName: "recall"}
	free := ToolChoice{Mode: ToolChoiceRequired}
	for _, c := range []struct {
		name    string
		choice  ToolChoice
		steps   []func(CallParams) (Result, error)
		calls   int
		content string
		err     bool
	}{
		{"resample after cap", named, []func(CallParams) (Result, error){fail(tooLong), reply(`{"query": "q", "reason": null}`)}, 1, "", false},
		{"cap twice", named, []func(CallParams) (Result, error){fail(tooLong), fail(tooLong)}, 0, "", true},
		{"corrected", free, []func(CallParams) (Result, error){reply(`{"answer": 1}`), reply(`{"call": {"name": "recall", "arguments": {"query": "q"}}}`)}, 1, "", false},
		{"still broken", free, []func(CallParams) (Result, error){reply(`{"answer": 1}`), reply(`{"call": {"name": "nope", "arguments": {}}}`)}, 0,
			`{"call": {"name": "nope", "arguments": {}}}`, false},
		{"other error", free, []func(CallParams) (Result, error){fail(errors.New("boom"))}, 0, "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			impl := &scriptedImpl{steps: c.steps}
			p := &Provider{Name: "x", Impl: impl}
			res, err := p.CallWithTools(context.Background(), ToolCallParams{
				Messages: []Message{{Role: "system", Content: "s"}, {Role: "user", Content: "q"}},
				Tools:    []Tool{searchTool()}, ToolChoice: c.choice,
			})
			if (err != nil) != c.err {
				t.Fatalf("err %v", err)
			}
			if err != nil {
				return
			}
			if len(res.ToolCalls) != c.calls {
				t.Fatalf("calls %+v", res.ToolCalls)
			}
			if c.calls == 0 && (res.Content == nil || *res.Content != c.content || res.FinishReason != "stop") {
				t.Fatalf("result %+v", res)
			}
			if c.calls == 1 {
				if _, ok := res.ToolCalls[0].Arguments.Get("reason"); ok || res.FinishReason != "tool_calls" {
					t.Fatalf("result %+v", res.ToolCalls[0])
				}
			}
			for _, s := range impl.seen {
				if _, ok := s.ResponseFormat.(*toolschema.Format); !ok || !s.StrictSchema || !s.SkipValidation {
					t.Fatalf("params %+v", s)
				}
			}
			if c.name == "corrected" {
				last := impl.seen[1].Messages
				if n := len(last); n != 4 || last[2].Content != `{"answer": 1}` ||
					last[3].Content[:46] != "That reply does not fit the required format: t" || res.InputTokens != 6 {
					t.Fatalf("re-ask %+v, tokens %d", last, res.InputTokens)
				}
			}
		})
	}
}

func TestCallWithToolsConversation(t *testing.T) {
	impl := &scriptedImpl{steps: []func(CallParams) (Result, error){reply(`{"call": {"name": "recall", "arguments": {"query": "x"}}}`)}}
	p := &Provider{Name: "x", Impl: impl}
	args := pyjson.NewOrderedMap()
	args.Set("query", "ü")
	_, err := p.CallWithTools(context.Background(), ToolCallParams{
		Messages: []Message{
			{Role: "system", Content: "s"}, {Role: "user", Content: "q"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "recall", Arguments: args}}},
			{Role: "tool", ToolCallID: "c1", Content: "r"},
		},
		Tools: []Tool{searchTool()}, ToolChoice: ToolChoice{Mode: ToolChoiceAuto},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := impl.seen[0].Messages
	if len(got) != 4 || got[2].Content != `{"call": {"name": "recall", "arguments": {"query": "ü"}}}` ||
		got[3].Content[:21] != "Result of `recall`:\nr" || got[3].Role != "user" {
		t.Fatalf("%+v", got)
	}
}
