package reflect

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	knowledge "github.com/nkopylov/hindsight-go-port/internal/knowledge/service"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	reflectp "github.com/nkopylov/hindsight-go-port/internal/prompts/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/tools"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

// turn is one scripted reply: calls, an error, or prose (no call).
type turn struct {
	calls []llm.ToolCall
	err   error
	text  string
}

type seenTurn struct {
	scope    string
	choice   llm.ToolChoice
	tools    []string
	messages []llm.Message
}

// scripted answers tool turns from a script and records what each turn asked for; plain calls
// take their replies from plain in order (a string, or an error), else "pumpkins".
type scripted struct {
	mu    sync.Mutex
	turns []turn
	seen  []seenTurn
	plain []any
	calls []llm.CallParams
}

func (s *scripted) Call(_ context.Context, p llm.CallParams) (llm.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, p)
	var reply any = "pumpkins"
	if i := len(s.calls) - 1; i < len(s.plain) {
		reply = s.plain[i]
	}
	if err, ok := reply.(error); ok {
		return llm.Result{}, err
	}
	return llm.Result{Content: reply, Usage: llm.TokenUsage{InputTokens: 100, OutputTokens: 5}}, nil
}
func (s *scripted) VerifyConnection(context.Context) error { return nil }
func (s *scripted) SupportsAttemptScopedConcurrency() bool { return false }
func (s *scripted) Cleanup() error                         { return nil }

func (s *scripted) CallWithTools(_ context.Context, p llm.ToolCallParams) (*llm.ToolCallResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := make([]string, len(p.Tools))
	for i, t := range p.Tools {
		names[i] = t.Name
	}
	s.seen = append(s.seen, seenTurn{scope: p.Scope, choice: p.ToolChoice, tools: names,
		messages: append([]llm.Message(nil), p.Messages...)})
	i := len(s.seen) - 1
	if i >= len(s.turns) {
		return nil, fmt.Errorf("scripted: no turn %d", i)
	}
	t := s.turns[i]
	if t.err != nil {
		return nil, t.err
	}
	if len(t.calls) == 0 {
		txt := t.text
		return &llm.ToolCallResult{Content: &txt, FinishReason: "stop", InputTokens: 10, OutputTokens: 1}, nil
	}
	return &llm.ToolCallResult{ToolCalls: t.calls, FinishReason: "tool_calls", InputTokens: 10, OutputTokens: 1}, nil
}

func args(kv ...any) *pyjson.OrderedMap { return object(kv...) }

func call(id, name string, kv ...any) llm.ToolCall {
	return llm.ToolCall{ID: id, Name: name, Arguments: args(kv...)}
}

const (
	obsID = "6f1d3c2a-0000-4000-8000-000000000001"
	memID = "6f1d3c2a-0000-4000-8000-000000000002"
)

type fakeTools struct {
	mu        sync.Mutex
	calls     []string
	freshMM   bool
	recallErr error
	big       int
}

func (f *fakeTools) note(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *fakeTools) funcs() ToolFuncs {
	return ToolFuncs{
		SearchMentalModels: func(_ context.Context, q any, n int) (*pyjson.OrderedMap, error) {
			f.note(fmt.Sprintf("search_mental_models(%v,%d)", q, n))
			mm := object("id", "mm-1", "name", "Garden", "snippet", "Ilse grows pumpkins.", "is_stale", !f.freshMM)
			return object("query", q, "mental_models", []any{mm}), nil
		},
		ReadMentalModels: func(_ context.Context, ids []any, n int) (*pyjson.OrderedMap, error) {
			f.note(fmt.Sprintf("read_mental_models(%v,%d)", ids, n))
			return object("mental_models", []any{}), nil
		},
		SearchObservations: func(_ context.Context, q any, n int) (*pyjson.OrderedMap, error) {
			f.note(fmt.Sprintf("search_observations(%v,%d)", q, n))
			text := "Ilse grows pumpkins."
			if f.big > 0 {
				text = strings.Repeat("pumpkin ", f.big)
			}
			o := object("id", obsID, "text", text)
			return object("query", q, "count", 1, "observations", []any{o}, "source_facts", pyjson.NewOrderedMap(),
				"is_stale", false, "freshness", "up_to_date"), nil
		},
		Recall: func(_ context.Context, q any, n, c int) (*pyjson.OrderedMap, []knowledge.Picture, error) {
			f.note(fmt.Sprintf("recall(%v,%d,%d)", q, n, c))
			if f.recallErr != nil {
				return nil, nil, f.recallErr
			}
			m := object("id", memID, "text", "Ilse gave a pumpkin away.", "fact_type", "world")
			return object("query", q, "memories", []any{m}, "chunks", pyjson.NewOrderedMap()), nil, nil
		},
		Expand: func(_ context.Context, ids []any) (*pyjson.OrderedMap, error) {
			f.note(fmt.Sprintf("expand(%v)", ids))
			return object("results", []any{}), nil
		},
	}
}

