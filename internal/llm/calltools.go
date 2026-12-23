package llm

import (
	"context"
	"errors"
	"fmt"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

// CallWithTools makes one turn of a tool-using conversation: the call the model makes next. A
// ToolCaller implementation answers it directly; for every other one the turn is a structured
// call held to the turn's response schema, with the functions declared in the system prompt. A
// reply that breaks the schema is re-asked once (two attempts each, the second only after
// OutputTooLongError); a reply still broken after that, or prose the provider could not parse,
// is a turn without calls. A PrefixCacher gets one reply schema for every turn of a conversation
// (any declared function) and a cache marker on what the next turn sends again.
func (p *Provider) CallWithTools(ctx context.Context, tp ToolCallParams) (*ToolCallResult, error) {
	if p.chain != nil {
		return p.chain.callWithTools(ctx, tp)
	}
	if tp.Scope == "" {
		tp.Scope = "tools"
	}
	if tc, ok := p.Impl.(ToolCaller); ok {
		return p.mockToolTurn(ctx, tc, tp)
	}
	tools := definitions(tp.Tools)
	declared := tools
	if len(tp.DeclaredTools) > 0 {
		declared = definitions(tp.DeclaredTools)
	}
	pc, ok := p.Impl.(PrefixCacher)
	oneShape := ok && pc.CachesMarkedPrefix()
	replyTools, replyChoice := tools, tp.ToolChoice
	if oneShape {
		replyTools, replyChoice = declared, ToolChoice{Mode: ToolChoiceRequired}
	}
	held, err := toolschema.ResponseSchema(replyTools, replyChoice)
	if err != nil {
		return nil, err
	}
	request, err := toolschema.TurnRequest(tools, tp.ToolChoice, oneShape)
	if err != nil {
		return nil, err
	}
	raw := make([]any, 0, len(tp.Messages)+1)
	for _, m := range tp.Messages {
		raw = append(raw, messageDict(m))
	}
	if oneShape {
		raw = toolschema.WithCachedTurnRequest(toolschema.AsTextMessages(raw, declared, true), request)
	} else {
		raw = toolschema.AsTextMessages(append(raw, objectOf("role", "user", "content", request)), declared, false)
	}
	text, err := textMessages(raw)
	if err != nil {
		return nil, err
	}
	strict := true
	if tp.StrictSchema != nil {
		strict = *tp.StrictSchema
	}
	format := toolschema.SchemaFormat(held)
	var usage TokenUsage
	var reply string
	var calls []ToolCall
	for correction := range 2 {
		var res Result
		for attempt := range 2 {
			res, err = p.Call(ctx, Request{
				Messages: text, ResponseFormat: format, MaxCompletionTokens: tp.MaxCompletionTokens,
				Temperature: tp.Temperature, Scope: tp.Scope, MaxRetries: tp.MaxRetries,
				InitialBackoff: tp.InitialBackoff, MaxBackoff: tp.MaxBackoff, SkipValidation: true, StrictSchema: &strict,
			})
			if err == nil {
				break
			}
			var tooLong *OutputTooLongError
			if errors.As(err, &tooLong) && attempt == 0 {
				continue
			}
			var de *pyjson.DecodeError
			if errors.As(err, &de) {
				var content *string
				if doc := de.Doc(); doc != "" {
					content = &doc
				}
				return &ToolCallResult{Content: content, FinishReason: "stop"}, nil
			}
			return nil, err
		}
		usage = usage.Add(res.Usage)
		if s, ok := res.Content.(string); ok {
			reply = s
		} else if reply, err = pyjson.Dumps(res.Content, pyjson.Options{}); err != nil {
			return nil, err
		}
		if calls, err = toolschema.CallsFromReply(&reply, tools, replyChoice); err != nil {
			return nil, err
		}
		violation := toolschema.ReplyViolation(&reply, calls, tools)
		if forced := tp.ToolChoice.FunctionName; violation == nil && forced != "" && calls[0].Name != forced {
			v := "this turn must call `" + forced + "`, not `" + calls[0].Name + "`"
			violation = &v
		}
		if violation == nil {
			break
		}
		if correction == 1 {
			calls = nil
			break
		}
		text = append(text,
			Message{Role: "assistant", Content: reply},
			Message{Role: "user", Content: "That reply does not fit the required format: " + *violation + ". " + request})
	}
	out := &ToolCallResult{
		ToolCalls: calls, FinishReason: "stop",
		InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens,
		CachedTokens: usage.CachedTokens, ThoughtsTokens: usage.ThoughtsTokens,
	}
	if len(calls) > 0 {
		out.FinishReason = "tool_calls"
	} else {
		out.Content = &reply
	}
	return out, nil
}

func (p *Provider) mockToolTurn(ctx context.Context, tc ToolCaller, tp ToolCallParams) (*ToolCallResult, error) {
	start := clock.MonoNow()
	ctx = context.WithValue(ctx, requestParamsKey{}, toolRequestParams(tp))
	base := "llm." + p.Name + "." + tp.Scope + "+tools"
	stage.Set(ctx, base+".queued")
	if !p.Impl.SupportsAttemptScopedConcurrency() {
		release, err := p.acquire(ctx, tp.Scope)
		if err != nil {
			return nil, err
		}
		defer release()
		stage.Set(ctx, base)
	}
	res, err := tc.CallWithTools(ctx, tp)
	if err != nil {
		if p.Recorder != nil {
			p.Recorder.RecordLLMCall(ctx, CallRecord{
				Provider: p.Name, Model: p.Model, Scope: tp.Scope, Messages: tp.Messages,
				Duration: clock.Since(start), Err: err,
			})
		}
		return nil, err
	}
	return sanitizeToolResult(res), nil
}

// toolRequestParams is the traced request bag of a tool turn answered directly: the values the
// caller set, and the tool choice unless it is auto.
func toolRequestParams(tp ToolCallParams) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	if tp.MaxCompletionTokens != nil {
		m.Set("max_completion_tokens", int64(*tp.MaxCompletionTokens))
	}
	if tp.Temperature != nil {
		m.Set("temperature", *tp.Temperature)
	}
	if tp.ToolChoice.Mode != ToolChoiceAuto {
		if tp.ToolChoice.FunctionName != "" {
			m.Set("tool_choice", tp.ToolChoice.FunctionName)
		} else {
			m.Set("tool_choice", string(tp.ToolChoice.Mode))
		}
	}
	if m.Len() == 0 {
		return nil
	}
	return m
}

