package codex

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/oauthstore"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
)

// Provider is the configured provider name this implementation serves.
const Provider = "openai-codex"

const (
	defaultBaseURL = "https://chatgpt.com/backend-api"
	// The backend serves newer models only to its own CLI's identity.
	originator     = "codex_cli_rs"
	userAgent      = "codex_cli_rs/0.0.0 (Hindsight)"
	defaultTimeout = 120.0
)

// Options are the provider's construction values; Home is the directory of its auth.json, "" for
// CODEX_HOME or ~/.codex.
type Options struct {
	BaseURL         string
	Model           string
	ReasoningEffort *string
	ExtraBody       *pyjson.OrderedMap
	Home            string
	Timeout         float64
	ConnectTimeout  float64
}

// OptionsFromConfig reads the process-wide LLM settings.
func OptionsFromConfig(c *config.StaticConfig) (Options, error) {
	o := Options{Model: c.LLMModel, ReasoningEffort: c.LLMReasoningEffort, Timeout: c.LLMTimeout, ConnectTimeout: c.LLMConnectTimeout}
	if c.LLMBaseURL != nil {
		o.BaseURL = *c.LLMBaseURL
	}
	if c.LLMCodexHome != nil {
		o.Home = *c.LLMCodexHome
	}
	var err error
	o.ExtraBody, err = openaicompat.JSONObject(c.LLMExtraBody)
	return o, err
}

// LLM implements llm.Interface.
type LLM struct {
	opts Options
	auth *Auth
	llm.Calls

	// Client sends the requests to the backend.
	Client *http.Client
	clock  clock.Clock
	// Sleep replaces the backoff sleep in tests.
	Sleep func(context.Context, time.Duration) error
}

// New reads the login; without one the error is an *llm.UnavailableError.
func New(o Options, clk clock.Clock) (*LLM, error) {
	file, err := AuthFile(o.Home)
	if err != nil {
		return nil, err
	}
	auth, err := loadAuth(file, clk, "\nRun 'codex auth login' to authenticate with ChatGPT Plus/Pro.", "Expected auth_mode='chatgpt', got: ")
	if err != nil {
		return nil, &llm.UnavailableError{Msg: fmt.Sprintf("Failed to load Codex OAuth credentials from %s: %v\n\n"+
			"To set up Codex authentication:\n"+
			"1. Install Codex CLI: npm install -g @openai/codex\n"+
			"2. Login: codex auth login\n"+
			"3. Verify: ls %s\n\n"+
			"(Set CODEX_HOME to use a credentials directory other than ~/.codex.)\n\n"+
			"Or use a different provider (openai, anthropic, gemini) with API keys.", file, err, file)}
	}
	o.BaseURL = strings.TrimRight(o.BaseURL, "/")
	if o.BaseURL == "" || strings.HasSuffix(o.BaseURL, "/v1") { // the base URL of an OpenAI-compatible proxy
		o.BaseURL = defaultBaseURL
	}
	o.Model = strings.TrimPrefix(o.Model, "openai/")
	o.Timeout = cmp.Or(o.Timeout, defaultTimeout)
	return &LLM{opts: o, auth: auth, Calls: llm.Calls{Provider: Provider, Model: o.Model},
		Client: &http.Client{Transport: oauthstore.Transport(o.Timeout, o.ConnectTimeout)}, clock: clk, Sleep: llm.Sleep}, nil
}

// UseTransport sends the provider's requests and its token refreshes through rt, for tests.
func (l *LLM) UseTransport(rt http.RoundTripper) {
	l.Client.Transport, l.auth.Client.Transport = rt, rt
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// SupportsAttemptScopedConcurrency is true: permits are held per upstream attempt.
func (l *LLM) SupportsAttemptScopedConcurrency() bool { return true }

// SupportsVision implements llm.VisionReporter.
func (l *LLM) SupportsVision() *bool {
	yes := true
	return &yes
}

// Cleanup closes idle connections.
func (l *LLM) Cleanup() error {
	l.Client.CloseIdleConnections()
	return nil
}

// VerifyConnection is the startup probe. An exhausted quota is not a configuration error.
func (l *LLM) VerifyConnection(ctx context.Context) error {
	n := 10
	_, err := l.Call(ctx, llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "Say 'ok'"}}, MaxCompletionTokens: &n,
		MaxRetries: 2, InitialBackoff: 0.5, MaxBackoff: 2, Scope: "verification"})
	if err == nil {
		return nil
	}
	if text := err.Error(); strings.Contains(text, "429") || strings.Contains(text, "usage_limit_reached") {
		slog.WarnContext(ctx, fmt.Sprintf("Codex LLM quota exhausted for %s, continuing startup: %s", l.opts.Model, text))
		return nil
	}
	return &llm.RuntimeError{Msg: fmt.Sprintf("Codex LLM connection verification failed for %s: %s", l.opts.Model, err), Err: err}
}

