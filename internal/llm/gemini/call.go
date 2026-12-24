package gemini

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

// contentBlockReasons are the finish and block reasons of a refusal on content grounds, which a
// retry earns again.
var contentBlockReasons = []string{
	"SAFETY", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "JAILBREAK",
}

var jsonMediaType = regexp.MustCompile(`(?i)^(?:application/|[\w.-]+/[\w.-]+?\+)json$`)

// cacheRefusals may mean that the cached content is gone, or that this call cannot use it.
var cacheRefusals = []int{http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound}

func exponential(attempt int, initial, maxBackoff float64) float64 {
	return math.Min(initial*math.Ldexp(1, attempt), maxBackoff)
}

func isDecodeError(err error) bool {
	var de *pyjson.DecodeError
	return errors.As(err, &de)
}

// apiError is the SDK's exception for an answer whose status is not 200.
func apiError(resp *http.Response, data []byte) error {
	var details any
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if jsonMediaType.MatchString(mediaType) {
		if len(bytes.TrimSpace(data)) > 0 {
			v, err := pyjson.Loads(data)
			if err != nil {
				return openaicompat.Classed(err)
			}
			details = v
		}
	} else {
		m := pyjson.NewOrderedMap()
		m.Set("message", string(data))
		m.Set("status", strings.TrimPrefix(resp.Status, strconv.Itoa(resp.StatusCode)+" "))
		details = m
	}
	if l, ok := details.([]any); ok && len(l) == 1 {
		details = l[0]
	}
	var status any
	if m, ok := details.(*pyjson.OrderedMap); ok {
		inner, set := m.Get("error")
		_, isObject := inner.(*pyjson.OrderedMap)
		if !set || isObject {
			if status, ok = m.Get("status"); !ok {
				status = get(inner, "status")
			}
		}
	}
	class := "APIError"
	switch c := resp.StatusCode; {
	case c >= 400 && c < 500:
		class = "ClientError"
	case c >= 500 && c < 600:
		class = "ServerError"
	}
	return &llm.StatusError{Status: resp.StatusCode, Class: class,
		Msg: fmt.Sprintf("%d %s. %s", resp.StatusCode, openaicompat.PyStr(status), openaicompat.PyStr(details))}
}

// connectionError is the HTTP client's exception for a request that got no answer.
func connectionError(err error) *llm.TransportError {
	var op *net.OpError
	var dns *net.DNSError
	switch {
	case errors.As(err, &dns), errors.As(err, &op) && op.Op == "dial":
		return &llm.TransportError{Class: "ClientConnectorError", Msg: "Cannot connect to host: " + err.Error(), Err: err}
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return &llm.TransportError{Class: "ServerDisconnectedError", Msg: "Server disconnected", Err: err}
	case errors.Is(err, syscall.ECONNRESET):
		return &llm.TransportError{Class: "ClientOSError", Msg: err.Error(), Err: err}
	}
	return &llm.TransportError{Class: "ClientError", Msg: err.Error(), Err: err}
}

// send makes the HTTP request; a connection that failed is tried once more after 1 to 10 s.
func (l *LLM) send(ctx context.Context, payload []byte) (*http.Response, error) {
	header, err := l.header(ctx)
	if err != nil {
		return nil, err
	}
	return l.sendTo(ctx, http.MethodPost, l.endpoint, header, payload)
}

func (l *LLM) sendTo(ctx context.Context, method, url string, header http.Header, payload []byte) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header = header.Clone()
		resp, err := l.client().Do(req)
		if err == nil {
			return resp, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if attempt == 1 {
			return nil, connectionError(err)
		}
		if err := l.sleep(ctx, 1+math.Floor(10*l.random())); err != nil {
			return nil, err
		}
	}
}

