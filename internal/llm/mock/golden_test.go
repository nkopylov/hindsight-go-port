package mock

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const goldenDir = "../../../testdata/prompts"

type runtimeError string

func (e runtimeError) Error() string { return string(e) }

func get(m *pyjson.OrderedMap, k string) any {
	v, _ := m.Get(k)
	return v
}

// messages converts golden messages; ok is false for list content, which Go messages cannot
// carry (P2-DV-6).
func messages(v any) ([]llm.Message, bool) {
	var out []llm.Message
	for _, e := range v.([]any) {
		m := e.(*pyjson.OrderedMap)
		c, ok := get(m, "content").(string)
		if !ok {
			return nil, false
		}
		out = append(out, llm.Message{Role: get(m, "role").(string), Content: c})
	}
	return out, true
}

func dumpMessages(msgs []llm.Message) []any {
	out := []any{}
	for _, m := range msgs {
		out = append(out, om("role", m.Role, "content", m.Content))
	}
	return out
}

func dumpValue(v any) any {
	if mv, ok := v.(modelValue); ok {
		return om("$model", mv.name, "value", mv.dump)
	}
	return v
}

func dumpUsage(u llm.TokenUsage) *pyjson.OrderedMap {
	return om("input_tokens", u.InputTokens, "output_tokens", u.OutputTokens, "total_tokens", u.TotalTokens,
		"cached_tokens", u.CachedTokens, "thoughts_tokens", u.ThoughtsTokens)
}

func dumpCalls(calls []Call) []any {
	out := []any{}
	for _, c := range calls {
		var temp any
		if c.Temperature != nil {
			temp = *c.Temperature
		}
		m := om("provider", c.Provider, "model", c.Model, "messages", dumpMessages(c.Messages))
		if c.Tools != nil {
			tools := []any{}
			for _, n := range c.Tools {
				tools = append(tools, n)
			}
			m.Set("tools", tools)
		} else {
			m.Set("response_format", c.ResponseFormat)
		}
		m.Set("scope", c.Scope)
		m.Set("temperature", temp)
		out = append(out, m)
	}
	return out
}

func newTestLLM(setup *pyjson.OrderedMap) *LLM {
	m := New("mock", "mock-model")
	if r := get(setup, "mock_response"); r != nil {
		m.SetMockResponse(r)
	}
	if e, _ := get(setup, "mock_exception").(string); e != "" {
		m.SetMockException(runtimeError(e))
	}
	return m
}

func errorResult(err error) *pyjson.OrderedMap {
	return om("error_class", "RuntimeError", "message", err.Error())
}

func toolChoice(s string) llm.ToolChoice {
	if name, ok := strings.CutPrefix(s, "named:"); ok {
		return llm.ToolChoice{Mode: llm.ToolChoiceNamed, FunctionName: name}
	}
	return llm.ToolChoice{Mode: llm.ToolChoiceMode(s)}
}

// render returns nil when the case cannot be expressed in Go.
func render(t *testing.T, builder string, args *pyjson.OrderedMap) any {
	ctx := context.Background()
	switch builder {
	case "mock.build_facts":
		msgs, ok := messages(get(args, "messages"))
		if !ok {
			return nil
		}
		return BuildFacts(msgs)
	case "mock.build_consolidation":
		msgs, ok := messages(get(args, "messages"))
		if !ok {
			return nil
		}
		v, err := BuildConsolidation(msgs, testFormat(get(args, "response_format").(string)))
		if err != nil {
			t.Fatal(err)
		}
		return dumpValue(v)
	case "mock.call":
		m := newTestLLM(get(args, "setup").(*pyjson.OrderedMap))
		results := []any{}
		for _, e := range get(args, "calls").([]any) {
			c := e.(*pyjson.OrderedMap)
			msgs, ok := messages(get(c, "messages"))
			if !ok {
				return nil
			}
			p := llm.CallParams{Messages: msgs, Scope: get(c, "scope").(string)}
			p.SkipValidation, _ = get(c, "skip_validation").(bool)
			if rf, ok := get(c, "response_format").(string); ok {
				p.ResponseFormat = testFormat(rf)
			}
			if tv, ok := get(c, "temperature").(float64); ok {
				p.Temperature = &tv
			}
			r, err := m.Call(ctx, p)
			if err != nil {
				results = append(results, errorResult(err))
				continue
			}
			results = append(results, om("content", dumpValue(r.Content), "usage", dumpUsage(r.Usage)))
		}
		return om("results", results, "calls", dumpCalls(m.MockCalls()))
	case "mock.call_with_tools":
		m := newTestLLM(get(args, "setup").(*pyjson.OrderedMap))
		var tools []llm.Tool
		for _, n := range get(args, "tools").([]any) {
			tools = append(tools, llm.Tool{Name: n.(string)})
		}
		results := []any{}
		for _, e := range get(args, "calls").([]any) {
			c := e.(*pyjson.OrderedMap)
			msgs, ok := messages(get(c, "messages"))
			if !ok {
				return nil
			}
			scope, _ := get(c, "scope").(string)
			if scope == "" {
				scope = "tools"
			}
			r, err := m.CallWithTools(ctx, llm.ToolCallParams{
				Messages: msgs, Tools: tools, Scope: scope, ToolChoice: toolChoice(get(c, "tool_choice").(string)),
			})
			if err != nil {
				results = append(results, errorResult(err))
				continue
			}
			var content any
			if r.Content != nil {
				content = *r.Content
			}
			calls := []any{}
			for _, tc := range r.ToolCalls {
				calls = append(calls, om("id", tc.ID, "name", tc.Name, "arguments", tc.Arguments))
			}
			results = append(results, om("content", content, "tool_calls", calls, "finish_reason", r.FinishReason,
				"input_tokens", r.InputTokens, "output_tokens", r.OutputTokens))
		}
		return om("results", results, "calls", dumpCalls(m.MockCalls()))
	}
	t.Fatalf("unknown builder %s", builder)
	return nil
}

func TestGolden(t *testing.T) {
	f, err := os.Open(filepath.Join(goldenDir, "cases.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	counts, skipped := map[string]int{}, []string{}
	for sc.Scan() {
		v, err := pyjson.Loads(sc.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		c := v.(*pyjson.OrderedMap)
		builder := get(c, "builder").(string)
		if !strings.HasPrefix(builder, "mock.") {
			continue
		}
		id := get(c, "id").(string)
		want, err := os.ReadFile(filepath.Join(goldenDir, "golden", id+".out"))
		if err != nil {
			t.Fatal(err)
		}
		t.Run(id, func(t *testing.T) {
			v := render(t, builder, get(c, "args").(*pyjson.OrderedMap))
			if v == nil {
				skipped = append(skipped, id)
				return
			}
			counts[builder]++
			got, err := pyjson.Dumps(v, pyjson.Options{Indent: pyjson.Spaces(1)})
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal([]byte(got), want) {
				t.Errorf("mismatch\npython:\n%s\ngo:\n%s", want, got)
			}
		})
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	t.Logf("compared %v; skipped (list content, P2-DV-6) %v", counts, skipped)
	if want := []string{"mock.build_facts/0025", "mock.call_with_tools/0003"}; strings.Join(skipped, ",") != strings.Join(want, ",") {
		t.Errorf("skipped %v, want %v", skipped, want)
	}
	if n := counts["mock.build_facts"] + counts["mock.build_consolidation"] + counts["mock.call"] + counts["mock.call_with_tools"]; n != 59 {
		t.Errorf("compared %d cases, want 59", n)
	}
}
