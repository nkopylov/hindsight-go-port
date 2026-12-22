package reflect

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/doc"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	reflectp "github.com/nkopylov/hindsight-go-port/internal/prompts/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// gathered are the loop turns that end with a closing done request: observations, recall,
// answer_ready.
func gathered() []turn {
	return []turn{{calls: []llm.ToolCall{obsCall("a")}}, {calls: []llm.ToolCall{recallCall("b")}}, {calls: []llm.ToolCall{ready("c", true)}}}
}

func withClosing(replies ...turn) []turn { return append(gathered(), replies...) }

func plainScopes(r *Result) []string {
	var out []string
	for _, c := range r.LLMTrace {
		out = append(out, c.Scope)
	}
	return out
}

func mustLoads(t *testing.T, s string) *pyjson.OrderedMap {
	t.Helper()
	v, err := pyjson.LoadsString(s)
	if err != nil {
		t.Fatal(err)
	}
	return v.(*pyjson.OrderedMap)
}

func noStructuredOutput(t *testing.T, r *Result, s *scripted) {
	t.Helper()
	for _, c := range s.calls {
		if c.Scope == "reflect_structured" {
			t.Fatal("structured call made")
		}
	}
	if r.Text == "" || r.StructuredOutput != nil || r.StructuredOutputError != nil {
		t.Fatalf("text %q structured %v error %v", r.Text, r.StructuredOutput, r.StructuredOutputError)
	}
}