type schemaFormat interface {
	Strict() *pyjson.OrderedMap
	Provider() *pyjson.OrderedMap
}

// body is the request of one call and its prompt cache key.
func (l *LLM) body(ctx context.Context, p llm.CallParams) (*pyjson.OrderedMap, string) {
	var system string
	var turns []any
	for _, m := range p.Messages {
		if m.Role == "system" {
			if system != "" {
				system += "\n\n"
			}
			system += m.Content
			continue
		}
		turns = append(turns, llm.Object("type", "message", "role", m.Role, "content", openaicompat.ResponsesContent(m)))
	}
	sf, structured := p.ResponseFormat.(schemaFormat)
	if structured && !p.StrictSchema {
		msg := "\n\nYou must respond with valid JSON matching this schema:\n" + openaicompat.CompactJSON(sf.Provider())
		_, toolTurn := p.ResponseFormat.(*toolschema.Format)
		if onTurn := toolschema.WithSchemaOnTurn(toolTurn, turns, msg); onTurn != nil {
			turns = onTurn
		} else {
			system += msg
		}
	}
	// The backend caches a system text as the first input message, not as the instructions.
	input := []any{}
	if system != "" {
		input = append(input, llm.Object("type", "message", "role", "developer", "content", system))
	}
	reasoning := pyjson.NewOrderedMap()
	if l.opts.ReasoningEffort != nil {
		reasoning.Set("effort", *l.opts.ReasoningEffort)
	}
	key, ok := openaicompat.AffinityID(ctx, p.Messages)
	if !ok {
		key = strings.ReplaceAll(ids.NewUUID().String(), "-", "")
	}
	body := llm.Object("model", l.opts.Model, "instructions", "", "input", append(input, turns...), "reasoning", reasoning,
		"store", false, "stream", true, "prompt_cache_key", key)
	if structured && p.StrictSchema {
		body.Set("text", llm.Object("format", llm.Object("type", "json_schema", "name", p.ResponseFormat.FormatName(),
			"schema", sf.Strict(), "strict", true)))
	}
	if l.opts.ExtraBody != nil {
		for k, v := range openaicompat.MergeExtra(body, l.opts.ExtraBody).All() {
			body.Set(k, v)
		}
	}
	v, _ := body.Get("prompt_cache_key")
	return body, openaicompat.PyStr(v)
}

// Call runs one request with up to MaxRetries retries: transport failures, failed streams, HTTP errors and
// unparsable replies back off exponentially. A 401 or 403 refreshes the token and repeats the request once.
func (l *LLM) Call(ctx context.Context, p llm.CallParams) (llm.Result, error) {
	start := clock.MonoNow()
	if err := l.auth.EnsureFresh(ctx); err != nil {
		return llm.Result{}, err
	}
	body, session := l.body(ctx, p)
	text, err := pyjson.Dumps(body, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return llm.Result{}, err
	}
	var usage llm.TokenUsage
	refreshed := false
	for attempt := 0; ; {
		attemptStart := clock.MonoNow()
		var r reply
		err := p.RunAttempt(ctx, "codex", attempt, func() (err error) {
			r, err = l.stream(ctx, []byte(text), session)
			return err
		})
		var result any
		if err == nil {
			usage = l.usage(p, r)
			llm.SetResponseUsage(ctx, usage)
			result = r.text
			if p.ResponseFormat != nil {
				result, err = openaicompat.ParseJSONReply(r.text, p, !r.incomplete)
			}
		}
		if err == nil {
			l.Record(ctx, llm.CallRecord{Scope: p.Scope, Messages: p.Messages, ResponseContent: openaicompat.SpanText(result),
				Usage: usage, Duration: clock.Since(start)})
			return llm.Result{Content: result, Usage: usage}, nil
		}

		var se *remote.StatusError
		var te *llm.TransportError
		var de *pyjson.DecodeError
		switch {
		case errors.As(err, &se) && (se.Code == 401 || se.Code == 403):
			if !refreshed {
				refreshed = true
				rerr := l.auth.Refresh(ctx, fmt.Sprintf("reactive (HTTP %d from codex backend)", se.Code), true)
				if rerr == nil {
					l.Retried(ctx, p, err, clock.Since(attemptStart), &usage)
					continue
				}
				if ctx.Err() != nil {
					return llm.Result{}, ctx.Err()
				}
				var expired *RefreshExpiredError
				if errors.As(rerr, &expired) {
					return llm.Result{}, &llm.RuntimeError{Msg: "Codex authentication failed and the refresh_token is no longer valid.\n" +
						"Run 'codex auth login' to re-authenticate.", Err: rerr}
				}
				slog.ErrorContext(ctx, "Codex token refresh attempt failed: "+llm.PyClassOf(rerr)+": "+rerr.Error())
			}
			return llm.Result{}, &llm.RuntimeError{Msg: "Codex authentication failed. Your OAuth token may have expired.\n" +
				"Run 'codex auth login' to re-authenticate.", Err: err}
		case se != nil:
			if at, ok := l.quotaReset(se); ok && at.Sub(l.clock.Now()).Seconds() > p.MaxBackoff {
				return llm.Result{}, &llm.RateLimitResetError{RetryAt: at, Msg: fmt.Sprintf("Codex quota exhausted (%s/%s, scope=%s); retry at %s",
					Provider, l.opts.Model, p.Scope, pyfmt.Isoformat(at))}
			}
		case errors.As(err, &te), errors.As(err, &de):
		default:
			return llm.Result{}, err
		}
		if attempt >= p.MaxRetries {
			return llm.Result{}, err
		}
		l.Retried(ctx, p, err, clock.Since(attemptStart), &usage)
		if err := l.Sleep(ctx, p.Backoff(attempt)); err != nil {
			return llm.Result{}, err
		}
		attempt++
	}
}

