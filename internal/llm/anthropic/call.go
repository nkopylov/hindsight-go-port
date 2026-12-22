package anthropic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/big"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

// post sends one attempt, holding the attempt permits and the wall-clock cap for its duration, and
// decodes the answer. An attempt that fails with its permits held leaves the stage marked ".backoff".
func (l *LLM) post(ctx context.Context, p llm.CallParams, req request, payload []byte, attempt int) (_ any, err error) {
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
	stage.Set(ctx, fmt.Sprintf("llm.%s.%s.attempt=%d/%d", provider, p.Scope, attempt+1, p.MaxRetries+1))
	actx, cancel := context.WithTimeout(ctx, seconds(l.opts.Timeout))
	defer cancel()
	hr, err := http.NewRequestWithContext(actx, http.MethodPost, l.endpoint(), bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Accept", "application/json")
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("User-Agent", userAgent)
	hr.Header.Set("anthropic-version", apiVersion)
	hr.Header.Set("Authorization", "Bearer "+l.opts.APIKey)
	for _, h := range l.opts.DefaultHeaders {
		hr.Header.Set(h[0], h[1])
	}
	for _, h := range req.headers {
		hr.Header.Set(h[0], h[1])
	}
	resp, err := l.client.Do(hr)
	var data []byte
	if err == nil {
		data, err = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(actx.Err(), context.DeadlineExceeded) {
			return nil, &llm.TransportError{Class: "TimeoutError", Err: err}
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return nil, &llm.TransportError{Class: "APITimeoutError", Msg: timeoutMessage, Err: err}
		}
		return nil, &llm.TransportError{Class: "APIConnectionError", Msg: "Connection error.", Err: err}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, newStatusError(resp.StatusCode, data)
	}
	v, err := pyjson.Loads(data)
	if err != nil {
		contentType, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
		if contentType != "" && !strings.HasSuffix(strings.ToLower(contentType), "json") {
			return string(data), nil
		}
		return nil, openaicompat.Classed(err)
	}
	return v, nil
}

// usageOf counts cache reads and writes as input tokens; reads are cached tokens too.
func usageOf(resp any) llm.TokenUsage {
	u := get(resp, "usage")
	read := intOf(get(u, "cache_read_input_tokens"))
	in := intOf(get(u, "input_tokens")) + read + intOf(get(u, "cache_creation_input_tokens"))
	out := intOf(get(u, "output_tokens"))
	return llm.TokenUsage{InputTokens: in, OutputTokens: out, TotalTokens: in + out, CachedTokens: read}
}

func intOf(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case float64:
		return int64(x)
	case *big.Int:
		return x.Int64()
	}
	return 0
}

// contentOf joins the text blocks of a message. A shape that is no message fails the call the way
// reading its attributes does.
func contentOf(resp any) (string, error) {
	noAttribute := func(v any, name string) error {
		return openaicompat.PyError("AttributeError", "'"+pyval.TypeName(v)+"' object has no attribute '"+name+"'")
	}
	m, ok := resp.(*pyjson.OrderedMap)
	if !ok {
		return "", noAttribute(resp, "content")
	}
	var blocks []any
	switch c := get(m, "content").(type) {
	case []any:
		blocks = c
	case string:
		for range min(len(c), 1) {
			blocks = append(blocks, c)
		}
	default:
		return "", openaicompat.PyError("TypeError", "'"+pyval.TypeName(c)+"' object is not iterable")
	}
	var b strings.Builder
	for _, block := range blocks {
		if _, ok := block.(*pyjson.OrderedMap); !ok {
			return "", noAttribute(block, "type")
		}
		if get(block, "type") != "text" {
			continue
		}
		text := get(block, "text")
		s, ok := text.(string)
		if !ok {
			return "", openaicompat.PyError("TypeError", `can only concatenate str (not "`+pyval.TypeName(text)+`") to str`)
		}
		b.WriteString(s)
	}
	return b.String(), nil
}

func isDecodeError(err error) bool {
	var de *pyjson.DecodeError
	return errors.As(err, &de)
}

// Call runs one request with up to MaxRetries retries: transport failures, 429 and 5xx back off with
// jitter, a structured reply that stays unparsable after repair exponentially; any other HTTP error and a refusal fail at
// once. An endpoint that refuses output_config gets the schema in the prompt from then on.
func (l *LLM) Call(ctx context.Context, p llm.CallParams) (llm.Result, error) {
	return l.call(ctx, p, &llm.TokenUsage{})
}

func (l *LLM) call(ctx context.Context, p llm.CallParams, stash *llm.TokenUsage) (llm.Result, error) {
	start := clock.MonoNow()
	req := l.buildRequest(ctx, p)
	text, err := pyjson.Dumps(req.body, pyjson.Options{Separators: &[2]string{",", ":"}})
	if err != nil {
		return llm.Result{}, err
	}
	for attempt := 0; ; attempt++ {
		attemptStart := clock.MonoNow()
		last := attempt >= p.MaxRetries
		resp, err := l.post(ctx, p, req, []byte(text), attempt)
		var result any
		if err == nil {
			*stash = usageOf(resp)
			llm.SetResponseUsage(ctx, *stash)
			result, err = l.result(p, resp)
		}
		if err == nil {
			stopReason, _ := get(resp, "stop_reason").(string)
			l.record(ctx, llm.CallRecord{Scope: p.Scope, Messages: p.Messages, ResponseContent: openaicompat.SpanText(result),
				Usage: *stash, Duration: clock.Since(start), FinishReason: stopReason})
			return llm.Result{Content: result, Usage: *stash}, nil
		}

		var te *llm.TransportError
		var se *llm.StatusError
		switch {
		case isDecodeError(err):
			if last {
				return llm.Result{}, err
			}
			l.recordRetried(ctx, p, err, attemptStart, stash)
			if err := l.sleep(ctx, math.Min(p.InitialBackoff*math.Ldexp(1, attempt), p.MaxBackoff)); err != nil {
				return llm.Result{}, err
			}
			continue
		case errors.As(err, &te):
		case errors.As(err, &se):
			if se.Status == 401 || se.Status == 403 {
				return llm.Result{}, err
			}
			if req.native && rejectsOutputFormat(se) {
				slog.WarnContext(ctx, fmt.Sprintf("%s/%s rejects output_config; structured output falls back to "+
					"schema-in-prompt from now on: %s", provider, l.opts.Model, se.Msg))
				l.outputFormatRejected.Store(true)
				l.recordRetried(ctx, p, err, attemptStart, stash)
				return l.call(ctx, p, stash)
			}
			if se.Status != 429 && se.Status < 500 {
				return llm.Result{}, err
			}
		default:
			return llm.Result{}, err
		}
		if last {
			return llm.Result{}, err
		}
		l.recordRetried(ctx, p, err, attemptStart, stash)
		if err := l.sleep(ctx, llm.JitteredBackoff(attempt, p.InitialBackoff, p.MaxBackoff, l.random)); err != nil {
			return llm.Result{}, err
		}
	}
}

// result is the reply of a decoded answer: its text, or the parsed JSON of a structured call,
// repaired only when the model wrote it to its end.
func (l *LLM) result(p llm.CallParams, resp any) (any, error) {
	if r := get(resp, "stop_reason"); r == "refusal" || r == "content_filter" {
		return nil, &llm.ContentPolicyError{Msg: fmt.Sprintf("Anthropic refused the request (stop_reason=%s); not retrying", r)}
	}
	content, err := contentOf(resp)
	if err != nil || p.ResponseFormat == nil {
		return content, err
	}
	stop := get(resp, "stop_reason")
	return openaicompat.ParseJSONReply(content, p, stop == "end_turn" || stop == "stop_sequence")
}

// recordRetried traces a failed attempt that is about to be retried, with the usage of the reply
// it got (consumed, so a later attempt does not report it again).
func (l *LLM) recordRetried(ctx context.Context, p llm.CallParams, err error, started time.Time, stash *llm.TokenUsage) {
	l.record(ctx, llm.CallRecord{Scope: p.Scope, Messages: p.Messages, Usage: *stash, Duration: clock.Since(started), Err: err})
	*stash = llm.TokenUsage{}
	llm.SetResponseUsage(ctx, llm.TokenUsage{})
}

func (l *LLM) record(ctx context.Context, r llm.CallRecord) {
	r.Provider, r.Model = provider, l.opts.Model
	r.Measure(ctx)
	if l.Recorder == nil {
		return
	}
	l.Recorder.RecordLLMCall(ctx, r)
}
