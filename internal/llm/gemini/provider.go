// Package gemini is the provider for generateContent of the Gemini API and of Vertex AI: the conversion of chat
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
	// Provider is the provider name of the Gemini API.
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
	// AccountURL is HINDSIGHT_API_LLM_BASE_URL: no request goes there, but it is part of the name of the account
	// that owns a batch.
	AccountURL string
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
	// PromptCache lets the API keep the system prompts that calls mark with CacheSystem.
	PromptCache bool
	// Vertex, when set, sends the calls to Vertex AI and APIKey is unused.
	Vertex *Vertex
}

// OptionsFromConfig reads the process-wide LLM settings. Like the SDK, the provider takes its base
// URL only from GOOGLE_GEMINI_BASE_URL (HINDSIGHT_API_LLM_BASE_URL is ignored) and its API version
// from GOOGLE_GENAI_API_VERSION.
func OptionsFromConfig(c *config.Config) (Options, error) {
	s := &c.Static
	o := Options{BaseURL: os.Getenv(baseURLEnv), APIVersion: os.Getenv(apiVersionEnv), Model: s.LLMModel, Timeout: s.LLMTimeout, ServiceTier: s.LLMGeminiServiceTier,
		PromptCache: s.LLMPromptCacheEnabled}
	if s.LLMBaseURL != nil {
		o.AccountURL = *s.LLMBaseURL
	}
	if s.LLMProvider == VertexProvider {
		o.Vertex = &Vertex{Region: s.LLMVertexaiRegion}
		o.BaseURL, o.ServiceTier = os.Getenv(vertexBaseURLEnv), nil
		if s.LLMVertexaiProjectID != nil {
			o.Vertex.Project = *s.LLMVertexaiProjectID
		}
		if s.LLMVertexaiServiceAccountKey != nil {
			o.Vertex.KeyFile = *s.LLMVertexaiServiceAccountKey
		}
	} else if s.LLMAPIKey == nil || *s.LLMAPIKey == "" {
		return o, fmt.Errorf("HINDSIGHT_API_LLM_API_KEY environment variable is required for provider '%s'", Provider)
	} else {
		o.APIKey = *s.LLMAPIKey
	}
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

// LLM is the Gemini API or Vertex AI provider. It implements llm.Interface.
type LLM struct {
	name      string
	opts      Options
	endpoint  string
	root      string // the base URL without the version
	version   string
	modelPath string // the model's resource name
	cache     promptCache
	signIn    *signIn
	extra     map[string]any

	// Client sends the requests; nil is http.DefaultClient.
	Client   *http.Client
	Recorder llm.Recorder
	// Sleep and Rand replace the backoff sleep and the jitter draw in tests.
	Sleep func(context.Context, time.Duration) error
	Rand  func() float64
}

// New validates the options and resolves the endpoint.
func New(o Options) (*LLM, error) {
	name := Provider
	if o.Vertex != nil {
		name = VertexProvider
		if o.Vertex.Project == "" {
			return nil, errors.New("HINDSIGHT_API_LLM_VERTEXAI_PROJECT_ID is required for Vertex AI provider. Set it to your GCP project ID.") //nolint:staticcheck // the reference's text
		}
		o.Model = strings.TrimPrefix(o.Model, "google/")
	} else if o.APIKey = strings.TrimSpace(o.APIKey); o.APIKey == "" {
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
		if o.Vertex != nil {
			o.BaseURL = o.Vertex.baseURL()
		}
	}
	base, err := url.Parse(o.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("the provider's base URL: %w", err)
	}
	path := o.Model
	if !strings.HasPrefix(path, "models/") && !strings.HasPrefix(path, "tunedModels/") {
		path = "models/" + path
	}
	version := o.APIVersion
	if version == "" || version == "beta" {
		version = apiVersion
		if o.Vertex != nil {
			version = vertexAPIVersion
		}
	}
	if o.Vertex != nil {
		path = o.Vertex.modelPath(o.Model)
	}
	root := *base
	root.Path = strings.TrimSuffix(base.Path, "/")
	base.Path = root.Path + "/" + version + "/" + path + ":generateContent"
	extra, err := extraSettings(o.ExtraBody)
	if err != nil {
		return nil, err
	}
	l := &LLM{name: name, opts: o, endpoint: base.String(), root: root.String(), version: version, modelPath: path, extra: extra}
	if o.Vertex != nil {
		if l.signIn, err = newSignIn(o.Vertex.KeyFile); err != nil {
			return nil, err
		}
	}
	return l, nil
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
		return &openaicompat.VerifyError{Msg: fmt.Sprintf("Failed to verify %s connection: %s", strings.ToUpper(l.name), err), Err: err}
	}
	return nil
}

func (l *LLM) client() *http.Client {
	if l.Client != nil {
		return l.Client
	}
	return http.DefaultClient
}

func (l *LLM) header(ctx context.Context) (http.Header, error) {
	h := http.Header{"Content-Type": {"application/json"}, "User-Agent": {"hindsight/gemini/" + version.API}}
	if l.signIn != nil {
		return h, l.vertexHeaders(ctx, h)
	}
	h.Set("X-Goog-Api-Key", l.opts.APIKey)
	return h, nil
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

// Model is the model's name without the google/ prefix Vertex AI model names may have.
func (l *LLM) Model() string { return l.opts.Model }