// usage is what the backend reported, else an estimate of four characters per token.
func (l *LLM) usage(p llm.CallParams, r reply) llm.TokenUsage {
	if r.usage != nil {
		return *r.usage
	}
	in := 0
	for _, m := range p.Messages {
		if m.Parts != nil {
			in += len(m.Parts)
		} else {
			in += pyfmt.Len(m.Content)
		}
	}
	u := llm.TokenUsage{InputTokens: int64(in / 4), OutputTokens: int64(pyfmt.Len(r.text) / 4)}
	u.TotalTokens = u.InputTokens + u.OutputTokens
	return u
}

// quotaReset is the instant a usage-limit answer names.
func (l *LLM) quotaReset(e *remote.StatusError) (time.Time, bool) {
	failure := oauthstore.Get(oauthstore.Object(e.Body), "error")
	if e.Code != 429 || oauthstore.Get(failure, "type") != "usage_limit_reached" {
		return time.Time{}, false
	}
	var secs float64
	switch v := oauthstore.Get(failure, "resets_at").(type) {
	case int64:
		secs = float64(v)
	case float64:
		secs = v
	}
	if !(secs > 0 && secs < 253402300800) { // the year 10000
		return time.Time{}, false
	}
	at := time.UnixMicro(int64(math.RoundToEven(secs * 1e6))).UTC()
	return at, at.After(l.clock.Now())
}

// stream sends one request and reads its event stream, both within the timeout: a backend that
// never stops sending would reset a timeout per read for ever.
func (l *LLM) stream(ctx context.Context, body []byte, session string) (reply, error) {
	actx, cancel := context.WithTimeout(ctx, seconds(l.opts.Timeout))
	defer cancel()
	r, err := l.exchange(actx, body, session)
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return r, ctx.Err()
	case errors.Is(actx.Err(), context.DeadlineExceeded):
		return r, &llm.TransportError{Class: "CodexRunawayStreamError", Msg: fmt.Sprintf("Codex response exceeded the %gs deadline "+
			"(HINDSIGHT_API_LLM_TIMEOUT or its per-operation override)", l.opts.Timeout), Err: err}
	}
	return r, err
}

func (l *LLM) exchange(ctx context.Context, body []byte, session string) (reply, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.opts.BaseURL+"/codex/responses", bytes.NewReader(body))
	if err != nil {
		return reply{}, err
	}
	token, account := l.auth.Token()
	for k, v := range map[string]string{
		"Accept": "*/*", "Content-Type": "application/json", "User-Agent": userAgent,
		"Authorization": "Bearer " + token, "ChatGPT-Account-ID": account,
		"Origin": "https://chatgpt.com", "originator": originator, "session-id": session,
	} {
		req.Header.Set(k, v)
	}
	resp, err := l.Client.Do(req)
	if err != nil {
		return reply{}, remote.TransportErrorFor(req.URL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			data = nil
		}
		return reply{}, &remote.StatusError{Code: resp.StatusCode, Body: string(data), URL: resp.Request.URL.String()}
	}
	return readStream(resp.Body)
}
