package llmtrace

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// maxSpanContent is where a text on a span is cut, in characters.
const maxSpanContent = 100_000

// genaiProviders are the providers the GenAI conventions name differently.
var genaiProviders = map[string]string{
	"gemini": "google", "vertexai": "google", "antigravity": "google", "ollama-cloud": "ollama", "openai-codex": "openai",
	"chatgpt": "openai", "claude-code": "anthropic", "github-copilot": "github",
}

// recordSpan exports a finished model call as a span with the GenAI attributes, its prompt and its answer. Unlike the
// row in llm_requests it does not depend on the LLM_TRACE_* settings.
func recordSpan(ctx context.Context, c llm.CallRecord) {
	if !tracing.Enabled() {
		return
	}
	op := genaiOperation(c.Scope)
	name := "hindsight." + c.Scope
	if c.Scope == "" {
		name = op + " " + c.Model
	}
	tracing.RecordFinished(ctx, name, c.Duration, func(s *tracing.Span) { describeCall(s, op, c) })
}

func describeCall(s *tracing.Span, op string, c llm.CallRecord) {
	provider := strings.ToLower(c.Provider)
	if p, ok := genaiProviders[provider]; ok {
		provider = p
	}
	s.SetStr("gen_ai.operation.name", op)
	s.SetStr("gen_ai.provider.name", provider)
	s.SetStr("gen_ai.request.model", c.Model)
	s.SetStr("gen_ai.response.model", c.Model)
	s.SetInt("gen_ai.usage.input_tokens", c.Usage.InputTokens)
	s.SetInt("gen_ai.usage.output_tokens", c.Usage.OutputTokens)
	if c.Usage.CachedTokens != 0 {
		s.SetInt("gen_ai.usage.cache_read.input_tokens", c.Usage.CachedTokens)
	}
	if c.Usage.ThoughtsTokens != 0 {
		s.SetInt("gen_ai.usage.reasoning_tokens", c.Usage.ThoughtsTokens)
	}
	s.SetStr("hindsight.scope", c.Scope)
	s.SetStr("hindsight.provider.internal", c.Provider)
	servedBy := c.ServedBy
	var re *llm.ResponseError
	if servedBy == nil && errors.As(c.Err, &re) {
		servedBy = re.ServedBy
	}
	if servedBy != nil && *servedBy != "" {
		s.SetStr("hindsight.provider.served_by", *servedBy)
	}
	if n := len(c.ToolCalls); n > 0 {
		names := make([]string, n)
		for i, t := range c.ToolCalls {
			names[i] = t.Name
		}
		s.SetInt("gen_ai.tool_calls.count", int64(n))
		s.SetStr("gen_ai.tool_calls.names", strings.Join(names, ","))
	}

	details := []tracing.Attr{tracing.Str("gen_ai.input.messages", spanInput(c.Messages)),
		tracing.Str("gen_ai.output.messages", spanOutput(c.ResponseContent))}
	if system := systemInstructions(c.Messages); system != "" {
		details = append(details, tracing.Str("gen_ai.system_instructions", system))
	}
	if c.FinishReason != "" {
		details = append(details, tracing.Str("gen_ai.response.finish_reasons", spanJSON([]any{c.FinishReason})))
	}
	s.AddEvent("gen_ai.client.inference.operation.details", details...)
	for i, t := range c.ToolCalls {
		args := t.Arguments
		if args == nil {
			args = pyjson.NewOrderedMap()
		}
		s.AddEvent("gen_ai.tool_call."+strconv.Itoa(i), tracing.Str("tool.name", t.Name), tracing.Str("tool.id", t.ID),
			tracing.Str("tool.arguments", spanJSON(args)))
	}
	if c.Err != nil {
		s.SetStatus(tracing.StatusError, pyerrors.Str(c.Err))
		s.SetStr("error.type", pyerrors.Class(c.Err))
		s.RecordError(c.Err)
	} else {
		s.SetStatus(tracing.StatusOK, "")
	}
}

// genaiOperation is the kind of call its scope says it is.
func genaiOperation(scope string) string {
	switch {
	case strings.HasPrefix(scope, "embedding_"):
		return "embeddings"
	case scope == "rerank":
		return "rerank"
	case strings.HasPrefix(scope, "decision_"):
		return "decision"
	}
	return "chat"
}

func spanJSON(v any) string {
	text, err := pyjson.Dumps(traceValue(v), pyjson.Options{EnsureASCII: true})
	if err != nil {
		slog.Warn(fmt.Sprintf("Failed to format messages for a span: %v", err))
		return "[]"
	}
	return text
}

func cutText(s string) string {
	if len(s) <= maxSpanContent {
		return s
	}
	n := utf8.RuneCountInString(s)
	if n <= maxSpanContent {
		return s
	}
	return pyfmt.Slice(s, 0, maxSpanContent) + fmt.Sprintf("\n\n[TRUNCATED: %d chars omitted]", n-maxSpanContent)
}

func spanMessage(role string, content any) *pyjson.OrderedMap {
	if s, ok := content.(string); ok {
		content = cutText(s)
	}
	m := pyjson.NewOrderedMap()
	m.Set("role", role)
	m.Set("content", content)
	return m
}

func spanInput(msgs []llm.Message) string {
	list := make([]any, len(msgs))
	for i, m := range msgs {
		list[i] = spanMessage(m.Role, m.ContentValue())
	}
	return spanJSON(list)
}

func spanOutput(content any) string {
	if content == nil {
		return "[]"
	}
	text, ok := content.(string)
	if !ok {
		var err error
		if text, err = pyjson.Dumps(traceValue(content), pyjson.Options{}); err != nil {
			slog.Warn(fmt.Sprintf("Failed to format output message: %v", err))
			return "[]"
		}
	}
	return spanJSON([]any{spanMessage("assistant", text)})
}

func systemInstructions(msgs []llm.Message) string {
	for _, m := range msgs {
		if m.Role != "system" {
			continue
		}
		if s, ok := m.ContentValue().(string); ok {
			return cutText(s)
		}
		s, _ := pyfmt.Repr(m.ContentValue())
		return s
	}
	return ""
}
