package openaicompat

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/azureauth"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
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

func (l *LLM) endpoint(path string) string {
	base := cmp.Or(l.baseURL, os.Getenv("OPENAI_BASE_URL"), "https://api.openai.com/v1")
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	u := base + path
	if len(l.query) > 0 {
		q := make([]string, len(l.query))
		for i, kv := range l.query {
			q[i] = url.QueryEscape(kv[0]) + "=" + url.QueryEscape(kv[1])
		}
		u += "?" + strings.Join(q, "&")
	}
	return u
}

// attempt runs one exchange, holding the attempt permits and the wall-clock cap for its duration. An
// attempt that fails with its permits held leaves the task's stage marked ".backoff".
func (l *LLM) attempt(ctx context.Context, p llm.CallParams, name string, attempt int, exchange func(context.Context) error) (err error) {
	if p.AttemptPermits != nil {
		release, aerr := p.AttemptPermits(ctx)
		if aerr != nil {
			return aerr
		}
		defer func() {
			if s, ok := stage.Get(ctx); err != nil && ok && !strings.HasSuffix(s, ".backoff") {
				stage.Set(ctx, s+".backoff")
			}
			release()
		}()
	}
	stage.Set(ctx, fmt.Sprintf("llm.%s.%s.attempt=%d/%d", name, p.Scope, attempt+1, p.MaxRetries+1))
	actx := ctx
	if l.opts.Timeout > 0 {
		var cancel context.CancelFunc
		actx, cancel = context.WithTimeout(ctx, seconds(l.opts.Timeout))
		defer cancel()
	}
	err = exchange(actx)
	if te := (*llm.TransportError)(nil); errors.As(err, &te) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(actx.Err(), context.DeadlineExceeded) {
			return &llm.TransportError{Class: "TimeoutError", Err: err}
		}
	}
	return err
}

func (l *LLM) post(ctx context.Context, req request, payload []byte) (any, error) {
	if l.login != nil {
		return l.askPlan(ctx, req, payload)
	}
	token := l.opts.APIKey
	if l.Token != nil {
		token = l.Token()
	}
	return l.send(ctx, req, payload, token, func(resp *http.Response) (any, error) {
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, transportFailure(err)
		}
		v, err := pyjson.Loads(data)
		if err != nil {
			return nil, classed(err)
		}
		return v, nil
	})
}

