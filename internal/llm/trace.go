package llm

import (
	"context"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// CallRecord is one LLM call as the trace recorder receives it.
type CallRecord struct {
	Provider        string
	Model           string
	Scope           string
	Messages        []Message
	ResponseContent any
	Usage           TokenUsage
	Duration        time.Duration
	FinishReason    string
	ToolCalls       []ToolCall
	Err             error
	// ServedBy is the upstream a gateway routed the call to, when it said.
	ServedBy *string
}

// Measure counts the call in the server's metrics.
func (r CallRecord) Measure(ctx context.Context) {
	metrics.Default().RecordLLMCall(ctx, metrics.LLMCall{Provider: r.Provider, Model: r.Model, Scope: r.Scope, Duration: r.Duration,
		InputTokens: r.Usage.InputTokens, OutputTokens: r.Usage.OutputTokens, CachedTokens: r.Usage.CachedTokens,
		ThoughtsTokens: r.Usage.ThoughtsTokens, Success: r.Err == nil})
}

// Recorder writes call records (the llm_requests trace).
type Recorder interface {
	RecordLLMCall(ctx context.Context, r CallRecord)
}

// RequestParams is the traced "request" bag: only the values the caller set, in the order
// max_completion_tokens, temperature, response_schema; nil when none is set.
func RequestParams(r Request) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	if r.MaxCompletionTokens != nil {
		m.Set("max_completion_tokens", int64(*r.MaxCompletionTokens))
	}
	if r.Temperature != nil {
		m.Set("temperature", *r.Temperature)
	}
	if r.ResponseFormat != nil {
		name := r.ResponseFormat.FormatName()
		if name == "" {
			name = "structured"
		}
		m.Set("response_schema", name)
	}
	if m.Len() == 0 {
		return nil
	}
	return m
}

type requestParamsKey struct{}

// RequestParamsFrom is the request bag of the call running in ctx, for the provider's own record.
func RequestParamsFrom(ctx context.Context) *pyjson.OrderedMap {
	m, _ := ctx.Value(requestParamsKey{}).(*pyjson.OrderedMap)
	return m
}

type usageSink struct {
	mu sync.Mutex
	u  *TokenUsage
}

type usageKey struct{}

// SetResponseUsage lets a provider report the usage of a response it got before parsing or
// validating it, so a failed call is still traced with its cost.
func SetResponseUsage(ctx context.Context, u TokenUsage) {
	if s, ok := ctx.Value(usageKey{}).(*usageSink); ok {
		s.mu.Lock()
		s.u = &u
		s.mu.Unlock()
	}
}

func (s *usageSink) get() TokenUsage {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.u == nil {
		return TokenUsage{}
	}
	return *s.u
}