// post sends one attempt, holding the attempt permits and the deadline for its duration. An
// attempt that fails with its permits held leaves the task's stage marked ".backoff".
func (l *LLM) post(ctx context.Context, p llm.CallParams, payload []byte, attempt int) (_ any, err error) {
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
	stage.Set(ctx, fmt.Sprintf("llm.gemini.%s.attempt=%d/%d", p.Scope, attempt+1, p.MaxRetries+1))
	actx, cancel := context.WithTimeout(ctx, time.Duration(l.opts.Timeout*float64(time.Second)))
	defer cancel()
	resp, err := l.send(actx, payload)
	var data []byte
	if err == nil {
		data, err = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil && actx.Err() == nil {
			err = &llm.TransportError{Class: "ClientPayloadError", Msg: "Response payload is not completed: " + err.Error(), Err: err}
		}
	}
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(actx.Err(), context.DeadlineExceeded):
		return nil, &llm.TransportError{Class: "TimeoutError", Err: err}
	default:
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, apiError(resp, data)
	}
	if len(data) == 0 {
		return pyjson.NewOrderedMap(), nil
	}
	v, err := pyjson.Loads(data)
	if err != nil {
		return nil, openaicompat.Classed(err)
	}
	return v, nil
}

func firstCandidate(resp any) any {
	if list, _ := get(resp, "candidates").([]any); len(list) > 0 {
		return list[0]
	}
	return nil
}

// replyText joins the text parts of the first candidate, thoughts left out; ok is false when it
// has none.
func replyText(resp any) (text string, ok bool) {
	parts, _ := get(get(firstCandidate(resp), "content"), "parts").([]any)
	var b strings.Builder
	for _, part := range parts {
		if s, isText := get(part, "text").(string); isText && get(part, "thought") != true {
			ok = true
			b.WriteString(s)
		}
	}
	return b.String(), ok
}

func usageOf(resp any) llm.TokenUsage {
	meta := get(resp, "usageMetadata")
	count := func(key string) int64 { n, _ := get(meta, key).(int64); return n }
	u := llm.TokenUsage{
		InputTokens:    count("promptTokenCount"),
		OutputTokens:   count("candidatesTokenCount"),
		CachedTokens:   count("cachedContentTokenCount"),
		ThoughtsTokens: count("thoughtsTokenCount"),
	}
	u.TotalTokens = u.InputTokens + u.OutputTokens
	return u
}

// finishReason is the first candidate's finish reason as the SDK's enum prints it.
func finishReason(resp any) string {
	if s, ok := get(firstCandidate(resp), "finishReason").(string); ok {
		return "FinishReason." + s
	}
	return "None"
}

func blockedReason(resp any) (string, bool) {
	for _, r := range []any{get(get(resp, "promptFeedback"), "blockReason"), get(firstCandidate(resp), "finishReason")} {
		if s, ok := r.(string); ok && slices.Contains(contentBlockReasons, s) {
			return s, true
		}
	}
	return "", false
}

