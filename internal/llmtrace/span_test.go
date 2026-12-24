package llmtrace

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/harness/otlprecv"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
)

func spanRecorder(enabled bool) *Recorder {
	return NewRecorder(&config.StaticConfig{LLMTraceEnabled: enabled}, func() *pool.Pool { return nil }, fq.Names{Configured: "public"},
		clock.NewFixed(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)))
}

// callSpan is the span of one model call, made with the llm_requests table off: the span does not depend on it.
func callSpan(t *testing.T, c llm.CallRecord) otlprecv.Span {
	t.Helper()
	finish := otlprecv.On(t, nil)
	spanRecorder(false).RecordLLMCall(context.Background(), c)
	spans := finish()
	if len(spans) != 1 {
		t.Fatalf("%d spans", len(spans))
	}
	return spans[0]
}

func TestCallSpan(t *testing.T) {
	host := "FakeHost"
	args := pyjson.NewOrderedMap()
	args.Set("query", "é")
	s := callSpan(t, llm.CallRecord{Provider: "gemini", Model: "g-3", Scope: "reflect", Duration: 1500 * time.Millisecond, FinishReason: "stop",
		Messages:        []llm.Message{{Role: "system", Content: "Be brief."}, {Role: "user", Content: "Hé"}},
		ResponseContent: "answer", ServedBy: &host,
		ToolCalls: []llm.ToolCall{{ID: "c1", Name: "recall", Arguments: args}, {ID: "c2", Name: "done"}},
		Usage:     llm.TokenUsage{InputTokens: 100, OutputTokens: 20, CachedTokens: 30, ThoughtsTokens: 60}})
	if s.Name != "hindsight.reflect" || s.Kind != 1 || s.StatusCode != 1 || s.End-s.Start != uint64(1500*time.Millisecond) {
		t.Errorf("%+v", s)
	}
	for k, want := range map[string]any{
		"gen_ai.operation.name": "chat", "gen_ai.provider.name": "google", "hindsight.provider.internal": "gemini",
		"gen_ai.request.model": "g-3", "gen_ai.response.model": "g-3", "gen_ai.usage.input_tokens": int64(100), "gen_ai.usage.output_tokens": int64(20),
		"gen_ai.usage.cache_read.input_tokens": int64(30), "gen_ai.usage.reasoning_tokens": int64(60), "hindsight.scope": "reflect",
		"hindsight.provider.served_by": "FakeHost", "gen_ai.tool_calls.count": int64(2), "gen_ai.tool_calls.names": "recall,done",
	} {
		if s.Attrs[k] != want {
			t.Errorf("%s = %v, want %v", k, s.Attrs[k], want)
		}
	}
	if len(s.Events) != 3 {
		t.Fatalf("events: %+v", s.Events)
	}
	for i, want := range []otlprecv.Attrs{
		{"gen_ai.input.messages": `[{"role": "system", "content": "Be brief."}, {"role": "user", "content": "H\u00e9"}]`,
			"gen_ai.output.messages": `[{"role": "assistant", "content": "answer"}]`, "gen_ai.system_instructions": "Be brief.",
			"gen_ai.response.finish_reasons": `["stop"]`},
		{"tool.name": "recall", "tool.id": "c1", "tool.arguments": `{"query": "\u00e9"}`},
		{"tool.name": "done", "tool.id": "c2", "tool.arguments": "{}"},
	} {
		if fmt.Sprint(s.Events[i].Attrs) != fmt.Sprint(want) {
			t.Errorf("event %d: %v\nwant %v", i, s.Events[i].Attrs, want)
		}
	}
}

func TestCallSpanWithoutExtras(t *testing.T) {
	s := callSpan(t, llm.CallRecord{Provider: "openai", Model: "m", Scope: "embedding_query"})
	if s.Attrs["gen_ai.operation.name"] != "embeddings" || s.Events[0].Attrs["gen_ai.output.messages"] != "[]" {
		t.Errorf("%+v", s)
	}
	for _, k := range []string{"gen_ai.usage.cache_read.input_tokens", "gen_ai.usage.reasoning_tokens", "gen_ai.tool_calls.count", "hindsight.provider.served_by"} {
		if _, ok := s.Attrs[k]; ok {
			t.Errorf("%s is set", k)
		}
	}
}

func TestCallSpanError(t *testing.T) {
	s := callSpan(t, llm.CallRecord{Provider: "openai", Model: "m", Scope: "memory", Err: fmt.Errorf("wrapped: %w", pyErr{})})
	last := s.Events[len(s.Events)-1]
	if s.StatusCode != 2 || s.StatusMessage != "quota" || s.Attrs["error.type"] != "RateLimitError" || last.Name != "exception" ||
		last.Attrs["exception.type"] != "openai.RateLimitError" {
		t.Errorf("%+v", s)
	}
}

func TestCallSpanCutsLongTexts(t *testing.T) {
	s := callSpan(t, llm.CallRecord{Scope: "memory", Messages: []llm.Message{{Role: "user", Content: strings.Repeat("ü", maxSpanContent) + "xyz"}}})
	if got := s.Events[0].Attrs["gen_ai.input.messages"].(string); !strings.HasSuffix(got, `\u00fc\n\n[TRUNCATED: 3 chars omitted]"}]`) {
		t.Errorf("...%s", got[len(got)-80:])
	}
}

// test_llm_trace.py: a call inside a span stores the span's trace id, any other stores none.
func TestCallStoresTheTraceID(t *testing.T) {
	stored := func(ctx context.Context) any {
		r := spanRecorder(true)
		r.RecordLLMCall(ctx, llm.CallRecord{Scope: "memory"})
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.buffer[0].rec.metadata == nil {
			return nil
		}
		v, _ := r.buffer[0].rec.metadata.Get("otel_trace_id")
		return v
	}
	if v := stored(context.Background()); v != nil {
		t.Errorf("tracing off: %v", v)
	}
	otlprecv.On(t, nil)
	if v := stored(context.Background()); v != nil {
		t.Errorf("outside a span: %v", v)
	}
	ctx, span := tracing.Start(context.Background(), "x")
	defer span.End()
	if v := stored(ctx); v != tracing.TraceID(ctx) || len(tracing.TraceID(ctx)) != 32 {
		t.Errorf("inside a span: %v", v)
	}
}

func TestRecordSpanAllocatesNothingWhenOff(t *testing.T) {
	ctx, c := context.Background(), llm.CallRecord{Scope: "memory", Messages: []llm.Message{{Role: "user", Content: "x"}}}
	if n := testing.AllocsPerRun(1000, func() { recordSpan(ctx, c) }); n != 0 {
		t.Errorf("%v allocations", n)
	}
}
