package xaioauth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/oauthstore"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Provider is the configured provider name this implementation serves.
const Provider = "xai-oauth"

const (
	defaultBaseURL     = "https://api.x.ai/v1"
	spendingLimitCode  = "personal-team-blocked:spending-limit"
	maxErrorDetail     = 200
	minAdmissionSecond = 60.0
)

var debugHeaders = []string{"Via", "X-Request-Id", "Cf-Ray", "Server", "Date"}

// upstreamError is an answer the caller cannot use: an HTTP error, or a 2xx (status 0) without content.
type upstreamError struct {
	msg        string
	retryable  bool
	retryAfter *float64
	status     int
}

func (e *upstreamError) Error() string   { return e.msg }
func (e *upstreamError) PyClass() string { return "_UpstreamStatusError" }
func (e *upstreamError) StatusCode() int { return e.status }

type quotaError struct{ error }

func (quotaError) PyClass() string { return "XaiOAuthQuotaExhaustedError" }

// LLM implements llm.Interface.
type LLM struct {
	llm.Calls
	baseURL        string
	effort         *string
	timeout        float64
	logHeaders     bool
	auth           *auth
	client         atomic.Pointer[http.Client]
	connectTimeout float64

	transport http.RoundTripper // nil: a new one for each client

	// Sleep replaces the backoff sleep in tests.
	Sleep func(context.Context, time.Duration) error
}

// New reads the settings only: a missing login fails the calls, not the start.
func New(c *config.StaticConfig, timeout float64, clk clock.Clock) (*LLM, error) {
	a, err := newAuth(c, clk)
	if err != nil {
		return nil, err
	}
	base := defaultBaseURL
	for _, u := range []*string{c.LLMBaseURL, c.XaiOauthBaseURL} {
		if u != nil && *u != "" {
			base = *u
		}
	}
	return &LLM{Calls: llm.Calls{Provider: Provider, Model: c.LLMModel}, baseURL: strings.TrimRight(base, "/"), effort: c.LLMReasoningEffort,
		timeout: timeout, connectTimeout: c.LLMConnectTimeout, logHeaders: c.XaiOauthDebugHeaders, auth: a, Sleep: llm.Sleep}, nil
}

// UseTransport sends the provider's requests and its token refreshes through rt, for tests.
func (l *LLM) UseTransport(rt http.RoundTripper) { l.transport, l.auth.client.Transport = rt, rt }

// SupportsAttemptScopedConcurrency is true: permits are held per upstream attempt.
func (l *LLM) SupportsAttemptScopedConcurrency() bool { return true }

// SupportsVision implements llm.VisionReporter.
func (l *LLM) SupportsVision() *bool {
	yes := true
	return &yes
}

// Cleanup closes idle connections.
func (l *LLM) Cleanup() error {
	l.recycle()
	return nil
}

func (l *LLM) httpClient() *http.Client {
	if c := l.client.Load(); c != nil {
		return c
	}
	rt := l.transport
	if rt == nil {
		rt = oauthstore.Transport(l.timeout, l.connectTimeout)
	}
	l.client.CompareAndSwap(nil, &http.Client{Transport: rt})
	return l.httpClient()
}

// recycle makes the next request open a new connection: the pooled one can lead to the same broken replica.
func (l *LLM) recycle() {
	if c := l.client.Swap(nil); c != nil {
		c.CloseIdleConnections()
	}
}

// VerifyConnection is the startup probe. An exhausted quota is not a configuration error.
func (l *LLM) VerifyConnection(ctx context.Context) error {
	n := 16
	_, err := l.Call(ctx, llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "Say 'ok'"}}, MaxCompletionTokens: &n,
		MaxRetries: 2, InitialBackoff: 0.5, MaxBackoff: 2, Scope: "verification"})
	var quota quotaError
	var ue *upstreamError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &quota):
		slog.WarnContext(ctx, "xai-oauth quota exhausted for "+l.Model+", continuing startup: "+err.Error())
		return nil
	case errors.As(err, &ue) && ue.status == 429:
		slog.WarnContext(ctx, "xai-oauth rate limited for "+l.Model+", continuing startup: "+err.Error())
		return nil
	}
	return &llm.RuntimeError{Msg: "xai-oauth connection verification failed for " + l.Model + ": " + err.Error(), Err: err}
}