func newParams(s *scripted, ft *fakeTools) Params {
	name := "bank"
	enc, err := tokenizer.Get("o200k_base")
	if err != nil {
		panic(err)
	}
	return Params{Encoding: enc,
		LLM:   &llm.Provider{Name: "openrouter", Model: "openai/gpt-6-luna", Impl: s},
		Query: "What does Ilse grow?", BankID: "b", Profile: reflectp.BankProfile{Name: &name},
		Tools: ft.funcs(), MaxIterations: 10, IncludeObservations: true, IncludeRecall: true, StoreDocumentText: true,
		Budget: "mid", MaxContextTokens: 100_000, ReflectID: "t", TZ: time.UTC,
		Clock: clock.NewFixed(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)),
	}
}

func choiceName(c llm.ToolChoice) string {
	if c.FunctionName != "" {
		return c.FunctionName
	}
	return string(c.Mode)
}

func choices(s *scripted) []string {
	out := make([]string, len(s.seen))
	for i, t := range s.seen {
		out[i] = t.scope + ":" + choiceName(t.choice)
	}
	return out
}

func lastToolContent(msgs []llm.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "tool" {
			return msgs[i].Content
		}
	}
	return ""
}

func obsCall(id string) llm.ToolCall {
	return call(id, "search_observations", "reason", "r", "query", "Ilse")
}
func recallCall(id string) llm.ToolCall { return call(id, "recall", "reason", "r", "query", "Ilse") }
func ready(id string, found bool) llm.ToolCall {
	return call(id, "answer_ready", "reason", "r", "answer_found", found)
}
func done(id string) llm.ToolCall { return call(id, "done", "answer", "pumpkins") }