func TestAnswerStep(t *testing.T) {
	longText := strings.Repeat("Ilse grows pumpkins behind the depot. ", 20)
	cases := []struct {
		name  string
		turns []turn
		plain []any
		setup func(*Params, *fakeTools)
		err   string
		check func(t *testing.T, r *Result, s *scripted)
	}{
		{
			name:  "done answer with cited handles",
			turns: withClosing(turn{calls: []llm.ToolCall{call("d", "done", "answer", " Pumpkins (o1, f1). ", "observation_ids", []any{"o1", "o9"}, "memory_ids", []any{"f1", true}, "mental_model_ids", "p1")}}),
			check: func(t *testing.T, r *Result, s *scripted) {
				if r.Text != "Pumpkins ("+obsID+", "+memID+")." {
					t.Fatalf("text %q", r.Text)
				}
				if strings.Join(r.UsedObservationIDs, ",") != obsID || strings.Join(r.UsedMemoryIDs, ",") != memID || len(r.UsedMentalModelIDs) != 0 {
					t.Fatalf("cited %v %v %v", r.UsedObservationIDs, r.UsedMemoryIDs, r.UsedMentalModelIDs)
				}
				if len(s.calls) != 0 || r.Iterations != 3 || r.ToolsCalled != 2 {
					t.Fatalf("plain calls %d iterations %d tools %d", len(s.calls), r.Iterations, r.ToolsCalled)
				}
			},
		},
		{
			name: "done markdown page becomes a document; unseen ids dropped",
			setup: func(p *Params, _ *fakeTools) {
				p.AnswerAsDocument = true
			},
			turns: withClosing(turn{calls: []llm.ToolCall{call("d", "done", "markdown", "## Crops\n\nPumpkins, per 11111111-2222-4333-8444-555555555555.\n")}}),
			check: func(t *testing.T, r *Result, _ *scripted) {
				if r.Document == nil || len(r.Document.Sections) != 1 || r.Document.Sections[0].Heading != "Crops" {
					t.Fatalf("document %+v", r.Document)
				}
				if !strings.Contains(r.Text, "per [unverified id].") || !strings.Contains(r.Document.Sections[0].Blocks[0].Text, "[unverified id]") {
					t.Fatalf("text %q doc %+v", r.Text, r.Document)
				}
			},
		},
		{
			name:  "empty closing done is asked for once more",
			turns: withClosing(turn{calls: []llm.ToolCall{call("d", "done", "answer_found", true)}}, turn{calls: []llm.ToolCall{call("d", "done", "answer", "Pumpkins.")}}),
			check: func(t *testing.T, r *Result, s *scripted) {
				last := s.seen[len(s.seen)-1].messages
				n := len(last)
				if last[n-3].Role != "user" || last[n-2].Role != "assistant" || last[n-2].ToolCalls[0].ID != "d" {
					t.Fatalf("re-ask messages %+v", last[n-3:])
				}
				want := reflectp.ErrorToolResult(reflectp.DoneEmptyInstruction + reflectp.MissingDoneAnswer(false))
				if last[n-1].Role != "tool" || last[n-1].ToolCallID != "d" || last[n-1].Content != want {
					t.Fatalf("re-ask result %+v", last[n-1])
				}
				if r.Text != "Pumpkins." || strings.Join(plainScopes(r), ",") != "agent_1,agent_2,agent_3,closing_done,closing_done" {
					t.Fatalf("text %q scopes %v", r.Text, plainScopes(r))
				}
			},
		},
		{
			name:  "empty closing done twice fails",
			turns: withClosing(turn{calls: []llm.ToolCall{call("d", "done", "answer_found", true)}}, turn{calls: []llm.ToolCall{call("d", "done", "answer", "  ")}}),
			err: "Reflect's done tool returned no answer (iteration 3, 2 tool call(s) made): the done call carried no usable " +
				"answer and no markdown page (finish_reason=tool_calls, argument keys: ['answer']). If the model's output was cut " +
				"off mid-tool-call, the answer field may have arrived empty; an empty markdown page produces the same signature.",
		},
		{
			name:  "malformed done payload on a completed reply is repaired",
			turns: withClosing(turn{calls: []llm.ToolCall{call("d", "done", "_raw", `{"answer": "Pumpkins.", "memory_ids": ["f1"}`)}}),
			check: func(t *testing.T, r *Result, _ *scripted) {
				if r.Text != "Pumpkins." || strings.Join(r.UsedMemoryIDs, ",") != memID {
					t.Fatalf("text %q ids %v", r.Text, r.UsedMemoryIDs)
				}
			},
		},
		{
			name: "undecodable done payload twice fails with the document error",
			turns: withClosing(turn{calls: []llm.ToolCall{call("d", "done", "_raw", "[[")}},
				turn{calls: []llm.ToolCall{call("d", "done", "_raw", "[[")}}),
			err: "arguments: not valid JSON (Expecting value at char 2 of 2); check the closing brackets",
		},
		{
			name:  "closing call fails: the standalone synthesis answers",
			turns: withClosing(turn{err: errors.New("boom")}),
			plain: []any{"  Pumpkins (o1).  "},
			check: func(t *testing.T, r *Result, s *scripted) {
				if r.Text != "Pumpkins ("+obsID+")." {
					t.Fatalf("text %q", r.Text)
				}
				if len(s.calls) != 1 || s.calls[0].Scope != "reflect" || s.calls[0].Messages[0].Role != "system" {
					t.Fatalf("calls %+v", s.calls)
				}
				if got := strings.Join(plainScopes(r), ","); got != "agent_1,agent_2,agent_3,final" {
					t.Fatalf("scopes %s", got)
				}
				if r.Usage.InputTokens != 130 || r.Usage.TotalTokens != 138 {
					t.Fatalf("usage %+v", r.Usage)
				}
			},
		},
		{
			name:  "empty synthesis fails",
			turns: withClosing(turn{err: errors.New("boom")}),
			plain: []any{"   "},
			err:   "Reflect's final synthesis returned no text after 3 iteration(s) over 1 context chunk(s).",
		},
		{
			name:  "synthesis over budget is rewritten as text",
			setup: func(p *Params, _ *fakeTools) { p.MaxTokens = ptr(10) },
			turns: withClosing(turn{err: errors.New("boom")}),
			plain: []any{longText, "  Pumpkins.  "},
			check: func(t *testing.T, r *Result, s *scripted) {
				if r.Text != "Pumpkins." || strings.Join(plainScopes(r), ",") != "agent_1,agent_2,agent_3,final,final_rewrite" {
					t.Fatalf("text %q scopes %v", r.Text, plainScopes(r))
				}
				if want := reflectp.LengthRewriteMessages(pyStrip(longText), "What does Ilse grow?", false, 10); s.calls[1].Messages[1].Content != want[1].Content {
					t.Fatalf("rewrite request %q", s.calls[1].Messages[1].Content)
				}
				if !strings.Contains(s.calls[1].Messages[1].Content, "Question:\nWhat does Ilse grow?\n\nText to rewrite:") {
					t.Fatalf("rewrite request without the question %q", s.calls[1].Messages[1].Content)
				}
			},
		},
		{
			name:  "empty text rewrite keeps the answer",
			setup: func(p *Params, _ *fakeTools) { p.MaxTokens = ptr(10) },
			turns: withClosing(turn{calls: []llm.ToolCall{call("d", "done", "answer", longText)}}),
			plain: []any{"   "},
			check: func(t *testing.T, r *Result, _ *scripted) {
				if r.Text != pyStrip(longText) || r.LLMTrace[len(r.LLMTrace)-1].Scope != "final_rewrite" {
					t.Fatalf("text %q trace %v", r.Text, plainScopes(r))
				}
			},
		},
		{
			name: "document over budget is shortened as sections after one re-ask",
			setup: func(p *Params, _ *fakeTools) {
				p.AnswerAsDocument, p.MaxTokens = true, ptr(10)
			},
			turns: withClosing(turn{calls: []llm.ToolCall{call("d", "done", "markdown", "## Crops\n\n"+longText)}}),
			plain: []any{"no json here", `{"sections": [{"heading": "Crops", "level": 2, "blocks": ["Pumpkins."]}]}`},
			check: func(t *testing.T, r *Result, s *scripted) {
				if r.Text != "## Crops\n\nPumpkins." || r.Document == nil || r.Document.Sections[0].Blocks[0].Text != "Pumpkins." {
					t.Fatalf("text %q doc %+v", r.Text, r.Document)
				}
				m := s.calls[1].Messages
				if len(m) != 4 || m[2].Content != "no json here" || !strings.Contains(m[3].Content, "(response): not JSON (Expecting value)") {
					t.Fatalf("re-ask %+v", m)
				}
				if r.Usage.InputTokens != 40+200 {
					t.Fatalf("usage %+v", r.Usage)
				}
			},
		},
		{
			name: "document rewrite refused twice keeps the document",
			setup: func(p *Params, _ *fakeTools) {
				p.AnswerAsDocument, p.MaxTokens = true, ptr(10)
			},
			turns: withClosing(turn{calls: []llm.ToolCall{call("d", "done", "markdown", "## Crops\n\n"+longText)}}),
			plain: []any{"[]", `{"sections": []}`},
			check: func(t *testing.T, r *Result, s *scripted) {
				if !strings.HasPrefix(r.Text, "## Crops\n\nIlse grows") || r.LLMTrace[len(r.LLMTrace)-1].Scope != "final_rewrite" {
					t.Fatalf("text %q", r.Text)
				}
				if !strings.Contains(s.calls[0].Messages[1].Content, "Question:\nWhat does Ilse grow?\n\nDocument to shorten:") {
					t.Fatalf("trim request without the question %q", s.calls[0].Messages[1].Content)
				}
			},
		},
		{
			name: "structured output after the done answer",
			setup: func(p *Params, _ *fakeTools) {
				p.ResponseSchema = object("type", "object", "properties", object("crop", object("type", "string")), "required", []any{"crop"})
				temp := 0.9
				p.Temperature = &temp
				p.MaxTokens = ptr(4096)
			},
			turns: withClosing(turn{calls: []llm.ToolCall{done("d")}}),
			plain: []any{object("crop", "pumpkin")},
			check: func(t *testing.T, r *Result, s *scripted) {
				c := s.calls[0]
				if c.Scope != "reflect_structured" || c.ResponseFormat.FormatName() != "StructuredResponse" || !c.SkipValidation ||
					c.MaxRetries != 1 || c.InitialBackoff != 0.25 || c.MaxBackoff != 1 || *c.Temperature != 0 || *c.MaxCompletionTokens != 4096 {
					t.Fatalf("call %+v", c)
				}
				if r.StructuredOutput == nil || r.StructuredOutputError != nil || r.Usage.InputTokens != 140 {
					t.Fatalf("structured %v %v usage %+v", r.StructuredOutput, r.StructuredOutputError, r.Usage)
				}
			},
		},
		{
			name: "structured output that is not an object is an error",
			setup: func(p *Params, _ *fakeTools) {
				p.ResponseSchema = object("properties", object("crop", object("type", "string")))
			},
			turns: withClosing(turn{calls: []llm.ToolCall{done("d")}}),
			plain: []any{[]any{int64(1), int64(2)}},
			check: func(t *testing.T, r *Result, _ *scripted) {
				want := "ValidationError: 1 validation error for StructuredOutputResult\nstructured_output\n  Input should be a valid dictionary " +
					"[type=dict_type, input_value=[1, 2], input_type=list]\n    For further information visit https://errors.pydantic.dev/2.14/v/dict_type"
				if r.StructuredOutput != nil || r.StructuredOutputError == nil || *r.StructuredOutputError != want {
					t.Fatalf("error %v", r.StructuredOutputError)
				}
			},
		},
		{
			name: "schema without properties makes no call",
			setup: func(p *Params, _ *fakeTools) {
				p.ResponseSchema = object("type", "object")
			},
			turns: withClosing(turn{calls: []llm.ToolCall{done("d")}}),
			check: func(t *testing.T, r *Result, s *scripted) {
				if len(s.calls) != 0 || r.StructuredOutputError == nil || *r.StructuredOutputError != "response_schema declares no properties" {
					t.Fatalf("calls %d error %v", len(s.calls), r.StructuredOutputError)
				}
			},
		},
		{
			name: "empty schema after done is no schema",
			setup: func(p *Params, _ *fakeTools) {
				p.ResponseSchema = object()
			},
			turns: withClosing(turn{calls: []llm.ToolCall{done("d")}}),
			check: noStructuredOutput,
		},
		{
			name: "empty schema after the forced synthesis is no schema",
			setup: func(p *Params, _ *fakeTools) {
				p.MaxIterations = 1
				p.ResponseSchema = object()
			},
			plain: []any{"Ilse grows pumpkins."},
			check: noStructuredOutput,
		},
		{
			name: "structured call failure is reported, not raised",
			setup: func(p *Params, _ *fakeTools) {
				p.ResponseSchema = object("properties", object("crop", object("type", "string")))
			},
			turns: withClosing(turn{calls: []llm.ToolCall{done("d")}}),
			plain: []any{&llm.ResponseError{Msg: "bad json"}},
			check: func(t *testing.T, r *Result, _ *scripted) {
				if r.StructuredOutputError == nil || *r.StructuredOutputError != "ProviderResponseError: bad json" {
					t.Fatalf("error %v", r.StructuredOutputError)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &scripted{turns: tc.turns, plain: tc.plain}
			ft := &fakeTools{}
			p := newParams(s, ft)
			if tc.setup != nil {
				tc.setup(&p, ft)
			}
			_, r, err := run(context.Background(), p)
			if tc.err != "" {
				if err == nil || err.Error() != tc.err {
					t.Fatalf("err %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.check != nil {
				tc.check(t, r, s)
			}
		})
	}
}

func pyStrip(s string) string { return strings.TrimSpace(s) }

// TestSplitSynthesis runs the map calls of an over-budget history in parallel and hands their
// claims to the reduce call in chunk order, whatever order they finish in.
func TestSplitSynthesis(t *testing.T) {
	s := &scripted{turns: []turn{{calls: []llm.ToolCall{obsCall("a")}}}}
	ft := &fakeTools{}
	p := newParams(s, ft)
	p.IncludeRecall = false
	p.MaxContextTokens = 2200
	many := make([]any, 40)
	for i := range many {
		many[i] = object("id", fmt.Sprintf("6f1d3c2a-0000-4000-8000-%012d", i+10), "text", strings.Repeat(fmt.Sprintf("crop %d ", i), 30))
	}
	p.Tools.SearchObservations = func(_ context.Context, q any, _ int) (*pyjson.OrderedMap, error) {
		return object("query", q, "count", len(many), "observations", many), nil
	}
	a, err := newAgent(p)
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.loopRun(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	chunks := reflectp.SplitContextHistory(p.Encoding, a.contextHistory, p.MaxContextTokens)
	if len(chunks) < 2 {
		t.Fatalf("history fits one chunk (%d)", len(chunks))
	}
	var want []string
	want = append(want, "agent_1")
	for i := range chunks {
		want = append(want, fmt.Sprintf("final_map_%d", i+1))
	}
	want = append(want, "final")
	if got := plainScopes(res); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("scopes %v, want %v", got, want)
	}
	if len(s.calls) != len(chunks)+1 {
		t.Fatalf("%d plain calls", len(s.calls))
	}
	for _, c := range s.calls[:len(chunks)] {
		if c.Messages[0].Content != reflectp.ClaimsSystemPrompt || c.Temperature != nil {
			t.Fatalf("map call %+v", c)
		}
	}
	reduce := s.calls[len(chunks)].Messages[1].Content
	if !strings.Contains(reduce, "### Evidence pass 1:\npumpkins") || !strings.Contains(reduce, fmt.Sprintf("### Evidence pass %d:\npumpkins", len(chunks))) {
		t.Fatalf("reduce prompt %s", reduce)
	}
}

func TestDocumentFromRewrite(t *testing.T) {
	for in, want := range map[string]string{
		"   ":                              "(response): empty",
		"nope":                             "(response): not JSON (Expecting value)",
		`{"sections": []}`:                 "(response): expected an object with a non-empty 'sections' array",
		`[1]`:                              "(response): expected an object with a non-empty 'sections' array",
		`{"sections": [{"blocks": [""]}]}`: "(response): the sections rendered to nothing",
	} {
		_, err := documentFromRewrite(in)
		var inv *doc.SectionsInvalidError
		if !errors.As(err, &inv) || inv.Error() != want {
			t.Errorf("%q: %v, want %q", in, err, want)
		}
	}
	got, err := documentFromRewrite("```json\n{\"sections\": [{\"heading\": \"# A\", \"level\": 2, \"blocks\": [\"x\"]}]}\n```")
	if err != nil || got.Markdown != "## A\n\nx" {
		t.Fatalf("%q %v", got.Markdown, err)
	}
	_ = mustLoads
}

func TestClosingDoneUsable(t *testing.T) {
	done := func(args string) *llm.ToolCallResult {
		return &llm.ToolCallResult{ToolCalls: []llm.ToolCall{{ID: "c1", Name: "done", Arguments: mustLoads(t, args)}}, FinishReason: "stop"}
	}
	prose := "prose"
	for _, c := range []struct {
		reply *llm.ToolCallResult
		want  bool
	}{
		{done(`{"markdown": "# P\n\nx"}`), true}, {done(`{"_raw": "not json"}`), false},
		{done(`{"answer_found": true}`), false}, {&llm.ToolCallResult{Content: &prose}, false},
	} {
		if got := closingDoneUsable(c.reply, true); got != c.want {
			t.Errorf("%+v: %v", c.reply, got)
		}
	}
}