// send posts payload; read reads a successful answer.
func (l *LLM) send(ctx context.Context, req request, payload []byte, token string, read func(*http.Response) (any, error)) (any, error) {
	hr, err := l.newRequest(ctx, http.MethodPost, req.path, "application/json", token, payload)
	if err != nil {
		return nil, err
	}
	for _, h := range req.headers {
		hr.Header.Set(h[0], h[1])
	}
	llm.Apply(hr)
	resp, err := l.client().Do(hr)
	if err != nil {
		return nil, transportFailure(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		data, err := io.ReadAll(resp.Body)
		return nil, failure(resp, data, err)
	}
	return read(resp)
}

func (l *LLM) newRequest(ctx context.Context, method, path, contentType, token string, payload []byte) (*http.Request, error) {
	token, err := azureauth.Key(ctx, token)
	if err != nil {
		return nil, err
	}
	hr, err := http.NewRequestWithContext(ctx, method, l.endpoint(path), bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Accept", "application/json")
	if contentType != "" {
		hr.Header.Set("Content-Type", contentType)
	}
	hr.Header.Set("Authorization", "Bearer "+token)
	for _, h := range l.headers {
		hr.Header.Set(h[0], h[1])
	}
	return hr, nil
}

// failure is the SDK's error of an exchange; err is what sending the request or reading the answer gave.
func failure(resp *http.Response, data []byte, err error) error {
	if err != nil {
		return transportFailure(err)
	}
	if resp.StatusCode >= 400 {
		api, se := newAPIStatus(resp.StatusCode, resp.Header, data)
		return &statusFailure{api: api, err: se}
	}
	return nil
}

func transportFailure(err error) error {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &llm.TransportError{Class: "APITimeoutError", Msg: "Request timed out.", Err: err}
	}
	return &llm.TransportError{Class: "APIConnectionError", Msg: "Connection error.", Err: err}
}

// Call runs one request with up to MaxRetries retries: transport failures and retryable empty
// replies back off exponentially, HTTP errors with jitter (401/403 fail at once, a far 429
// reset defers); a structured reply is repaired locally after a completed generation, and one
// that stays unparsable is re-requested.
func (l *LLM) Call(ctx context.Context, p llm.CallParams) (llm.Result, error) {
	if l.ollamaNative(p) {
		return l.callOllama(ctx, p)
	}
	start := clock.MonoNow()
	responses := l.opts.Provider == responsesProvider || l.login != nil
	var req request
	var traced []llm.Message
	if responses {
		req = l.responsesRequest(ctx, p)
		traced = bodyMessages(req.body, "input")
		p.Messages = traced
	} else {
		req = l.buildRequest(ctx, p)
		traced = bodyMessages(req.body, "messages")
	}
	if l.login != nil {
		req.body = planBody(req.body)
	}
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
		var resp any
		err := l.attempt(ctx, p, l.opts.Provider, attempt, func(ctx context.Context) (err error) {
			resp, err = l.post(ctx, req, payload)
			return err
		})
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
				if sf.api.code == 400 && p.ResponseFormat != nil && !responses {
					if result := toolUseFailed(p.ResponseFormat, sf.api.body); result != nil {
						return l.recovered(ctx, p, result, start)
					}
				}
				lastErr = sf.err
				if last {
					return llm.Result{}, sf.err
				}
				l.recordRetried(ctx, p, sf.err, attemptStart, &stash)
				if err := l.sleep(ctx, llm.JitteredBackoff(attempt, p.InitialBackoff, p.MaxBackoff, l.random)); err != nil {
					return llm.Result{}, err
				}
				continue
			default:
				return llm.Result{}, err
			}
		}

		usage := visibleUsage(resp)
		if responses {
			usage = responsesUsage(resp)
		}
		stash = &usage
		llm.SetResponseUsage(ctx, usage)
		var content, finish string
		complete := true
		if responses {
			content, finish, err = responsesReply(resp)
		} else {
			var choice any
			content, choice, err = l.content(resp, p.Scope, p.ResponseFormat)
			finish = finishReasonText(choice)
			complete = slices.Contains(completedFinishReasons, finish)
		}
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
			result, err = ParseJSONReply(stripReasoningTags(content), p, complete)
			if isDecodeError(err) {
				lastErr = err
				if last {
					return llm.Result{}, err
				}
				l.recordRetried(ctx, p, err, attemptStart, &stash)
				if err := l.sleep(ctx, exponential(attempt, p.InitialBackoff, p.MaxBackoff)); err != nil {
					return llm.Result{}, err
				}
				continue
			}
			if err != nil {
				return llm.Result{}, err
			}
		}
		l.record(ctx, llm.CallRecord{
			Scope: p.Scope, Messages: traced, ResponseContent: spanText(result), Usage: usage,
			Duration: clock.Since(start), FinishReason: finish, ServedBy: servedBy(resp),
		})
		return llm.Result{Content: result, Usage: usage}, nil
	}
	if lastErr != nil {
		return llm.Result{}, lastErr
	}
	return llm.Result{}, errors.New("LLM call failed after all retries with no exception captured")
}

// recovered answers a tool_use_failed 400 with the tool call it carried, unvalidated; it is
// traced as a success with no tokens.
func (l *LLM) recovered(ctx context.Context, p llm.CallParams, result any, start time.Time) (llm.Result, error) {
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
	r.Provider, r.Model = l.opts.Provider, l.opts.Model
	r.Measure(ctx)
	if l.Recorder == nil {
		return
	}
	l.Recorder.RecordLLMCall(ctx, r)
}

func bodyMessages(body *pyjson.OrderedMap, key string) []llm.Message {
	v, _ := body.Get(key)
	list, _ := v.([]any)
	out := make([]llm.Message, len(list))
	for i, m := range list {
		role, _ := get(m, "role").(string)
		content, _ := get(m, "content").(string)
		parts, _ := get(m, "content").([]any)
		out[i] = llm.Message{Role: role, Content: content, Parts: parts}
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
