package bedrock

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

// attempt sends one attempt, holding the attempt permits and the wall-clock cap for its duration. A model that
// refuses native output gets the answer tool at once. A failed attempt that held permits leaves the stage
// marked ".backoff".
func (l *LLM) attempt(ctx context.Context, p llm.CallParams, req request, attempt int) (_ *reply, err error) {
	if p.AttemptPermits != nil {
		release, aerr := p.AttemptPermits(ctx)
		if aerr != nil {
			return nil, aerr
		}
		defer func() {
			if s, ok := stage.Get(ctx); err != nil && ok && !strings.HasSuffix(s, ".backoff") {
				stage.Set(ctx, s+".backoff")
			}
			release()
		}()
	}
	stage.Set(ctx, fmt.Sprintf("llm.litellm.%s.attempt=%d/%d", p.Scope, attempt+1, p.MaxRetries+1))
	actx, cancel := context.WithTimeout(ctx, seconds(l.opts.Timeout))
	defer cancel()
	status, data, err := l.post(actx, req.body)
	if err == nil && req.fallback != nil && refusesNativeOutput(status, string(data)) {
		status, data, err = l.post(actx, req.fallback)
	}
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(actx.Err(), context.DeadlineExceeded):
		return nil, &llm.TransportError{Class: "TimeoutError", Err: actx.Err()}
	case err != nil:
		if se := new(llm.StatusError); errors.As(err, &se) {
			return nil, err
		}
		return nil, connectionError("BedrockException - " + err.Error())
	case status < 200 || status > 299:
		return nil, replyError(status, string(data))
	}
	return parseReply(data, p.ResponseFormat != nil && !l.opts.SchemaInPrompt)
}

func (l *LLM) post(ctx context.Context, body *pyjson.OrderedMap) (int, []byte, error) {
	text, err := pyjson.Dumps(body, pyjson.Options{Separators: &[2]string{",", ":"}})
	if err != nil {
		return 0, nil, err
	}
	payload := []byte(text)
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, l.url, nil)
	if err != nil {
		return 0, nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	if err := l.auth.authorize(ctx, r, payload, clock.Real{}.Now()); err != nil {
		return 0, nil, err
	}
	for _, h := range l.opts.DefaultHeaders {
		r.Header.Set(h[0], h[1])
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(payload)), int64(len(payload))
	r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(payload)), nil }
	resp, err := l.client.Do(r)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, data, err
}

// reply is what a Converse reply says: its text or the input of the answer tool, the calls of other tools,
// the finish reason in OpenAI's words, and the usage.
type reply struct {
	content string
	calls   []any
	finish  string
	usage   llm.TokenUsage
}

var thinkTag = regexp.MustCompile(`(?s)^<(?:think|thinking|budget:thinking)>(.*?)</(?:think|thinking|budget:thinking)>(.*)$`)

// parseReply reads a reply; structured says that the call offered the answer tool or native output.
func parseReply(data []byte, structured bool) (*reply, error) {
	v, err := pyjson.Loads(data)
	m, ok := v.(*pyjson.OrderedMap)
	if err != nil || !ok {
		cause := "not a JSON object"
		if err != nil {
			cause = err.Error()
		}
		return nil, statusError(http.StatusUnprocessableEntity, "BadRequestError", "BedrockException - Error converting to valid response block="+
			cause+". File an issue if litellm error - https://github.com/BerriAI/litellm/issues")
	}
	blocks, ok := get(get(get(m, "output"), "message"), "content").([]any)
	usage, hasUsage := get(m, "usage").(*pyjson.OrderedMap)
	if !ok || !hasUsage {
		return nil, connectionError("the reply has no message or no usage")
	}
	r := &reply{finish: finishReason(get(m, "stopReason"))}
	var text, thoughts strings.Builder
	var answer *string
	for _, b := range blocks {
		if s, ok := get(b, "text").(string); ok {
			if t := thinkTag.FindStringSubmatch(s); t != nil {
				thoughts.WriteString(t[1])
				s = t[2]
			}
			text.WriteString(s)
		}
		if s, ok := get(get(get(b, "reasoningContent"), "reasoningText"), "text").(string); ok {
			thoughts.WriteString(s)
		}
		if use := get(b, "toolUse"); use != nil {
			name, input := get(use, "name"), get(use, "input")
			if !structured || name != answerToolName {
				r.calls = append(r.calls, object("function", object("name", name, "arguments", pyval.Dumps(input, true))))
			} else if answer == nil {
				if in, ok := input.(*pyjson.OrderedMap); ok && in.Len() == 1 && has(in, "properties") {
					input = get(in, "properties")
				}
				s := pyval.Dumps(input, true)
				answer = &s
			}
		}
	}
	r.content = text.String()
	switch {
	case answer != nil && len(r.calls) == 0:
		r.content = *answer
		if r.finish == "tool_calls" {
			r.finish = "stop"
		}
	case answer != nil:
		r.content += *answer
	}
	r.usage = usageOf(usage, get(get(get(get(m, "additionalModelResponseFields"), "usage"), "output_tokens_details"), "thinking_tokens"), thoughts.String())
	return r, nil
}