// TestAgentTable walks the loop's transitions (06 §6.2, "Termination summary") on scripted turns.
func TestAgentTable(t *testing.T) {
	overflow := errors.New("Error code: 400 - This model's maximum context length is 8192 tokens.")
	cases := []struct {
		name    string
		turns   []turn
		setup   func(*Params, *fakeTools)
		exit    string
		iters   int
		choices []string
		err     string
		check   func(t *testing.T, a *agent, s *scripted, ft *fakeTools)
	}{
		{
			name:  "answer_ready after search and recall -> closing done",
			turns: []turn{{calls: []llm.ToolCall{obsCall("a")}}, {calls: []llm.ToolCall{recallCall("b")}}, {calls: []llm.ToolCall{ready("c", true)}}, {calls: []llm.ToolCall{done("d")}}},
			exit:  exitFinish, iters: 3,
			choices: []string{"reflect_tool_call:search_observations", "reflect_tool_call:recall", "reflect_tool_call:required", "reflect:done"},
			check: func(t *testing.T, a *agent, s *scripted, _ *fakeTools) {
				last := s.seen[3]
				if got := last.messages[len(last.messages)-1]; got.Role != "user" || !strings.Contains(got.Content, "What does Ilse grow?") {
					t.Fatalf("closing request does not end with the done request prompt: %+v", got)
				}
				if a.closing == nil || len(a.closing.ToolCalls) != 1 || a.closing.ToolCalls[0].Name != "done" {
					t.Fatalf("closing reply %+v", a.closing)
				}
				if len(a.llmTrace) != 4 || a.llmTrace[3].Scope != "closing_done" || a.llmTrace[0].Scope != "agent_1" {
					t.Fatalf("llm trace %+v", a.llmTrace)
				}
				if a.llmTrace[0].Seq != 0 || a.toolTrace[0].Seq != 1 || a.llmTrace[1].Seq != 2 || a.toolTrace[1].Seq != 3 {
					t.Fatalf("trace order %+v %+v", a.llmTrace, a.toolTrace)
				}
				if a.usage.InputTokens != 40 || a.usage.TotalTokens != 44 {
					t.Fatalf("usage %+v", a.usage)
				}
			},
		},
		{
			name:  "answer_ready before any search -> search-first error",
			turns: []turn{{calls: []llm.ToolCall{ready("a", true)}}, {calls: []llm.ToolCall{obsCall("b")}}, {calls: []llm.ToolCall{recallCall("c")}}, {calls: []llm.ToolCall{ready("d", true)}}, {calls: []llm.ToolCall{done("e")}}},
			exit:  exitFinish, iters: 4,
			choices: []string{"reflect_tool_call:search_observations", "reflect_tool_call:recall", "reflect_tool_call:required", "reflect_tool_call:required", "reflect:done"},
			check: func(t *testing.T, a *agent, s *scripted, _ *fakeTools) {
				if got := lastToolContent(s.seen[1].messages); got != reflectp.ErrorToolResult(reflectp.SearchFirstError) {
					t.Fatalf("search-first result %q", got)
				}
			},
		},
		{
			name: "answer_found false before recall -> recall forced",
			setup: func(p *Params, ft *fakeTools) {
				p.HasMentalModels = true
				ft.freshMM = true
			},
			turns: []turn{{calls: []llm.ToolCall{call("a", "search_mental_models", "reason", "r", "query", "q")}}, {calls: []llm.ToolCall{ready("b", false)}}, {calls: []llm.ToolCall{recallCall("c")}}, {calls: []llm.ToolCall{ready("d", false)}}, {calls: []llm.ToolCall{done("e")}}},
			exit:  exitFinish, iters: 4,
			choices: []string{"reflect_tool_call:search_mental_models", "reflect_tool_call:required", "reflect_tool_call:recall", "reflect_tool_call:required", "reflect:done"},
			check: func(t *testing.T, a *agent, s *scripted, _ *fakeTools) {
				first := lastToolContent(s.seen[1].messages)
				if !strings.Contains(first, `"guidance": "`+reflectp.FreshPagesGuidance+`"`) {
					t.Fatalf("fresh pages result lacks guidance: %s", first)
				}
			},
		},
		{
			name: "answer_found as string false counts",
			setup: func(p *Params, ft *fakeTools) {
				p.HasMentalModels = true
				ft.freshMM = true
			},
			turns: []turn{{calls: []llm.ToolCall{call("a", "search_mental_models", "query", "q")}}, {calls: []llm.ToolCall{call("b", "answer_ready", "answer_found", " FALSE ")}}, {calls: []llm.ToolCall{recallCall("c")}}, {calls: []llm.ToolCall{ready("d", true)}}, {calls: []llm.ToolCall{done("e")}}},
			exit:  exitFinish, iters: 4,
			choices: []string{"reflect_tool_call:search_mental_models", "reflect_tool_call:required", "reflect_tool_call:recall", "reflect_tool_call:required", "reflect:done"},
		},
		{
			name: "stale mental models keep the ladder",
			setup: func(p *Params, _ *fakeTools) {
				p.HasMentalModels = true
			},
			turns: []turn{{calls: []llm.ToolCall{call("a", "search_mental_models", "query", "q")}}, {calls: []llm.ToolCall{obsCall("b")}}, {calls: []llm.ToolCall{recallCall("c")}}, {text: "I know enough."}, {calls: []llm.ToolCall{done("e")}}},
			exit:  exitFinish, iters: 4,
			choices: []string{"reflect_tool_call:search_mental_models", "reflect_tool_call:search_observations", "reflect_tool_call:recall", "reflect_tool_call:required", "reflect:done"},
		},
		{
			name: "high budget never releases",
			setup: func(p *Params, ft *fakeTools) {
				p.HasMentalModels, p.Budget = true, "HIGH"
				ft.freshMM = true
			},
			turns: []turn{{calls: []llm.ToolCall{call("a", "search_mental_models", "query", "q")}}, {calls: []llm.ToolCall{obsCall("b")}}, {calls: []llm.ToolCall{recallCall("c")}}, {calls: []llm.ToolCall{done("d")}}, {calls: []llm.ToolCall{done("e")}}},
			exit:  exitFinish, iters: 4,
			choices: []string{"reflect_tool_call:search_mental_models", "reflect_tool_call:search_observations", "reflect_tool_call:recall", "reflect_tool_call:required", "reflect:done"},
		},
		{
			name:  "no call ever -> ReflectToolCallError",
			turns: []turn{{text: "  I think pumpkins  "}},
			err: "Reflect needs a model that follows a response schema, but openrouter/openai/gpt-6-luna produced no usable call " +
				"during initial tool selection (iteration=1, tool_choice='search_observations', finish_reason='stop'). Response: 'I think pumpkins'",
		},
		{
			name:  "no call ever, empty reply",
			turns: []turn{{text: ""}},
			err: "Reflect needs a model that follows a response schema, but openrouter/openai/gpt-6-luna produced no usable call " +
				"during initial tool selection (iteration=1, tool_choice='search_observations', finish_reason='stop'). The model returned no content.",
		},
		{
			name:  "prose after a call -> closing done",
			turns: []turn{{calls: []llm.ToolCall{obsCall("a")}}, {text: "done"}, {calls: []llm.ToolCall{done("c")}}},
			exit:  exitFinish, iters: 2,
			choices: []string{"reflect_tool_call:search_observations", "reflect_tool_call:recall", "reflect:done"},
		},
		{
			name:  "iteration cap (low = 5) answers on the 5th iteration",
			setup: func(p *Params, _ *fakeTools) { p.MaxIterations = 5 },
			turns: []turn{{calls: []llm.ToolCall{obsCall("a")}}, {calls: []llm.ToolCall{recallCall("b")}}, {calls: []llm.ToolCall{obsCall("c")}}, {calls: []llm.ToolCall{recallCall("d")}}, {calls: []llm.ToolCall{done("e")}}},
			exit:  exitFinish, iters: 5,
			choices: []string{"reflect_tool_call:search_observations", "reflect_tool_call:recall", "reflect_tool_call:required", "reflect_tool_call:required", "reflect:done"},
			check: func(t *testing.T, a *agent, _ *scripted, _ *fakeTools) {
				if a.totalToolsCalled != 4 || len(a.toolTrace) != 4 || a.toolTrace[3].Iteration != 4 {
					t.Fatalf("tools %d trace %+v", a.totalToolsCalled, a.toolTrace)
				}
			},
		},
		{
			name:  "max_iterations 1 answers without a loop turn (no tool result: no closing call)",
			setup: func(p *Params, _ *fakeTools) { p.MaxIterations = 1 },
			exit:  exitSynthesis, iters: 1,
		},
		{
			name:  "done on a free turn -> closing done",
			turns: []turn{{calls: []llm.ToolCall{obsCall("a")}}, {calls: []llm.ToolCall{recallCall("b")}}, {calls: []llm.ToolCall{obsCall("c"), call("x", "functions.done", "answer", "x")}}, {calls: []llm.ToolCall{done("d")}}},
			exit:  exitFinish, iters: 3,
			check: func(t *testing.T, a *agent, _ *scripted, _ *fakeTools) {
				if a.totalToolsCalled != 2 {
					t.Fatalf("calls beside done ran: %d", a.totalToolsCalled)
				}
			},
		},
		{
			name: "context budget exceeded with evidence -> synthesis",
			setup: func(p *Params, ft *fakeTools) {
				p.MaxContextTokens, p.IncludeRecall = 3000, false
				ft.big = 3000
			},
			turns: []turn{{calls: []llm.ToolCall{obsCall("a")}}},
			exit:  exitSynthesis, iters: 2,
			check: func(t *testing.T, a *agent, _ *scripted, _ *fakeTools) {
				if a.compacted {
					t.Fatal("no forced step pending: nothing to compact")
				}
			},
		},
		{
			name: "compacted: forced recall runs, then synthesis",
			setup: func(p *Params, ft *fakeTools) {
				p.MaxContextTokens = 5000
				ft.big = 6000
			},
			turns: []turn{{calls: []llm.ToolCall{obsCall("a")}}, {calls: []llm.ToolCall{recallCall("b")}}},
			exit:  exitSynthesis, iters: 3,
			choices: []string{"reflect_tool_call:search_observations", "reflect_tool_call:recall"},
			check: func(t *testing.T, a *agent, s *scripted, _ *fakeTools) {
				if !a.compacted || lastToolContent(s.seen[1].messages) != reflectp.CompactedToolResult {
					t.Fatal("the observation result must be compacted before the forced recall")
				}
				if out := a.contextHistory[0].Output.(*pyjson.OrderedMap); out.Len() == 0 {
					t.Fatal("context history keeps the full result")
				}
			},
		},
		{
			name:  "context overflow error -> synthesis",
			turns: []turn{{calls: []llm.ToolCall{obsCall("a")}}, {err: overflow}},
			exit:  exitSynthesis, iters: 2,
			check: func(t *testing.T, a *agent, _ *scripted, _ *fakeTools) {
				if a.llmTrace[1].Scope != "agent_2_err" {
					t.Fatalf("trace %+v", a.llmTrace)
				}
			},
		},
		{
			name:  "one LLM error is retried in place",
			turns: []turn{{err: errors.New("boom")}, {calls: []llm.ToolCall{obsCall("a")}}, {calls: []llm.ToolCall{recallCall("b")}}, {calls: []llm.ToolCall{ready("c", true)}}, {calls: []llm.ToolCall{done("d")}}},
			exit:  exitFinish, iters: 3,
			choices: []string{"reflect_tool_call:search_observations", "reflect_tool_call:search_observations", "reflect_tool_call:recall", "reflect_tool_call:required", "reflect:done"},
		},
		{
			name:  "two LLM errors in a row raise",
			turns: []turn{{calls: []llm.ToolCall{obsCall("a")}}, {err: errors.New("boom 1")}, {err: errors.New("boom 2")}},
			err:   "boom 2",
		},
		{
			name: "tool exception -> ReflectToolExecutionError",
			setup: func(_ *Params, ft *fakeTools) {
				ft.recallErr = errors.New("embeddings down")
			},
			turns: []turn{{calls: []llm.ToolCall{obsCall("a")}}, {calls: []llm.ToolCall{recallCall("b")}}},
			err:   "Reflect tool 'recall' failed on iteration 2: embeddings down",
		},
		{
			name: "invented tool and repeated ids",
			turns: []turn{
				{calls: []llm.ToolCall{call("dup", "search_observations", "query", "Ilse"), call("dup", "search_web", "query", "x"), call("", "recall", "query", "Ilse")}},
				{calls: []llm.ToolCall{call("dup", "recall", "query", "again")}},
				{calls: []llm.ToolCall{ready("r", true)}},
				{calls: []llm.ToolCall{done("d")}},
			},
			exit: exitFinish, iters: 3,
			check: func(t *testing.T, a *agent, _ *scripted, _ *fakeTools) {
				var ids []string
				var toolMsgs []string
				for _, m := range a.messages {
					for _, c := range m.ToolCalls {
						ids = append(ids, c.ID)
					}
					if m.Role == "tool" {
						toolMsgs = append(toolMsgs, m.ToolCallID+"="+m.Content[:min(len(m.Content), 40)])
					}
				}
				if want := "dup dup_1 toolcall_2 dup_0"; strings.Join(ids, " ") != want {
					t.Fatalf("wire ids %v, want %s", ids, want)
				}
				if !strings.HasPrefix(toolMsgs[1], `dup_1={"error": "Tool 'search_web' is not`) {
					t.Fatalf("tool messages %v", toolMsgs)
				}
				if a.totalToolsCalled != 3 {
					t.Fatalf("tools called %d", a.totalToolsCalled)
				}
			},
		},
		{
			name:  "cancellation between iterations",
			setup: func(*Params, *fakeTools) {},
			turns: []turn{{calls: []llm.ToolCall{obsCall("a")}}},
			err:   "context canceled",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &scripted{turns: tc.turns}
			ft := &fakeTools{}
			p := newParams(s, ft)
			if tc.setup != nil {
				tc.setup(&p, ft)
			}
			ctx := context.Background()
			if tc.name == "cancellation between iterations" {
				c, cancel := context.WithCancel(ctx)
				ctx = c
				p.Tools.SearchObservations = func(context.Context, any, int) (*pyjson.OrderedMap, error) {
					cancel()
					return object("observations", []any{}), nil
				}
			}
			a, _, err := run(ctx, p)
			if tc.err != "" {
				if err == nil || err.Error() != tc.err {
					t.Fatalf("err %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("err %v", err)
			}
			if a.exit != tc.exit {
				t.Fatalf("exit %q, want %q (choices %v)", a.exit, tc.exit, choices(s))
			}
			if tc.choices != nil && strings.Join(choices(s), ",") != strings.Join(tc.choices, ",") {
				t.Fatalf("choices\n got %v\nwant %v", choices(s), tc.choices)
			}
			if tc.check != nil {
				tc.check(t, a, s, ft)
			}
		})
	}
}

func TestToolArguments(t *testing.T) {
	ft := &fakeTools{}
	s := &scripted{}
	p := newParams(s, ft)
	p.HasMentalModels = true
	a, err := newAgent(p)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		args *pyjson.OrderedMap
		tool string
		want string
	}{
		{args("query", "q"), "recall", "recall(q,2048,1000)"},
		{args("query", "q", "max_tokens", "  4_000 ", "max_chunk_tokens", 99999.9), "recall", "recall(q,3000,3000)"},
		{args("query", "q", "max_tokens", "null", "max_chunk_tokens", 0), "recall", "recall(q,2048,1000)"},
		{args("query", "q", "max_tokens", "12x"), "recall", `{"error": "max_tokens must be an integer or null-like value"}`},
		{args("query", "q", "max_tokens", []any{int64(5)}), "recall", `{"error": "max_tokens must be an integer or null-like value"}`},
		{args("query", "q", "max_tokens", int64(1)), "search_observations", "search_observations(q,1000)"},
		{args("query", "q", "max_results", true), "search_mental_models", "search_mental_models(q,1)"},
		{args("query", "q", "max_results", "٣"), "search_mental_models", "search_mental_models(q,3)"},
		{args("query", ""), "recall", `{"error": "recall requires a query parameter"}`},
		{args("query", int64(5)), "search_observations", "search_observations(5,5000)"},
		{args("mental_model_ids", "mm-1"), "read_mental_models", "read_mental_models([mm-1],6000)"},
		{args("mental_model_ids", object()), "read_mental_models", `{"error": "read_mental_models requires mental_model_ids"}`},
		{args("memory_ids", true), "expand", `{"error": "expand requires memory_ids"}`},
		{args("memory_ids", "m1", "depth", "document"), "expand", "expand([m1])"},
		{args("memory_ids", []any{"m1", "m2"}), "expand", "expand([m1 m2])"},
		{args(), "answer_ready", `{"error": "Unknown tool: answer_ready"}`},
		{args(), "call=functions.search_web<|x", `{"error": "Tool 'search_web' is not available. Use only the tools provided to you."}`},
	}
	for _, c := range cases {
		ft.calls = nil
		out, _, err := a.executeTool(context.Background(), c.tool, c.args, 3000)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if len(ft.calls) == 1 {
			got = ft.calls[0]
		} else {
			got, _ = pyjson.Dumps(out, pyjson.Options{})
		}
		if got != c.want {
			t.Errorf("%s %v: got %s want %s", c.tool, c.args, got, c.want)
		}
	}
}

func TestResolveToolArgCeiling(t *testing.T) {
	for _, c := range []struct{ remaining, n, want int }{
		{100000, 1, 16000}, {9000, 2, 4500}, {9001, 2, 4500}, {500, 1, 1000}, {-5000, 3, 1000}, {50000, 0, 16000},
	} {
		if got := resolveToolArgCeiling(c.remaining, c.n); got != c.want {
			t.Errorf("ceiling(%d,%d) = %d, want %d", c.remaining, c.n, got, c.want)
		}
	}
}

func TestUniqueToolCallIDs(t *testing.T) {
	emitted := map[string]bool{"a": true, "a_0": true}
	got := uniqueToolCallIDs([]llm.ToolCall{{ID: " a "}, {ID: ""}, {ID: "b"}, {ID: "b"}}, emitted)
	if want := "a_0_1 toolcall_1 b b_3"; strings.Join(got, " ") != want {
		t.Fatalf("got %v want %s", got, want)
	}
}

func TestNormalizeToolName(t *testing.T) {
	for in, want := range map[string]string{"functions.done": "done", "call=functions.done": "done", "call=done": "done",
		"done<|channel|>commentary": "done", "recall": "recall"} {
		if got := normalizeToolName(in); got != want {
			t.Errorf("%q -> %q", in, got)
		}
	}
}