type schemaFormat interface {
	Strict() *pyjson.OrderedMap
	Provider() *pyjson.OrderedMap
}

func (l *LLM) body(p llm.CallParams) (*pyjson.OrderedMap, []llm.Message) {
	messages := slices.Clone(p.Messages)
	var format *pyjson.OrderedMap
	if sf, ok := p.ResponseFormat.(schemaFormat); ok && p.StrictSchema {
		format = llm.Object("type", "json_schema", "json_schema", llm.Object("name", "response", "strict", true, "schema", sf.Strict()))
	} else if ok {
		msg := "\n\nYou must respond with valid JSON matching this schema:\n" + openaicompat.CompactJSON(sf.Provider())
		_, toolTurn := p.ResponseFormat.(*toolschema.Format)
		last := len(messages) - 1
		switch {
		case toolTurn && last >= 0 && messages[last].Role == "user" && messages[last].Parts == nil:
			messages[last].Content += msg
		case last >= 0 && messages[0].Parts == nil:
			messages[0].Content += msg
		default:
			messages = append(messages, llm.Message{Role: "system", Content: pyfmt.Strip(msg)})
		}
		format = llm.Object("type", "json_object")
	}
	list := make([]any, len(messages))
	for i, m := range messages {
		list[i] = llm.Object("role", m.Role, "content", m.ContentValue())
	}
	body := llm.Object("model", l.Model, "messages", list)
	if e := l.effort; e != nil && *e != "" && pyfmt.Lower(pyfmt.Strip(*e)) != "none" { // xAI rejects "none"
		body.Set("reasoning_effort", *e)
	}
	if p.MaxCompletionTokens != nil {
		body.Set("max_tokens", int64(*p.MaxCompletionTokens))
	}
	if p.Temperature != nil {
		body.Set("temperature", *p.Temperature)
	}
	if format != nil {
		body.Set("response_format", format)
	}
	return body, messages
}

// Call runs one request with up to MaxRetries retries: transport failures, 408, 429, 5xx, unusable answers and a
// refresh that may work later back off exponentially. A 401 refreshes the token and repeats the request once.
func (l *LLM) Call(ctx context.Context, p llm.CallParams) (llm.Result, error) {
	start := clock.MonoNow()
	body, messages := l.body(p)
	data, err := pyjson.Dumps(body, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return llm.Result{}, err
	}
	conversation, _ := openaicompat.AffinityID(ctx, messages)
	var usage llm.TokenUsage
	for attempt := 0; ; attempt++ {
		attemptStart := clock.MonoNow()
		var c completion
		err := p.RunAttempt(ctx, "xai_oauth", attempt, func() (err error) {
			c, err = l.request(ctx, []byte(data), conversation)
			return err
		})
		var result any
		if err == nil {
			usage = c.usage
			llm.SetResponseUsage(ctx, usage)
			result, err = l.result(p, c)
		}
		if err == nil {
			l.Record(ctx, llm.CallRecord{Scope: p.Scope, Messages: messages, ResponseContent: openaicompat.SpanText(result),
				Usage: usage, Duration: clock.Since(start), FinishReason: c.finish})
			return llm.Result{Content: result, Usage: usage}, nil
		}
		if ctx.Err() != nil {
			return llm.Result{}, ctx.Err()
		}
		wait := p.Backoff(attempt)
		var ue *upstreamError
		var te *llm.TransportError
		var de *pyjson.DecodeError
		switch {
		case errors.As(err, &ue):
			if !ue.retryable || attempt >= p.MaxRetries {
				return llm.Result{}, err
			}
			if ue.status >= 500 {
				l.recycle()
			}
			if ue.retryAfter != nil {
				wait = min(max(seconds(*ue.retryAfter), wait), seconds(p.MaxBackoff))
			}
		case errors.As(err, &te), errors.As(err, &de), llm.PyClassOf(err) == "XaiOAuthRefreshError":
			if attempt >= p.MaxRetries {
				return llm.Result{}, err
			}
		default:
			return llm.Result{}, err
		}
		l.Retried(ctx, p, err, clock.Since(attemptStart), &usage)
		if err := l.Sleep(ctx, wait); err != nil {
			return llm.Result{}, err
		}
	}
}

