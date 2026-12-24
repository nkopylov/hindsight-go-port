// Package anthropic is the provider for Anthropic's Messages API: the request body with its cache
// markers and structured output, the per-attempt retry loop, and the startup probe.
package anthropic

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

const (
	provider         = "anthropic"
	defaultBaseURL   = "https://api.anthropic.com"
	apiVersion       = "2026-10-21"
	userAgent        = "AsyncAnthropic/Python 2.14.0"
	defaultMaxTokens = 64000
	defaultTimeout   = 300.0
)

// Options are the provider's construction values.
type Options struct {
	APIKey  string
	BaseURL string
	Model   string
	// Timeout is the per-attempt wall-clock cap in seconds (0: 300); ConnectTimeout caps the TCP
	// connect (0 or less: no separate cap).
	Timeout        float64
	ConnectTimeout float64
	ExtraBody      *pyjson.OrderedMap
	DefaultHeaders [][2]string
	// OpencodeDomains are the hosts besides opencode.ai that get the x-opencode-session header.
	OpencodeDomains []string

	federation *federation // gives the credentials when there is no APIKey
}

// OptionsFromConfig reads the process-wide LLM settings.
func OptionsFromConfig(c *config.StaticConfig) (Options, error) {
	o := Options{Model: c.LLMModel, Timeout: c.LLMTimeout, ConnectTimeout: c.LLMConnectTimeout, OpencodeDomains: c.LLMOpencodeDomains}
	if c.LLMAPIKey != nil {
		o.APIKey = *c.LLMAPIKey
	}
	if c.LLMBaseURL != nil {
		o.BaseURL = *c.LLMBaseURL
	}
	var err error
	if o.APIKey == "" {
		if os.Getenv(envFederationRule) == "" {
			return o, fmt.Errorf("HINDSIGHT_API_LLM_API_KEY environment variable is required for provider '%s'", provider)
		}
		if o.APIKey = cmp.Or(os.Getenv("ANTHROPIC_API_KEY"), os.Getenv("ANTHROPIC_AUTH_TOKEN")); o.APIKey != "" {
			slog.Warn("ANTHROPIC_API_KEY or ANTHROPIC_AUTH_TOKEN is set and used instead of " + envFederationRule + "; unset it to use the federation.")
		} else if o.federation, err = newFederation(apiBase(o.BaseURL)); err != nil {
			return o, err
		}
	}
	if o.ExtraBody, err = openaicompat.JSONObject(c.LLMExtraBody); err != nil {
		return o, err
	}
	if o.DefaultHeaders, err = openaicompat.HeaderList(c.LLMDefaultHeaders); err != nil {
		return o, err
	}
	if c.LLMReasoningEffort != nil {
		slog.Warn("reasoning_effort=" + pyval.Repr(*c.LLMReasoningEffort) + " is ignored: the " + provider + " provider " +
			"has no reasoning-effort control. Remove the setting or switch provider to apply it.")
	}
	return o, nil
}

// LLM is the Anthropic provider. It implements llm.Interface.
type LLM struct {
	opts    Options
	client  *http.Client
	batches *http.Client
	// outputFormatRejected is set once the endpoint refused output_config: from then on a strict
	// call puts its schema in the prompt.
	outputFormatRejected atomic.Bool

	Recorder llm.Recorder
	// Sleep and Rand replace the backoff sleep and the jitter draw in tests.
	Sleep func(context.Context, time.Duration) error
	Rand  func() float64
}

// New is a provider with o's settings.
func New(o Options) *LLM {
	if o.Timeout == 0 {
		o.Timeout = defaultTimeout
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if o.ConnectTimeout > 0 {
		d := &net.Dialer{Timeout: seconds(min(o.ConnectTimeout, o.Timeout)), KeepAlive: 30 * time.Second}
		tr.DialContext = d.DialContext
	}
	o.DefaultHeaders = append(openaicompat.EnvHeaders("ANTHROPIC_CUSTOM_HEADERS"), o.DefaultHeaders...)
	return &LLM{opts: o, client: &http.Client{Transport: tr}, batches: openaicompat.BatchClient(o.Timeout, o.ConnectTimeout)}
}

func (l *LLM) endpoint() string {
	base := apiBase(l.opts.BaseURL)
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	return base + "v1/messages"
}

// SupportsAttemptScopedConcurrency is true: permits are held per upstream attempt.
func (l *LLM) SupportsAttemptScopedConcurrency() bool { return true }

// TakesCredentials is true: a call can carry its own key.
func (l *LLM) TakesCredentials() bool { return true }

// HeaderNames are the configured headers.
func (l *LLM) HeaderNames() []string { return openaicompat.Names(l.opts.DefaultHeaders) }

// CachesMarkedPrefix is true: Claude caches the prompt up to a cache_control marker.
func (l *LLM) CachesMarkedPrefix() bool { return true }

// Cleanup closes idle connections.
func (l *LLM) Cleanup() error {
	l.client.CloseIdleConnections()
	l.batches.CloseIdleConnections()
	return nil
}

// VerifyConnection is the startup probe: "Say 'ok'" with a 10-token budget and no retries.
func (l *LLM) VerifyConnection(ctx context.Context) error {
	n := 10
	_, err := l.Call(ctx, llm.CallParams{
		Messages:            []llm.Message{{Role: "user", Content: "Say 'ok'"}},
		MaxCompletionTokens: &n,
		InitialBackoff:      llm.DefaultInitialBackoff,
		MaxBackoff:          llm.DefaultMaxBackoff,
		Scope:               "verification",
	})
	if err != nil {
		return &openaicompat.VerifyError{Msg: "Failed to verify Anthropic connection: " + err.Error(), Err: err}
	}
	return nil
}

func (l *LLM) sleep(ctx context.Context, secs float64) error {
	if l.Sleep != nil {
		return l.Sleep(ctx, seconds(secs))
	}
	t := time.NewTimer(seconds(secs))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (l *LLM) random() float64 {
	if l.Rand != nil {
		return l.Rand()
	}
	return rand.Float64()
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }
