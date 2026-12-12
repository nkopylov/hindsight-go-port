package openaicompat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonparse"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

// Model is a response format that validates a decoded reply into its model value.
type Model interface {
	Validate(v any) (any, error)
}

// pyError names the exception class of an error that does not name one itself.
type pyError struct {
	class string
	err   error
}

func (e *pyError) Error() string   { return e.err.Error() }
func (e *pyError) Unwrap() error   { return e.err }
func (e *pyError) PyClass() string { return e.class }

func classed(err error) error {
	var c llm.PyClasser
	if errors.As(err, &c) {
		return err
	}
	var de *pyjson.DecodeError
	if errors.As(err, &de) {
		return &pyError{"JSONDecodeError", err}
	}
	var pe *pyjson.Error
	if errors.As(err, &pe) {
		return &pyError{pe.Class, err}
	}
	return err
}

func isDecodeError(err error) bool {
	var de *pyjson.DecodeError
	return errors.As(err, &de)
}

// statusFailure is a non-2xx answer: the SDK error raised for it and what the handlers read.
type statusFailure struct {
	api *apiStatus
	err *llm.StatusError
}

func (f *statusFailure) Error() string { return f.err.Error() }

func exponential(attempt int, initial, maxBackoff float64) float64 {
	return math.Min(initial*math.Ldexp(1, attempt), maxBackoff)
}

func (l *LLM) endpoint() string {
	base := l.baseURL
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	u := base + "chat/completions"
	if len(l.query) > 0 {
		q := make([]string, len(l.query))
		for i, kv := range l.query {
			q[i] = url.QueryEscape(kv[0]) + "=" + url.QueryEscape(kv[1])
		}
		u += "?" + strings.Join(q, "&")
	}
	return u
}

// post sends one attempt, holding the attempt permits and the wall-clock cap for its duration. An
// attempt that fails with its permits held leaves the task's stage marked ".backoff".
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
	stage.Set(ctx, fmt.Sprintf("llm.%s.%s.attempt=%d/%d", l.opts.Provider, p.Scope, attempt+1, p.MaxRetries+1))
	actx := ctx
	if l.opts.Timeout > 0 {
		var cancel context.CancelFunc
		actx, cancel = context.WithTimeout(ctx, seconds(l.opts.Timeout))
		defer cancel()
	}
	hr, err := http.NewRequestWithContext(actx, http.MethodPost, l.endpoint(), bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Accept", "application/json")
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Authorization", "Bearer "+l.opts.APIKey)
	for _, h := range l.headers {
		hr.Header.Set(h[0], h[1])
	}
	for _, h := range req.headers {
		hr.Header.Set(h[0], h[1])
	}
	resp, err := l.client().Do(hr)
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
			return nil, &llm.TransportError{Class: "APITimeoutError", Msg: "Request timed out.", Err: err}
		}
		return nil, &llm.TransportError{Class: "APIConnectionError", Msg: "Connection error.", Err: err}
	}
	if resp.StatusCode >= 400 {
		api, se := newAPIStatus(resp.StatusCode, resp.Header, data)
		return nil, &statusFailure{api: api, err: se}
	}
	v, err := pyjson.Loads(data)
	if err != nil {
		return nil, classed(err)
	}
	return v, nil
}