func sanitizeToolResult(r *ToolCallResult) *ToolCallResult {
	out := *r
	if r.Content != nil {
		s := SanitizeText(*r.Content)
		out.Content = &s
	}
	out.FinishReason = SanitizeText(r.FinishReason)
	out.ToolCalls = make([]ToolCall, len(r.ToolCalls))
	for i, c := range r.ToolCalls {
		args, _ := SanitizeValue(c.Arguments).(*pyjson.OrderedMap)
		if c.Arguments == nil {
			args = nil
		}
		out.ToolCalls[i] = ToolCall{ID: SanitizeText(c.ID), Name: SanitizeText(c.Name), Arguments: args}
	}
	if r.ToolCalls == nil {
		out.ToolCalls = nil
	}
	return &out
}

func definitions(tools []Tool) []toolschema.Tool {
	out := make([]toolschema.Tool, len(tools))
	for i, t := range tools {
		out[i] = t.Definition()
	}
	return out
}

func objectOf(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

// messageDict is m in the OpenAI message shape the conversation is kept in: an assistant turn's
// calls under tool_calls with JSON-text arguments, a tool result under its call id.
func messageDict(m Message) *pyjson.OrderedMap {
	switch {
	case len(m.ToolCalls) > 0:
		d := objectOf("role", m.Role)
		if m.Content != "" {
			d.Set("content", m.Content)
		}
		calls := make([]any, len(m.ToolCalls))
		for i, c := range m.ToolCalls {
			args := c.Arguments
			if args == nil {
				args = pyjson.NewOrderedMap()
			}
			text, err := pyjson.Dumps(args, pyjson.Options{})
			if err != nil {
				panic(err)
			}
			calls[i] = objectOf("id", c.ID, "type", "function", "function", objectOf("name", c.Name, "arguments", text))
		}
		d.Set("tool_calls", calls)
		return d
	case m.Role == "tool":
		return objectOf("role", "tool", "tool_call_id", m.ToolCallID, "content", m.Content)
	}
	return objectOf("role", m.Role, "content", m.ContentValue())
}

func textMessages(raw []any) ([]Message, error) {
	out := make([]Message, len(raw))
	for i, r := range raw {
		m := r.(*pyjson.OrderedMap)
		role, _ := m.Get("role")
		content, _ := m.Get("content")
		rs, ok := role.(string)
		switch c := content.(type) {
		case string:
			out[i] = Message{Role: rs, Content: c}
		case []any:
			out[i] = Message{Role: rs, Parts: c}
		default:
			ok = false
		}
		if !ok {
			return nil, fmt.Errorf("llm: tool turn message %d has no content (P2-DV-6)", i)
		}
	}
	return out, nil
}
