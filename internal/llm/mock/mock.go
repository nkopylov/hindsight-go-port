// Package mock is the in-process test provider: it logs every call and answers from a callback,
// a fixed response, or canned replies built from the prompt (facts, consolidation, tool calls).
package mock

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const (
	mockText     = "mock response"
	thinkText    = "Based on the available information, the answer is related to the context provided."
	inputTokens  = 10
	outputTokens = 5
)

// Model is a response format backed by a model class: Validate builds an instance from a decoded
// JSON object, as calling the class with those keyword arguments does.
type Model interface {
	llm.ResponseFormat
	Validate(v any) (any, error)
}

// Call is one logged call. ResponseFormat is "None" for a call without one; Tools is non-nil
// only for CallWithTools.
type Call struct {
	Provider       string
	Model          string
	Messages       []llm.Message
	ResponseFormat string
	Tools          []string
	Scope          string
	Temperature    *float64
}

// LLM implements llm.Interface. An exception set with SetMockException is raised by every
// later call until ClearMockCalls.
type LLM struct {
	Provider string
	Model    string
	Recorder llm.Recorder

	mu        sync.Mutex
	calls     []Call
	response  any
	exception error
	callback  func(msgs []llm.Message, scope string) any
}

// New returns a mock provider; provider and model only label the call log and traces.
func New(provider, model string) *LLM { return &LLM{Provider: provider, Model: model} }

// SetResponseCallback makes every call answer with fn(messages, scope).
func (m *LLM) SetResponseCallback(fn func(msgs []llm.Message, scope string) any) {
	m.mu.Lock()
	m.callback = fn
	m.mu.Unlock()
}

// SetMockResponse makes every call answer with v; nil unsets it. For CallWithTools v may be a
// *llm.ToolCallResult or a list of {"name", "arguments"} objects.
func (m *LLM) SetMockResponse(v any) {
	m.mu.Lock()
	m.response = v
	m.mu.Unlock()
}

// SetMockException makes every later call fail with err after it is logged.
func (m *LLM) SetMockException(err error) {
	m.mu.Lock()
	m.exception = err
	m.mu.Unlock()
}

// MockCalls returns the call log.
func (m *LLM) MockCalls() []Call {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Call(nil), m.calls...)
}

// ClearMockCalls empties the log and unsets the response, exception and callback.
func (m *LLM) ClearMockCalls() {
	m.mu.Lock()
	m.calls, m.response, m.exception, m.callback = nil, nil, nil, nil
	m.mu.Unlock()
}

func (m *LLM) VerifyConnection(context.Context) error { return nil }
func (m *LLM) SupportsAttemptScopedConcurrency() bool { return false }
func (m *LLM) Cleanup() error                         { return nil }

type state struct {
	response  any
	exception error
	callback  func([]llm.Message, string) any
}

func (m *LLM) log(c Call) state {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, c)
	return state{m.response, m.exception, m.callback}
}

func (m *LLM) record(ctx context.Context, r llm.CallRecord) {
	if m.Recorder == nil {
		return
	}
	r.Provider, r.Model = m.Provider, m.Model
	r.Usage = llm.TokenUsage{InputTokens: inputTokens, OutputTokens: outputTokens}
	m.Recorder.RecordLLMCall(ctx, r)
}

func formatName(f llm.ResponseFormat) string {
	if f == nil {
		return "None"
	}
	return f.FormatName()
}

// Call answers, in order of precedence: the callback, the fixed response, canned facts for
// retain_extract_facts with SkipValidation, canned observations for consolidation, a "keep"
// verdict for consolidation_dedup, a fixed reflect answer for memory_think, the format's default
// instance (or {"mock": true} when it has none), and finally "mock response".
func (m *LLM) Call(ctx context.Context, p llm.CallParams) (llm.Result, error) {
	st := m.log(Call{
		Provider: m.Provider, Model: m.Model, Messages: p.Messages, ResponseFormat: formatName(p.ResponseFormat),
		Scope: p.Scope, Temperature: p.Temperature,
	})
	if st.exception != nil {
		return llm.Result{}, st.exception
	}
	m.record(ctx, llm.CallRecord{
		Scope: p.Scope, Messages: p.Messages, ResponseContent: mockText, Duration: time.Millisecond, FinishReason: "stop",
	})
	content, err := m.content(p, st)
	if err != nil {
		return llm.Result{}, err
	}
	return llm.Result{
		Content: content,
		Usage:   llm.TokenUsage{InputTokens: inputTokens, OutputTokens: outputTokens, TotalTokens: inputTokens + outputTokens},
	}, nil
}

func (m *LLM) content(p llm.CallParams, st state) (any, error) {
	rf := p.ResponseFormat
	switch {
	case st.callback != nil:
		return st.callback(p.Messages, p.Scope), nil
	case st.response != nil:
		return st.response, nil
	case p.Scope == "retain_extract_facts" && p.SkipValidation:
		return BuildFacts(p.Messages), nil
	case p.Scope == "consolidation" && rf != nil:
		return BuildConsolidation(p.Messages, rf)
	case p.Scope == "consolidation_dedup" && rf != nil:
		kw := pyjson.NewOrderedMap()
		kw.Set("action", "keep")
		kw.Set("reason", "mock")
		return validate(rf, kw)
	case p.Scope == "memory_think":
		return thinkText, nil
	case rf != nil:
		if d, ok := rf.(interface{ DefaultInstance() *pyjson.OrderedMap }); ok {
			if v := d.DefaultInstance(); v != nil {
				return v, nil
			}
		}
		if v, err := validate(rf, pyjson.NewOrderedMap()); err == nil {
			return v, nil
		}
		fallback := pyjson.NewOrderedMap()
		fallback.Set("mock", true)
		return fallback, nil
	}
	return mockText, nil
}