// Call runs one request with up to MaxRetries retries: transport failures and retryable empty
// replies back off exponentially, HTTP errors with jitter (401/403 fail at once, a far 429
// reset defers), an unparsable structured reply is re-requested and repaired on the last
// attempt only after a completed generation.
func (l *LLM) Call(ctx context.Context, p llm.CallParams) (llm.Result, error) {
	start := clock.MonoNow()
	req := l.buildRequest(ctx, p)
	text, err := pyjson.Dumps(req.body, pyjson.Options{Separators: &[2]string{",", ":"}})
	if err != nil {
		return llm.Result{}, err
	}
	payload := []byte(text)
	var stash *llm.TokenUsage
	var lastErr error
	for attempt := 0; attempt <= p.MaxRetries; attempt++ {
		attemptStart := clock.MonoNow()
		last := attempt >= p.MaxRetries
		resp, err := l.post(ctx, p, req, payload, attempt)
		if err != nil {
			var te *llm.TransportError
			var sf *statusFailure
			switch {
			case errors.As(err, &te):
				lastErr = te
				if last {
					return llm.Result{}, te
				}
				l.recordRetried(ctx, p, te, attemptStart, &stash)
				if err := l.sleep(ctx, exponential(attempt, p.InitialBackoff, p.MaxBackoff)); err != nil {
					return llm.Result{}, err
				}
				continue
			case errors.As(err, &sf):
				if sf.api.code == 401 || sf.api.code == 403 {
					return llm.Result{}, sf.err
				}
				if qd := l.quotaDefer(sf.api, p.Scope, p.MaxBackoff); qd != nil {
					return llm.Result{}, qd
				}
				if sf.api.code == 400 && p.ResponseFormat != nil {
					if converted, ok := toolUseFailed(sf.api.body); ok {
						return l.recovered(ctx, p, converted, start)
					}
				}
				lastErr = sf.err
				if last {
					return llm.Result{}, sf.err
				}
				if err := l.sleep(ctx, llm.JitteredBackoff(attempt, p.InitialBackoff, p.MaxBackoff, l.random)); err != nil {
					return llm.Result{}, err
				}
				continue
			default:
				return llm.Result{}, err
			}
		}

		usage := visibleUsage(resp)
		stash = &usage
		llm.SetResponseUsage(ctx, usage)
		content, choice, err := l.content(resp, p.Scope, p.ResponseFormat)
		if err != nil {
			var re *llm.ResponseError
			if errors.As(err, &re) {
				lastErr = re
				if re.Retryable && !last {
					l.recordRetried(ctx, p, re, attemptStart, &stash)
					if err := l.sleep(ctx, exponential(attempt, p.InitialBackoff, p.MaxBackoff)); err != nil {
						return llm.Result{}, err
					}
					continue
				}
			}
			return llm.Result{}, err
		}

		var result any
		if p.ResponseFormat == nil {
			result = stripReasoningTags(content)
		} else {
			content = stripReasoningTags(content)
			value, err := pyjson.LoadsString(stripCodeFences(content))
			if isDecodeError(err) {
				value, err = pyjson.LoadsString(content)
				if isDecodeError(err) {
					if !last {
						lastErr = classed(err)
						if err := l.sleep(ctx, exponential(attempt, p.InitialBackoff, p.MaxBackoff)); err != nil {
							return llm.Result{}, err
						}
						continue
					}
					fr, _ := get(choice, "finish_reason").(string)
					if !slices.Contains(completedFinishReasons, fr) {
						return llm.Result{}, classed(err)
					}
					value, err = jsonparse.Parse(content)
				}
			}
			if err != nil {
				return llm.Result{}, classed(err)
			}
			result, err = l.validate(p, value)
			if err != nil {
				return llm.Result{}, err
			}
		}
		l.record(ctx, llm.CallRecord{
			Scope: p.Scope, Messages: bodyMessages(req.body), ResponseContent: spanText(result), Usage: usage,
			Duration: clock.Since(start), FinishReason: finishReasonText(choice),
		})
		return llm.Result{Content: result, Usage: usage}, nil
	}
	if lastErr != nil {
		return llm.Result{}, lastErr
	}
	return llm.Result{}, errors.New("LLM call failed after all retries with no exception captured")
}

func (l *LLM) validate(p llm.CallParams, value any) (any, error) {
	if p.SkipValidation {
		return value, nil
	}
	if m, ok := p.ResponseFormat.(Model); ok {
		return m.Validate(value)
	}
	return value, nil
}

// recovered answers a tool_use_failed 400 with the tool call it carried; it is traced as a
// success with no tokens.
func (l *LLM) recovered(ctx context.Context, p llm.CallParams, converted *pyjson.OrderedMap, start time.Time) (llm.Result, error) {
	result, err := l.validate(p, converted)
	if err != nil {
		return llm.Result{}, err
	}
	l.record(ctx, llm.CallRecord{Scope: p.Scope, Messages: p.Messages, ResponseContent: spanText(result), Duration: clock.Since(start)})
	return llm.Result{Content: result}, nil
}

// recordRetried traces a failed attempt that is about to be retried, with the usage of the
// reply it got (consumed, so a later attempt does not report it again).
func (l *LLM) recordRetried(ctx context.Context, p llm.CallParams, err error, started time.Time, stash **llm.TokenUsage) {
	var usage llm.TokenUsage
	if *stash != nil {
		usage = **stash
	}
	*stash = nil
	llm.SetResponseUsage(ctx, llm.TokenUsage{})
	l.record(ctx, llm.CallRecord{Scope: p.Scope, Messages: p.Messages, Usage: usage, Duration: clock.Since(started), Err: err})
}

func (l *LLM) record(ctx context.Context, r llm.CallRecord) {
	if l.Recorder == nil {
		return
	}
	r.Provider, r.Model = l.opts.Provider, l.opts.Model
	l.Recorder.RecordLLMCall(ctx, r)
}

func bodyMessages(body *pyjson.OrderedMap) []llm.Message {
	v, _ := body.Get("messages")
	list, _ := v.([]any)
	out := make([]llm.Message, len(list))
	for i, m := range list {
		role, _ := get(m, "role").(string)
		content, _ := get(m, "content").(string)
		out[i] = llm.Message{Role: role, Content: content}
	}
	return out
}

func finishReasonText(choice any) string {
	s, _ := get(choice, "finish_reason").(string)
	return s
}

// spanText is the traced response: a string as is, a model as its JSON, anything else as
// json.dumps.
func spanText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case llm.ModelJSONer:
		return x.ModelDumpJSON()
	}
	s, err := pyjson.Dumps(v, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return ""
	}
	return s
}