func (l *LLM) result(p llm.CallParams, c completion) (any, error) {
	where := fmt.Sprintf("(model=%s, scope=%s", l.Model, p.Scope)
	switch {
	case !c.chosen:
		return nil, &upstreamError{msg: l.host() + " returned no choices " + where + ")", retryable: true}
	case c.text == "" && c.finish == "content_filter":
		return nil, &llm.ContentPolicyError{Msg: l.host() + " blocked the request " + where + ", finish_reason=content_filter); not retrying"}
	case c.text == "":
		return nil, &upstreamError{msg: l.host() + " returned empty message content " + where + ", finish_reason=" + cmp.Or(c.finish, "None") + ")",
			retryable: true}
	case p.ResponseFormat == nil:
		return c.text, nil
	}
	return openaicompat.ParseJSONReply(c.text, p, c.finish != "length")
}

// host is where requests go, which may be a proxy.
func (l *LLM) host() string {
	if u, err := url.Parse(l.baseURL); err == nil && u.Hostname() != "" {
		return strings.ToLower(u.Hostname())
	}
	return l.baseURL
}

func (l *LLM) request(ctx context.Context, body []byte, conversation string) (completion, error) {
	// A token must outlive the request it is sent with.
	token, err := l.auth.token(ctx, max(minAdmissionSecond, l.timeout))
	if err != nil {
		return completion{}, err
	}
	resp, err := l.post(ctx, body, token, conversation)
	if err == nil && resp.Status == 401 {
		slog.WarnContext(ctx, "xai-oauth upstream rejected the access token (401); refreshing once and retrying")
		if token, err = l.auth.refresh(ctx, "reactive (HTTP 401 from api.x.ai)", 0, token); err != nil {
			return completion{}, err
		}
		if resp, err = l.post(ctx, body, token, conversation); err == nil && resp.Status == 401 {
			return completion{}, loginRequired("api.x.ai rejected the access token even after a refresh.")
		}
	}
	if err != nil {
		return completion{}, err
	}
	size := pyfmt.Len(resp.Body)
	if resp.Status == 403 {
		return completion{}, forbidden(resp.Body)
	}
	if resp.Status >= 400 {
		msg := fmt.Sprintf("%s returned HTTP %d (%d bytes)", l.host(), resp.Status, size)
		if d := errorDetail(resp.Body); d != "" {
			msg += ": " + d
		}
		e := &upstreamError{msg: msg, status: resp.Status, retryable: resp.Status == 408 || resp.Status == 429 || resp.Status >= 500}
		if s, err := strconv.ParseFloat(pyfmt.Strip(resp.Header.Get("Retry-After")), 64); err == nil && s >= 0 {
			e.retryAfter = &s
		}
		return completion{}, e
	}
	c, ok := parseCompletion(resp.Body)
	if !ok {
		return c, &upstreamError{msg: fmt.Sprintf("%s returned an unparseable success body (%d bytes)", l.host(), size), retryable: true}
	}
	return c, nil
}

func (l *LLM) post(ctx context.Context, body []byte, token, conversation string) (*oauthstore.Response, error) {
	header := map[string]string{"Content-Type": "application/json", "Accept": "application/json", "Authorization": "Bearer " + token}
	if conversation != "" {
		header["x-grok-conv-id"] = conversation
	}
	actx, cancel := context.WithTimeout(ctx, seconds(l.timeout))
	defer cancel()
	resp, err := oauthstore.Do(actx, l.httpClient(), http.MethodPost, l.baseURL+"/chat/completions", header, body, seconds(l.timeout))
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case actx.Err() != nil:
		return nil, &llm.TransportError{Class: "TimeoutError", Err: err}
	default:
		return nil, err
	}
	if l.logHeaders && (resp.Status < 200 || resp.Status > 299) {
		var present []string
		for _, name := range debugHeaders {
			if v := resp.Header.Get(name); v != "" {
				present = append(present, strings.ToLower(name)+": "+v)
			}
		}
		slog.InfoContext(ctx, fmt.Sprintf("xai-oauth non-2xx reply: status=%d headers={%s}", resp.Status, strings.Join(present, ", ")))
	}
	return resp, nil
}

