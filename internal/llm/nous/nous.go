package nous

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
)

// Provider is the configured provider name this implementation serves.
const Provider = "nous"

// LLM is the OpenAI-compatible provider with the login's token. Its own traces and errors name the
// provider "openai", as Hindsight's do.
type LLM struct {
	*openaicompat.LLM
	auth *auth
}

// New reads the login; without one the error is an *llm.UnavailableError. o.Provider and o.APIKey are not used.
func New(o openaicompat.Options, clk clock.Clock) (*LLM, error) {
	file, err := authFile()
	if err != nil {
		return nil, err
	}
	a, err := loadAuth(file, clk)
	if err != nil {
		return nil, &llm.UnavailableError{Msg: "Failed to load Nous Portal credentials: " + err.Error() + "\n\n" +
			"To set up Nous authentication:\n" +
			"1. Install Hermes: https://hermes-agent.nousresearch.com\n" +
			"2. Log in to Nous Portal: hermes portal\n" +
			"3. Verify: hermes portal status\n\n" +
			"Or use a different provider (openai, anthropic, gemini) with an API key."}
	}
	o.Provider, o.APIKey, o.BaseURL = "openai", a.token(), cmp.Or(o.BaseURL, a.inference)
	o.OpenAIServiceTier = nil
	inner, err := openaicompat.New(o)
	if err != nil {
		return nil, err
	}
	inner.Token, inner.Clock = a.token, clk
	return &LLM{LLM: inner, auth: a}, nil
}

// UseTransport sends the provider's requests and its token refreshes through rt, for tests.
func (l *LLM) UseTransport(rt http.RoundTripper) {
	l.Client, l.auth.client.Transport = &http.Client{Transport: rt}, rt
}

// Call refreshes a token that is about to expire, and repeats a call that got a 401 once with a new one.
func (l *LLM) Call(ctx context.Context, p llm.CallParams) (llm.Result, error) {
	if l.auth.stale() {
		if err := l.auth.refresh(ctx, "proactive (token near expiry)", false); err != nil {
			return llm.Result{}, err
		}
	}
	res, err := l.LLM.Call(ctx, p)
	var se *llm.StatusError
	if !errors.As(err, &se) || se.Status != 401 {
		return res, err
	}
	slog.WarnContext(ctx, "Nous 401 (call) — forcing token refresh and retrying once.")
	if rerr := l.auth.refresh(ctx, "reactive (HTTP 401 on call)", true); rerr != nil {
		var expired *RefreshExpiredError
		if errors.As(rerr, &expired) {
			return llm.Result{}, &llm.RuntimeError{Msg: "Nous authentication failed and the refresh_token is no longer valid.\n" +
				"Run 'hermes portal' to re-authenticate.", Err: rerr}
		}
		return llm.Result{}, rerr
	}
	return l.LLM.Call(ctx, p)
}

// VerifyConnection is the startup probe.
func (l *LLM) VerifyConnection(ctx context.Context) error { return l.VerifyThrough(ctx, l.Call) }
