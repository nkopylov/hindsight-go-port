package mock

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

var _ llm.Interface = (*LLM)(nil)

type recorder struct{ records []llm.CallRecord }

func (r *recorder) RecordLLMCall(_ context.Context, c llm.CallRecord) {
	r.records = append(r.records, c)
}

func TestTraceRecords(t *testing.T) {
	ctx := context.Background()
	rec := &recorder{}
	m := New("mock", "mock-model")
	m.Recorder = rec
	msgs := []llm.Message{{Role: "user", Content: "Where does Anna work?"}}
	if _, err := m.Call(ctx, llm.CallParams{Messages: msgs, Scope: "retain_extract_facts", SkipValidation: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CallWithTools(ctx, llm.ToolCallParams{Messages: msgs, Scope: "reflect", Tools: []llm.Tool{{Name: "done"}}}); err != nil {
		t.Fatal(err)
	}
	m.SetMockException(errors.New("boom"))
	if _, err := m.Call(ctx, llm.CallParams{Messages: msgs, Scope: "memory"}); err == nil {
		t.Fatal("want the mock exception")
	}
	if len(rec.records) != 2 {
		t.Fatalf("records %d, want 2 (a raised call is traced by the wrapper)", len(rec.records))
	}
	c, tc := rec.records[0], rec.records[1]
	if c.ResponseContent != "mock response" || c.FinishReason != "stop" || c.Duration != time.Millisecond ||
		c.Usage.InputTokens != 10 || c.Usage.OutputTokens != 5 || c.Scope != "retain_extract_facts" || c.Model != "mock-model" {
		t.Errorf("call record %+v", c)
	}
	if tc.ResponseContent != nil || tc.FinishReason != "tool_calls" || tc.Duration != 100*time.Millisecond ||
		len(tc.ToolCalls) != 1 || tc.ToolCalls[0].Name != "done" {
		t.Errorf("tool record %+v", tc)
	}
}

func TestProviderWrapperTracesTheMockException(t *testing.T) {
	rec := &recorder{}
	m := New("mock", "mock-model")
	m.Recorder = rec
	p := &llm.Provider{Name: "mock", Model: "mock-model", Impl: m, Recorder: rec}
	boom := errors.New("boom")
	m.SetMockException(boom)
	for range 2 {
		if _, err := p.Call(context.Background(), llm.Request{Messages: []llm.Message{{Role: "user", Content: "q"}}}); !errors.Is(err, boom) {
			t.Fatalf("err %v, want the sticky exception", err)
		}
	}
	if len(rec.records) != 2 || rec.records[0].Err != boom || rec.records[0].Scope != "memory" {
		t.Errorf("records %+v", rec.records)
	}
	if calls := m.MockCalls(); len(calls) != 2 || calls[0].Scope != "memory" || calls[0].ResponseFormat != "None" {
		t.Errorf("calls %+v", calls)
	}
}

func TestClearMockCalls(t *testing.T) {
	ctx := context.Background()
	m := New("mock", "mock-model")
	m.SetMockException(errors.New("boom"))
	m.SetMockResponse("fixed")
	m.SetResponseCallback(func([]llm.Message, string) any { return "cb" })
	_, _ = m.Call(ctx, llm.CallParams{Scope: "memory"})
	m.ClearMockCalls()
	if len(m.MockCalls()) != 0 {
		t.Fatal("calls not cleared")
	}
	r, err := m.Call(ctx, llm.CallParams{Scope: "memory"})
	if err != nil || r.Content != "mock response" {
		t.Errorf("after clear: %v %v", r.Content, err)
	}
}

func TestCallbackPrecedence(t *testing.T) {
	ctx := context.Background()
	m := New("mock", "mock-model")
	m.SetMockResponse("fixed")
	m.SetResponseCallback(func(_ []llm.Message, scope string) any { return "cb:" + scope })
	r, _ := m.Call(ctx, llm.CallParams{Scope: "memory_think"})
	if r.Content != "cb:memory_think" {
		t.Errorf("call content %v", r.Content)
	}
	tr, _ := m.CallWithTools(ctx, llm.ToolCallParams{Scope: "tools"})
	if tr.Content == nil || *tr.Content != "cb:tools" || tr.FinishReason != "stop" {
		t.Errorf("tool result %+v", tr)
	}
	m.SetResponseCallback(func([]llm.Message, string) any { return []any{int64(1), "a"} })
	tr, _ = m.CallWithTools(ctx, llm.ToolCallParams{Scope: "tools"})
	if tr.Content == nil || *tr.Content != "[1, 'a']" {
		t.Errorf("str() of a list: %+v", tr)
	}
}

func TestMockToolCallErrors(t *testing.T) {
	m := New("mock", "mock-model")
	for _, resp := range []any{[]any{"x"}, []any{om("arguments", om())}, []any{om("name", int64(1))}, []any{om("name", "a", "arguments", "x")}} {
		m.SetMockResponse(resp)
		if _, err := m.CallWithTools(context.Background(), llm.ToolCallParams{Scope: "tools"}); err == nil {
			t.Errorf("%v: want an error", resp)
		}
	}
}