// CallWithTools answers a tool-calling turn: the callback (a *llm.ToolCallResult as is, any other
// value as text), the fixed response, or the reply of a compliant tool-calling model.
func (m *LLM) CallWithTools(ctx context.Context, p llm.ToolCallParams) (*llm.ToolCallResult, error) {
	names := make([]string, len(p.Tools))
	for i, t := range p.Tools {
		names[i] = t.Name
	}
	st := m.log(Call{Provider: m.Provider, Model: m.Model, Messages: p.Messages, Tools: names, Scope: p.Scope, Temperature: p.Temperature})
	if st.exception != nil {
		return nil, st.exception
	}
	var res *llm.ToolCallResult
	switch {
	case st.callback != nil:
		v := st.callback(p.Messages, p.Scope)
		if r, ok := v.(*llm.ToolCallResult); ok {
			res = r
		} else {
			s := mockText
			if v != nil {
				s = pyStr(v)
			}
			res = &llm.ToolCallResult{Content: &s, FinishReason: "stop"}
		}
	case st.response != nil:
		switch r := st.response.(type) {
		case *llm.ToolCallResult:
			res = r
		case []any:
			calls, err := toolCalls(r)
			if err != nil {
				return nil, err
			}
			res = &llm.ToolCallResult{ToolCalls: calls, FinishReason: "tool_calls"}
		default:
			s := mockText
			res = &llm.ToolCallResult{Content: &s, FinishReason: "stop"}
		}
	default:
		res = compliantToolCall(p.Tools, p.ToolChoice, p.Messages)
	}
	if res.InputTokens == 0 {
		res.InputTokens = inputTokens
	}
	if res.OutputTokens == 0 {
		res.OutputTokens = outputTokens
	}
	var content any
	if res.Content != nil {
		content = *res.Content
	}
	m.record(ctx, llm.CallRecord{
		Scope: p.Scope, Messages: p.Messages, ResponseContent: content, Duration: 100 * time.Millisecond,
		FinishReason: res.FinishReason, ToolCalls: res.ToolCalls,
	})
	return res, nil
}

func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if s, err := pyfmt.Repr(v); err == nil {
		return s
	}
	return fmt.Sprint(v)
}

func toolCalls(items []any) ([]llm.ToolCall, error) {
	calls := make([]llm.ToolCall, len(items))
	for i, it := range items {
		tc, ok := it.(*pyjson.OrderedMap)
		if !ok {
			return nil, fmt.Errorf("mock: tool call %d is not an object", i)
		}
		v, ok := tc.Get("name")
		if !ok {
			return nil, fmt.Errorf("mock: tool call %d has no name", i)
		}
		name, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("mock: tool call %d name is not a string", i)
		}
		args := pyjson.NewOrderedMap()
		if a, ok := tc.Get("arguments"); ok {
			if args, ok = a.(*pyjson.OrderedMap); !ok {
				return nil, fmt.Errorf("mock: tool call %d arguments are not an object", i)
			}
		}
		calls[i] = llm.ToolCall{ID: fmt.Sprintf("mock_%d", i), Name: name, Arguments: args}
	}
	return calls, nil
}

var retrievalTools = map[string]bool{"search_mental_models": true, "search_observations": true, "recall": true}

// compliantToolCall answers like a model that honours a forced retrieval tool and otherwise
// finishes through "done" when it is offered.
func compliantToolCall(tools []llm.Tool, choice llm.ToolChoice, msgs []llm.Message) *llm.ToolCallResult {
	if choice.Mode == llm.ToolChoiceNamed && retrievalTools[choice.FunctionName] {
		args := pyjson.NewOrderedMap()
		args.Set("reason", "mock")
		args.Set("query", mockQuery(msgs))
		return &llm.ToolCallResult{
			ToolCalls:    []llm.ToolCall{{ID: "mock_forced", Name: choice.FunctionName, Arguments: args}},
			FinishReason: "tool_calls",
		}
	}
	for _, t := range tools {
		if t.Name == "done" {
			args := pyjson.NewOrderedMap()
			args.Set("answer", mockText)
			return &llm.ToolCallResult{
				ToolCalls:    []llm.ToolCall{{ID: "mock_done", Name: "done", Arguments: args}},
				FinishReason: "tool_calls",
			}
		}
	}
	s := mockText
	return &llm.ToolCallResult{Content: &s, FinishReason: "stop"}
}

func mockQuery(msgs []llm.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" && pyfmt.Strip(msgs[i].Content) != "" {
			return pyfmt.Slice(msgs[i].Content, 0, 200)
		}
	}
	return "mock query"
}

// SupportsVision implements llm.VisionReporter.
func (m *LLM) SupportsVision() *bool { yes := true; return &yes }
