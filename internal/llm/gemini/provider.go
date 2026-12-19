// Package gemini is the provider for the Gemini API's generateContent: the conversion of chat
// messages, response models and generation settings to its request, the retry loop with the
// schema-in-prompt fallback, and the startup probe.
package gemini

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/version"
)

const (
	// Provider is the provider name this implementation serves.
	Provider = "gemini"

	defaultBaseURL  = "https://generativelanguage.googleapis.com/"
	baseURLEnv      = "GOOGLE_GEMINI_BASE_URL"
	apiVersion      = "v1beta"
	apiVersionEnv   = "GOOGLE_GENAI_API_VERSION"
	defaultTimeout  = 90.0
	verifyMaxTokens = 100
	timeoutRetries  = 2
)

// Options are the provider's construction values.
type Options struct {
	APIKey string
	// BaseURL is the API's root, without the version.
	BaseURL string
	// APIVersion is the path's version; "" is v1beta, "beta" too (the SDK's alias).
	APIVersion string
	Model      string
	// Timeout is the per-attempt deadline in seconds; 0 is 90.
	Timeout float64
	// SafetySettings is the server-wide list of {category, threshold} objects; a list bound to the
	// call with llm.WithSafetySettings wins.
	SafetySettings any
	ServiceTier    *string
	// ExtraBody holds generation settings in the SDK's names (temperature, top_p, thinking_config).
	ExtraBody *pyjson.OrderedMap
}

// OptionsFromConfig reads the process-wide LLM settings. Like the SDK, the provider takes its base
// URL only from GOOGLE_GEMINI_BASE_URL (HINDSIGHT_API_LLM_BASE_URL is ignored) and its API version
// from GOOGLE_GENAI_API_VERSION.
func OptionsFromConfig(c *config.Config) (Options, error) {
	s := &c.Static
	o := Options{BaseURL: os.Getenv(baseURLEnv), APIVersion: os.Getenv(apiVersionEnv), Model: s.LLMModel, Timeout: s.LLMTimeout, ServiceTier: s.LLMGeminiServiceTier}
	if s.LLMAPIKey == nil || *s.LLMAPIKey == "" {
		return o, fmt.Errorf("HINDSIGHT_API_LLM_API_KEY environment variable is required for provider '%s'", Provider)
	}
	o.APIKey = *s.LLMAPIKey
	var err error
	if o.ExtraBody, err = openaicompat.JSONObject(s.LLMExtraBody); err != nil {
		return o, err
	}
	if raw := c.Bank.LLMGeminiSafetySettings; len(raw) > 0 {
		if o.SafetySettings, err = pyjson.Loads(raw); err != nil {
			return o, err
		}
	}
	return o, nil
}

// LLM is the Gemini API provider. It implements llm.Interface.
type LLM struct {
	opts     Options
	endpoint string
	extra    map[string]any

	// Client sends the requests; nil is http.DefaultClient.
	Client   *http.Client
	Recorder llm.Recorder
	// Sleep and Rand replace the backoff sleep and the jitter draw in tests.
	Sleep func(context.Context, time.Duration) error
	Rand  func() float64
}

// New validates the options and resolves the endpoint.
func New(o Options) (*LLM, error) {
	if o.APIKey = strings.TrimSpace(o.APIKey); o.APIKey == "" {
		return nil, errors.New("Gemini provider requires api_key") //nolint:staticcheck // the reference's text
	}
	if o.Model == "" {
		return nil, errors.New("model is required.") //nolint:staticcheck // the SDK's text
	}
	if strings.Contains(o.Model, "..") || strings.ContainsAny(o.Model, "?&") {
		return nil, errors.New("invalid model parameter.") //nolint:staticcheck // the SDK's text
	}
	if o.Timeout == 0 {
		o.Timeout = defaultTimeout
	}
	if o.BaseURL == "" {
		o.BaseURL = defaultBaseURL
	}
	base, err := url.Parse(o.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", baseURLEnv, err)
	}
	path := o.Model
	if !strings.HasPrefix(path, "models/") && !strings.HasPrefix(path, "tunedModels/") {
		path = "models/" + path
	}
	version := o.APIVersion
	if version == "" || version == "beta" {
		version = apiVersion
	}
	base.Path = strings.TrimSuffix(base.Path, "/") + "/" + version + "/" + path + ":generateContent"
	extra, err := extraSettings(o.ExtraBody)
	if err != nil {
		return nil, err
	}
	return &LLM{opts: o, endpoint: base.String(), extra: extra}, nil
}

// SupportsAttemptScopedConcurrency is true: permits are held per upstream attempt.
func (l *LLM) SupportsAttemptScopedConcurrency() bool { return true }

// Cleanup closes idle connections.
func (l *LLM) Cleanup() error {
	if l.Client != nil {
		l.Client.CloseIdleConnections()
	}
	return nil
}

// VerifyConnection is the startup probe: "Say 'ok'" with a 100-token budget, 2 retries and
// backoff 0.5..2 s.
func (l *LLM) VerifyConnection(ctx context.Context) error {
	n := verifyMaxTokens
	_, err := l.Call(ctx, llm.CallParams{
		Messages:            []llm.Message{{Role: "user", Content: "Say 'ok'"}},
		MaxCompletionTokens: &n,
		MaxRetries:          2,
		InitialBackoff:      0.5,
		MaxBackoff:          2.0,
		Scope:               "verification",
	})
	if err != nil {
		return &openaicompat.VerifyError{Msg: fmt.Sprintf("Failed to verify GEMINI connection: %s", err), Err: err}
	}
	return nil
}

func (l *LLM) client() *http.Client {
	if l.Client != nil {
		return l.Client
	}
	return http.DefaultClient
}

func (l *LLM) header() http.Header {
	return http.Header{
		"Content-Type":   {"application/json"},
		"User-Agent":     {"hindsight/gemini/" + version.API},
		"X-Goog-Api-Key": {l.opts.APIKey},
	}
}

func (l *LLM) sleep(ctx context.Context, secs float64) error {
	d := time.Duration(secs * float64(time.Second))
	if l.Sleep != nil {
		return l.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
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