// Call runs one request with up to MaxRetries retries. 401, 403 and 400 fail at once, 429 and 5xx
// back off with jitter, an empty reply or one that stays unparsable after repair exponentially. The first unparsable reply to
// a structured call moves the schema into the prompt for the attempts after it. An attempt that
// hits the deadline is repeated without a pause, at most twice.
func (l *LLM) Call(ctx context.Context, p llm.CallParams) (llm.Result, error) {
	start := clock.MonoNow()
	cached := l.cachedSystem(ctx, p)
	payload, err := l.payload(ctx, p, false, cached)
	if err != nil {
		return llm.Result{}, err
	}
	var stash llm.TokenUsage
	schemaInPrompt := false
	timeoutsLeft := timeoutRetries
	for attempt := 0; ; attempt++ {
		attemptStart := clock.MonoNow()
		last := attempt >= p.MaxRetries
		resp, err := l.post(ctx, p, payload, attempt)
		var result any
		if err == nil {
			stash = usageOf(resp)
			llm.SetResponseUsage(ctx, stash)
			text, ok := replyText(resp)
			if !ok {
				if reason, blocked := blockedReason(resp); blocked {
					return llm.Result{}, &llm.ContentPolicyError{Msg: fmt.Sprintf("Gemini blocked the request (%s); not retrying", reason)}
				}
				if last {
					return llm.Result{}, &runtimeError{fmt.Sprintf("Gemini returned empty response after %d attempts (reason: %s)",
						p.MaxRetries+1, finishReason(resp))}
				}
				l.recordRetried(ctx, p, &runtimeError{fmt.Sprintf("Gemini returned empty response (reason: %s)", finishReason(resp))},
					attemptStart, &stash)
				if err := l.sleep(ctx, exponential(attempt, p.InitialBackoff, p.MaxBackoff)); err != nil {
					return llm.Result{}, err
				}
				continue
			}
			result, err = text, nil
			if p.ResponseFormat != nil {
				result, err = openaicompat.ParseJSONReply(text, p, !strings.Contains(finishReason(resp), "MAX_TOKENS"))
			}
		}

		var te *llm.TransportError
		var se *llm.StatusError
		switch {
		case err == nil:
		case isDecodeError(err):
			err = openaicompat.Classed(err)
			if last {
				return llm.Result{}, err
			}
			l.recordRetried(ctx, p, err, attemptStart, &stash)
			if p.ResponseFormat != nil && !schemaInPrompt && cached == "" {
				schemaInPrompt = true
				if payload, err = l.payload(ctx, p, true, ""); err != nil {
					return llm.Result{}, err
				}
			}
			if err := l.sleep(ctx, exponential(attempt, p.InitialBackoff, p.MaxBackoff)); err != nil {
				return llm.Result{}, err
			}
			continue
		case cached != "" && errors.As(err, &se) && slices.Contains(cacheRefusals, se.Status):
			slog.WarnContext(ctx, fmt.Sprintf("Gemini cached call failed (%d); retrying uncached. Reason: %v", se.Status, err))
			l.forgetCached(cached)
			cached = ""
			l.recordRetried(ctx, p, err, attemptStart, &stash)
			if payload, err = l.payload(ctx, p, false, cached); err != nil {
				return llm.Result{}, err
			}
			attempt--
			continue
		case errors.As(err, &se):
			if last || se.Status != http.StatusTooManyRequests && se.Status < 500 {
				return llm.Result{}, err
			}
			l.recordRetried(ctx, p, err, attemptStart, &stash)
			if err := l.sleep(ctx, llm.JitteredBackoff(attempt, p.InitialBackoff, p.MaxBackoff, l.random)); err != nil {
				return llm.Result{}, err
			}
			continue
		case errors.As(err, &te) && te.Class == "TimeoutError":
			if last || timeoutsLeft == 0 {
				return llm.Result{}, err
			}
			timeoutsLeft--
			l.recordRetried(ctx, p, err, attemptStart, &stash)
			continue
		default:
			return llm.Result{}, openaicompat.Classed(err)
		}

		reason := finishReason(resp)
		if strings.Contains(reason, "MAX_TOKENS") && result != "" {
			slog.WarnContext(ctx, fmt.Sprintf("Gemini response truncated at max_output_tokens (scope=%s, model=%s, output_tokens=%d, "+
				"thoughts_tokens=%d). The visible output was cut off; raise the cap or leave it unset for reasoning models.",
				p.Scope, l.opts.Model, stash.OutputTokens, stash.ThoughtsTokens))
		}
		l.record(ctx, llm.CallRecord{Scope: p.Scope, Messages: p.Messages, ResponseContent: openaicompat.SpanText(result), Usage: stash,
			Duration: clock.Since(start), FinishReason: reason})
		return llm.Result{Content: result, Usage: stash}, nil
	}
}

// payload is the request body as the SDK serializes it.
func (l *LLM) payload(ctx context.Context, p llm.CallParams, schemaInPrompt bool, cached string) ([]byte, error) {
	body, err := l.buildBody(ctx, p, schemaInPrompt, cached)
	if err != nil {
		return nil, err
	}
	text, err := pyjson.Dumps(body, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return nil, err
	}
	return []byte(text), nil
}

// recordRetried traces a failed attempt that is about to be retried, with the usage of the reply
// it got (consumed, so a later attempt does not report it again).
func (l *LLM) recordRetried(ctx context.Context, p llm.CallParams, err error, started time.Time, stash *llm.TokenUsage) {
	l.record(ctx, llm.CallRecord{Scope: p.Scope, Messages: p.Messages, Usage: *stash, Duration: clock.Since(started), Err: err})
	*stash = llm.TokenUsage{}
	llm.SetResponseUsage(ctx, llm.TokenUsage{})
}

func (l *LLM) record(ctx context.Context, r llm.CallRecord) {
	r.Provider, r.Model = l.name, l.opts.Model
	r.Measure(ctx)
	if l.Recorder == nil {
		return
	}
	l.Recorder.RecordLLMCall(ctx, r)
}

// runtimeError is a reply without usable content, repeated up to the last attempt.
type runtimeError struct{ msg string }

func (e *runtimeError) Error() string   { return e.msg }
func (e *runtimeError) PyClass() string { return "RuntimeError" }