// forbidden is a 403's meaning: a spent quota, an account without API access, or a refused request. The login is fine in each.
func forbidden(body string) error {
	m := oauthstore.Object(body)
	code := cmp.Or(oauthstore.Str(oauthstore.Get(m, "error"), "code"), oauthstore.Str(m, "error"), oauthstore.Str(m, "code"))
	switch {
	case strings.Contains(body, spendingLimitCode):
		return quotaError{errors.New("xAI stopped the request at the account spending limit (" + spendingLimitCode + //nolint:staticcheck // Hindsight's text
			"). The credential is fine; raise or wait out the limit.")}
	case code == "":
		return openaicompat.PyError("XaiOAuthEntitlementError", "xAI refused API access to this OAuth grant (HTTP 403). xAI may restrict OAuth API "+
			"access by subscription tier; verify the account tier or use an api.x.ai API key provider instead "+
			"(provider: openai with an api.x.ai base URL).")
	}
	return &upstreamError{msg: "xAI refused the request with HTTP 403 (code=" + code + ")"}
}

func scalar(v any) string {
	switch v.(type) {
	case string, int64:
		return pyfmt.Strip(openaicompat.PyStr(v))
	}
	return ""
}

// errorDetail is the code and message of an error body; the rest of it may repeat the prompt.
func errorDetail(body string) string {
	m := oauthstore.Object(body)
	failure := oauthstore.Get(m, "error")
	code, message := scalar(oauthstore.Get(m, "code")), scalar(failure)
	if _, ok := failure.(*pyjson.OrderedMap); ok {
		code, message = cmp.Or(scalar(oauthstore.Get(failure, "code")), code), scalar(oauthstore.Get(failure, "message"))
	}
	detail := code
	switch {
	case detail == "":
		detail = message
	case message != "" && message != code:
		detail += ": " + message
	}
	if pyfmt.Len(detail) > maxErrorDetail {
		detail = pyfmt.RStrip(pyfmt.Slice(detail, 0, maxErrorDetail)) + "..."
	}
	return detail
}

type completion struct {
	chosen       bool
	text, finish string
	usage        llm.TokenUsage
}

// parseCompletion reads a chat completion; ok is false when a field has a type it cannot have.
func parseCompletion(body string) (c completion, ok bool) {
	m := oauthstore.Object(body)
	if m == nil {
		return c, false
	}
	ok = true
	object := func(m any, key string) *pyjson.OrderedMap {
		v := oauthstore.Get(m, key)
		o, is := v.(*pyjson.OrderedMap)
		ok = ok && (v == nil || is)
		return o
	}
	str := func(m any, key string) string {
		v := oauthstore.Get(m, key)
		s, is := v.(string)
		ok = ok && (v == nil || is)
		return s
	}
	count := func(m *pyjson.OrderedMap, key string) int64 {
		if m == nil {
			return 0
		}
		v, present := m.Get(key)
		n := number(v)
		if !present {
			return 0
		}
		if n == nil || *n != float64(int64(*n)) {
			ok = false
			return 0
		}
		return int64(*n)
	}
	choices, present := m.Get("choices")
	list, is := choices.([]any)
	ok = ok && (is || !present)
	for i, choice := range list {
		if _, is := choice.(*pyjson.OrderedMap); !is {
			return c, false
		}
		content, finish := str(object(choice, "message"), "content"), str(choice, "finish_reason")
		if i == 0 {
			c.chosen, c.text, c.finish = true, content, finish
		}
	}
	u := object(m, "usage")
	c.usage = llm.TokenUsage{InputTokens: count(u, "prompt_tokens"), OutputTokens: count(u, "completion_tokens"), TotalTokens: count(u, "total_tokens"),
		CachedTokens: count(object(u, "prompt_tokens_details"), "cached_tokens"), ThoughtsTokens: count(object(u, "completion_tokens_details"), "reasoning_tokens")}
	if t := c.usage.ThoughtsTokens; t != 0 {
		// xAI may count reasoning inside or beside completion_tokens; the total holds it once either way.
		c.usage.TotalTokens = max(0, c.usage.TotalTokens-t)
		c.usage.OutputTokens = max(0, c.usage.TotalTokens-c.usage.InputTokens)
	}
	return c, ok
}