func finishReason(stop any) string {
	switch stop {
	case "max_tokens", "model_context_window_exceeded":
		return "length"
	case "guardrail_intervened", "content_filtered", "refusal":
		return "content_filter"
	case "tool_use":
		return "tool_calls"
	}
	return "stop"
}

// usageOf counts cache reads and writes as input tokens. Thinking tokens the reply does not count are those of
// the reasoning text.
func usageOf(u *pyjson.OrderedMap, thinking any, thoughts string) llm.TokenUsage {
	num := func(key string) int64 { n, _ := get(u, key).(int64); return n }
	read, out := num("cacheReadInputTokens"), num("outputTokens")
	in := num("inputTokens") + read + num("cacheWriteInputTokens")
	total := in + out
	if has(u, "totalTokens") {
		total = num("totalTokens")
	}
	reasoning, counted := thinking.(int64)
	if counted {
		reasoning = min(max(0, reasoning), out)
	} else if thoughts != "" {
		if enc, err := tokenizer.Get("cl100k_base"); err == nil {
			reasoning = int64(enc.Count(thoughts))
		}
	}
	return openaicompat.VisibleUsage(in, out, total, read, reasoning)
}

// result is the call's result: the text, or the parsed JSON of a structured call.
func (l *LLM) result(p llm.CallParams, r *reply) (any, error) {
	content := r.content
	if content == "" && len(r.calls) > 0 {
		_, toolTurn := p.ResponseFormat.(*toolschema.Format)
		if s := toolschema.NativeCallReply(toolTurn, r.calls); s != nil {
			content = *s
		}
	}
	if r.finish == "content_filter" && content == "" {
		return nil, &llm.ContentPolicyError{Msg: fmt.Sprintf("LiteLLM provider blocked the request (%s/%s, scope=%s, finish_reason=content_filter); "+
			"not retrying", Provider, l.name, p.Scope)}
	}
	if r.finish == "length" {
		return nil, &llm.OutputTooLongError{Msg: "LiteLLM response was truncated due to token limit"}
	}
	if p.ResponseFormat == nil {
		return content, nil
	}
	return openaicompat.ParseJSONReply(content, p, true)
}

// Call runs one request with up to MaxRetries retries: timeouts and unparsable structured replies back off
// exponentially, other transient failures with jitter; the rest fail at once.
func (l *LLM) Call(ctx context.Context, p llm.CallParams) (llm.Result, error) {
	start := clock.MonoNow()
	req, buildErr := l.buildRequest(p)
	for attempt := 0; ; attempt++ {
		attemptStart := clock.MonoNow()
		var usage llm.TokenUsage
		var result any
		var r *reply
		err := buildErr
		if err == nil {
			r, err = l.attempt(ctx, p, req, attempt)
		}
		if err == nil {
			usage = r.usage
			llm.SetResponseUsage(ctx, usage)
			result, err = l.result(p, r)
		}
		if err == nil {
			l.record(ctx, llm.CallRecord{Scope: p.Scope, Messages: p.Messages, ResponseContent: openaicompat.SpanText(result), Usage: usage,
				Duration: clock.Since(start), FinishReason: r.finish})
			return llm.Result{Content: result, Usage: usage}, nil
		}
		var de *pyjson.DecodeError
		class := llm.PyClassOf(err)
		exponential := errors.As(err, &de) || class == "TimeoutError" || class == "Timeout"
		if ctx.Err() != nil || attempt >= p.MaxRetries || (!exponential && !llm.IsTransientRemoteError(err)) {
			return llm.Result{}, err
		}
		l.record(ctx, llm.CallRecord{Scope: p.Scope, Messages: p.Messages, Usage: usage, Duration: clock.Since(attemptStart), Err: err})
		llm.SetResponseUsage(ctx, llm.TokenUsage{})
		wait := math.Min(p.InitialBackoff*math.Ldexp(1, attempt), p.MaxBackoff)
		if !exponential {
			wait = llm.JitteredBackoff(attempt, p.InitialBackoff, p.MaxBackoff, l.random)
		}
		if err := l.sleep(ctx, wait); err != nil {
			return llm.Result{}, err
		}
	}
}

func (l *LLM) record(ctx context.Context, r llm.CallRecord) {
	r.Provider, r.Model = Provider, l.name
	r.Measure(ctx)
	if l.Recorder != nil {
		l.Recorder.RecordLLMCall(ctx, r)
	}
}

// VerifyConnection is the startup probe: "test" with a 50-token budget and no retries. A truncated answer passes.
func (l *LLM) VerifyConnection(ctx context.Context) error {
	n := 50
	_, err := l.Call(ctx, llm.CallParams{
		Messages:            []llm.Message{{Role: "user", Content: "test"}},
		MaxCompletionTokens: &n,
		Temperature:         l.opts.VerifyTemperature,
		InitialBackoff:      llm.DefaultInitialBackoff,
		MaxBackoff:          llm.DefaultMaxBackoff,
		Scope:               "verification",
	})
	var tooLong *llm.OutputTooLongError
	if err == nil || errors.As(err, &tooLong) {
		return nil
	}
	return &openaicompat.VerifyError{Msg: "Failed to verify LiteLLM connection: " + err.Error(), Err: err}
}
