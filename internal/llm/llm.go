// Package llm is the provider-independent LLM layer: the provider interface, call results and
// token usage, the error taxonomy, retry defaults, output sanitizing, re-ask messages and the
// concurrency permits every call takes.
package llm

import "context"

// Message is one chat message. In a tool-calling conversation
// an assistant message may carry the calls it made and a "tool" message the id of the call it
// answers.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// Parts, when set, is the content as OpenAI-style parts and Content is unused: a turn that carries
	// attachments (text, image_url and file parts, each provider translates them), or the text parts of a
	// tool conversation sent to a PrefixCacher.
	Parts      []any      `json:"-"`
	ToolCalls  []ToolCall `json:"-"`
	ToolCallID string     `json:"-"`
}

// ContentValue is the content as a JSON value: the parts when set, else the text.
func (m Message) ContentValue() any {
	if m.Parts != nil {
		return m.Parts
	}
	return m.Content
}

// ResponseFormat is a structured-output request; providers type-assert to the concrete formats
// they support.
type ResponseFormat interface {
	// FormatName is the model class name the trace records as "response_schema".
	FormatName() string
}

// Request is what a caller hands Provider.Call. Nil pointers mean "not set by the caller".
type Request struct {
	Messages            []Message
	ResponseFormat      ResponseFormat
	MaxCompletionTokens *int
	Temperature         *float64
	Scope               string
	MaxRetries          *int
	InitialBackoff      *float64
	MaxBackoff          *float64
	SkipValidation      bool
	StrictSchema        *bool
	// CacheSystem marks a system prompt that many calls share, which a provider may keep.
	CacheSystem bool
	// AcceptReply reports whether the caller can use a reply: a chain tries its next member when not.
	AcceptReply func(Result) bool
}

// CallParams is a Request with the retry policy and strict-schema flag resolved, as a provider
// implementation receives it.
type CallParams struct {
	Messages            []Message
	ResponseFormat      ResponseFormat
	MaxCompletionTokens *int
	Temperature         *float64
	Scope               string
	MaxRetries          int
	InitialBackoff      float64
	MaxBackoff          float64
	SkipValidation      bool
	StrictSchema        bool
	CacheSystem         bool
	// AttemptPermits is set for providers with attempt-scoped concurrency: each upstream attempt
	// runs between it and the release it returns, so backoff sleeps hold no permit.
	AttemptPermits func(context.Context) (release func(), err error)
}

// Interface is one provider implementation (openai-compatible, Anthropic, Gemini, mock).
type Interface interface {
	Call(ctx context.Context, p CallParams) (Result, error)
	VerifyConnection(ctx context.Context) error
	SupportsAttemptScopedConcurrency() bool
	Cleanup() error
}

// PrefixCacher is an implementation that caches the prompt up to a cache_control marker on a content
// part, and keeps that cache only while the response schema stays the same.
type PrefixCacher interface{ CachesMarkedPrefix() bool }

// VisionReporter is an implementation that knows whether its model reads images; nil is unknown.
type VisionReporter interface{ SupportsVision() *bool }

// Result is one call's response and cost. Content is the text, or the parsed JSON value (nil,
// bool, string, int64, *big.Int, float64, []any, *pyjson.OrderedMap) when a ResponseFormat was
// given, or a provider's own validated value.
type Result struct {
	Content any
	Usage   TokenUsage
}

// TokenUsage counts the tokens of one or more calls.
type TokenUsage struct {
	InputTokens    int64 `json:"input_tokens"`
	OutputTokens   int64 `json:"output_tokens"`
	TotalTokens    int64 `json:"total_tokens"`
	CachedTokens   int64 `json:"cached_tokens"`
	ThoughtsTokens int64 `json:"thoughts_tokens"`
}

// Add sums the five counters field by field.
func (u TokenUsage) Add(o TokenUsage) TokenUsage {
	return TokenUsage{
		InputTokens:    u.InputTokens + o.InputTokens,
		OutputTokens:   u.OutputTokens + o.OutputTokens,
		TotalTokens:    u.TotalTokens + o.TotalTokens,
		CachedTokens:   u.CachedTokens + o.CachedTokens,
		ThoughtsTokens: u.ThoughtsTokens + o.ThoughtsTokens,
	}
}