var keysPicture = []knowledge.Picture{{Label: "Picture of keys.png", MediaType: "image/png", Data: []byte{0, 0, 0}}}

func pictureRecall(pictures []knowledge.Picture) func(context.Context, any, int, int) (*pyjson.OrderedMap, []knowledge.Picture, error) {
	return func(_ context.Context, q any, _, _ int) (*pyjson.OrderedMap, []knowledge.Picture, error) {
		d := object("source", "keys.png", "text", "[image passage: no text]", "picture", "Picture of keys.png")
		return object("documents", []any{d}, "query", q, "memories", []any{}), pictures, nil
	}
}

const keysParts = `[{"type": "text", "text": "Picture of keys.png"}, {"type": "image_url", "image_url": {"url": "data:image/png;base64,AAAA"}}]`

func dumped(t *testing.T, v any) string {
	t.Helper()
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// test_reflect_knowledge_pictures.py::test_knowledge_pictures_follow_the_results_as_images.
func TestPicturesFollowTheResults(t *testing.T) {
	for _, pictures := range [][]knowledge.Picture{keysPicture, nil} {
		s := &scripted{turns: []turn{{calls: []llm.ToolCall{recallCall("0")}}, {calls: []llm.ToolCall{done("1")}}, {calls: []llm.ToolCall{done("2")}}}}
		p := newParams(s, &fakeTools{})
		p.IncludeObservations = false
		p.Tools.Recall = pictureRecall(pictures)
		res, err := Run(context.Background(), p)
		if err != nil {
			t.Fatal(err)
		}
		msgs := s.seen[len(s.seen)-1].messages
		var at []int
		for i, m := range msgs {
			if m.Role == "user" && m.Parts != nil {
				at = append(at, i)
			}
		}
		if len(at) != len(pictures) {
			t.Fatalf("%d turns with pictures, want %d", len(at), len(pictures))
		}
		for _, i := range at {
			if got := dumped(t, msgs[i].Parts[1:]); got != keysParts || msgs[i-1].Role != "tool" {
				t.Errorf("after %s: %s", msgs[i-1].Role, got)
			}
		}
		text := lastToolContent(msgs)
		if !strings.Contains(text, "Picture of keys.png") || strings.Contains(text, "base64") {
			t.Errorf("tool result %s", text)
		}
		for _, c := range res.ToolTrace {
			if strings.Contains(dumped(t, c.Output), "base64") {
				t.Errorf("the trace of %s holds the picture", c.Tool)
			}
		}
	}
}

// test_reflect_knowledge_pictures.py::test_the_standalone_synthesis_gets_the_pictures_back.
func TestSynthesisGetsThePicturesBack(t *testing.T) {
	s := &scripted{turns: []turn{{calls: []llm.ToolCall{recallCall("0")}}, {text: "prose"}, {text: "prose again"}}, plain: []any{"4817"}}
	p := newParams(s, &fakeTools{})
	p.IncludeObservations = false
	p.Tools.Recall = pictureRecall(keysPicture)
	res, err := Run(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	last := s.calls[len(s.calls)-1].Messages
	parts := last[len(last)-1].Parts
	if res.Text != "4817" || len(parts) != 4 || dumped(t, parts[2:]) != keysParts {
		t.Errorf("%q, asked with %s", res.Text, dumped(t, parts))
	}
}

func TestMaxPictures(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		images           bool
		setting, reports *bool
		want             int
	}{{true, nil, &yes, 4}, {true, nil, &no, 0}, {true, nil, nil, 0}, {true, &yes, nil, 4}, {true, &no, &yes, 0}, {false, &yes, &yes, 0}} {
		s := &Service{LLM: &llm.Provider{Impl: &scripted{}, Vision: c.reports}, Tools: &tools.Tools{Static: &config.StaticConfig{
			ReflectKBSearchImages: c.images, ReflectLLMVision: c.setting, ReflectKBSearchMaxImages: 4}}}
		if got := s.maxPictures(); got != c.want {
			t.Errorf("%+v: %d", c, got)
		}
	}
}
