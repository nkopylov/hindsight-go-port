// Package dimension determines, at startup, the embedding dimension and the embedding model id
// of the configured OpenAI-compatible embeddings backend (openai, openrouter, requesty, hindsight and openai-codex): from
// HINDSIGHT_API_EMBEDDINGS_OPENAI_DIMENSIONS, from the table of known OpenAI models, or by a probe
// request embedding ["test"].
package dimension

import (
	"context"
	"fmt"
	"math/big"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/cloudkey"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm/codex"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/version"
)

// Setting is the session setting every server connection carries, naming the embedding model it
// writes with.
const Setting = "hindsight.embedding_model"

const (
	openRouterBaseURL    = "https://openrouter.ai/api/v1"
	requestyBaseURL      = "https://router.requesty.ai/v1"
	hindsightBaseURL     = "https://inference.hindsight.ai/v1"
	hindsightModel       = "hs-embed-1"
	defaultOpenAIBaseURL = "https://api.openai.com/v1"
	userAgent            = "hindsight/openai-compatible/" + version.API
	requestTimeout       = 60 * time.Second
)

var modelDimensions = map[string]int{
	"text-embedding-3-small": 1536,
	"text-embedding-3-large": 3072,
	"text-embedding-ada-002": 1536,
}

// droppedProviders are the embeddings providers the port does not carry (DV-23).
var droppedProviders = []string{"onnx", "litellm-sdk"}

// KnownDimension is the dimension of an OpenAI embedding model given by its exact name.
func KnownDimension(model string) (int, bool) {
	d, ok := modelDimensions[model]
	return d, ok
}

// ModelID is the stable name of the model vectors are written with: provider, model, dimension.
func ModelID(provider, model string, dim int) string {
	return fmt.Sprintf("%s:%s:%d", provider, model, dim)
}

// RetryPolicy bounds the retries of the startup probe on top of the transport's own retries.
type RetryPolicy struct {
	MaxRetries     int
	InitialBackoff float64 // seconds
	MaxBackoff     float64 // seconds
	BudgetSeconds  float64
}

// Backend is an OpenAI-compatible embeddings endpoint as the server builds it from the config.
type Backend struct {
	Model        string
	BaseURL      string      // without query; "/embeddings" is appended
	DefaultQuery [][2]string // query parameters of the configured base URL, sent on every request
	APIKey       string
	Login        *codex.Auth // the token's source instead of APIKey, nil for every provider but openai-codex
	Dimensions   *int
	ExtraBody    *pyjson.OrderedMap // merged into every request body; nil when unset or falsy
	MaxRetries   int                // transport retries per call
	Retry        RetryPolicy
	Timeout      time.Duration

	Client *http.Client
	Sleep  func(context.Context, time.Duration) error
	Rand   func() float64
	Now    func() time.Time
}

// Result is what startup needs: the vector dimension and the embedding model id.
type Result struct {
	Dimension int
	ModelID   string
}

// Resolve builds the backend from the static config and determines the dimension and model id;
// environ supplies OPENAI_BASE_URL for provider openai without a configured base URL.
func Resolve(ctx context.Context, s *config.StaticConfig, environ []string) (Result, error) {
	b, err := FromConfig(s, environ)
	if err != nil {
		return Result{}, err
	}
	dim, err := b.Dimension(ctx)
	if err != nil {
		return Result{}, err
	}
	return Result{Dimension: dim, ModelID: ModelID(b.ProviderName(), b.Model, dim)}, nil
}

// FromConfig builds the backend of an OpenAI-compatible HINDSIGHT_API_EMBEDDINGS_PROVIDER.
func FromConfig(s *config.StaticConfig, environ []string) (*Backend, error) {
	provider := pyfmt.Lower(s.EmbeddingsProvider)
	b := &Backend{
		Dimensions: s.EmbeddingsOpenaiDimensions,
		MaxRetries: s.EmbeddingsMaxRetries,
		Retry: RetryPolicy{
			MaxRetries:     s.EmbeddingsMaxRetries,
			InitialBackoff: s.EmbeddingsInitialBackoff,
			MaxBackoff:     s.EmbeddingsMaxBackoff,
			BudgetSeconds:  s.EmbeddingsRetryBudget,
		},
		Timeout: requestTimeout,
	}
	var baseURL string
	switch provider {
	case "openai":
		if s.EmbeddingsOpenaiAPIKey == nil || *s.EmbeddingsOpenaiAPIKey == "" {
			return nil, &config.Error{Msg: "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY or HINDSIGHT_API_LLM_API_KEY is required when HINDSIGHT_API_EMBEDDINGS_PROVIDER is 'openai'"}
		}
		b.APIKey, b.Model = *s.EmbeddingsOpenaiAPIKey, s.EmbeddingsOpenaiModel
		if s.EmbeddingsOpenaiBaseURL != nil {
			baseURL = *s.EmbeddingsOpenaiBaseURL
		}
	case "openai-codex":
		file, err := codex.AuthFile("")
		if err != nil {
			return nil, err
		}
		if b.Login, err = codex.LoadAuth(file, clock.Real{}); err != nil {
			return nil, err
		}
		b.Model, baseURL = s.EmbeddingsOpenaiModel, defaultOpenAIBaseURL
	case "openrouter":
		if s.EmbeddingsOpenrouterAPIKey == nil || *s.EmbeddingsOpenrouterAPIKey == "" {
			return nil, &config.Error{Msg: "HINDSIGHT_API_EMBEDDINGS_OPENROUTER_API_KEY, HINDSIGHT_API_OPENROUTER_API_KEY, or HINDSIGHT_API_LLM_API_KEY is required when HINDSIGHT_API_EMBEDDINGS_PROVIDER is 'openrouter'"}
		}
		b.APIKey, b.Model, baseURL = *s.EmbeddingsOpenrouterAPIKey, s.EmbeddingsOpenrouterModel, openRouterBaseURL
	case "requesty":
		if s.EmbeddingsRequestyAPIKey == nil || *s.EmbeddingsRequestyAPIKey == "" {
			return nil, &config.Error{Msg: "HINDSIGHT_API_EMBEDDINGS_REQUESTY_API_KEY, HINDSIGHT_API_REQUESTY_API_KEY, or HINDSIGHT_API_LLM_API_KEY is required when HINDSIGHT_API_EMBEDDINGS_PROVIDER is 'requesty'"}
		}
		b.APIKey, b.Model, baseURL = *s.EmbeddingsRequestyAPIKey, s.EmbeddingsRequestyModel, requestyBaseURL
	case "hindsight":
		key := cloudkey.OrSaved(s.EmbeddingsHindsightAPIKey)
		if key == "" {
			return nil, &config.Error{Msg: "HINDSIGHT_API_EMBEDDINGS_HINDSIGHT_API_KEY is required when HINDSIGHT_API_EMBEDDINGS_PROVIDER is 'hindsight' (or run `hindsight-admin cloud login`)"}
		}
		b.APIKey, b.Model, baseURL, b.Dimensions = key, hindsightModel, hindsightBaseURL, nil
	default:
		if slices.Contains(droppedProviders, provider) {
			return nil, &config.UnsupportedError{Msg: fmt.Sprintf("HINDSIGHT_API_EMBEDDINGS_PROVIDER=%s (only local, openai, openai-codex, openrouter, requesty, cohere, google, zeroentropy, hindsight, nvidia, litellm, tei)", s.EmbeddingsProvider)}
		}
		return nil, &config.Error{Msg: fmt.Sprintf("Unknown embeddings provider: %s. Supported: 'local', 'onnx', 'tei', 'openai', 'openai-codex', 'openrouter', 'requesty', 'cohere', 'google', 'zeroentropy', 'hindsight', 'nvidia', 'litellm', 'litellm-sdk'", provider)}
	}
	if baseURL != "" {
		b.BaseURL, b.DefaultQuery = splitBaseURL(baseURL)
	} else {
		b.BaseURL = defaultOpenAIBaseURL
		for _, kv := range environ {
			if v, ok := strings.CutPrefix(kv, "OPENAI_BASE_URL="); ok {
				b.BaseURL = v
			}
		}
	}
	if provider == "hindsight" || provider == "openai-codex" {
		return b, nil
	}
	extra, err := extraBody(s.EmbeddingsOpenaiExtraBody)
	if err != nil {
		return nil, err
	}
	b.ExtraBody = extra
	return b, nil
}

// ProviderName is the provider part of the model id; the other OpenAI-compatible ones build the same client.
func (b *Backend) ProviderName() string {
	if b.Login != nil {
		return codex.Provider
	}
	return "openai"
}

// Dimension returns the configured dimension, the known dimension of the model, or the length of
// the vector the endpoint returns for the probe.
func (b *Backend) Dimension(ctx context.Context) (int, error) {
	if b.Dimensions != nil {
		return *b.Dimensions, nil
	}
	if d, ok := KnownDimension(b.Model); ok {
		return d, nil
	}
	body, err := b.ProbeBody()
	if err != nil {
		return 0, err
	}
	return callWithRetry(ctx, b, func() (int, error) { return b.embedDimension(ctx, body) })
}

// ProbeBody is the request body of the startup probe as it goes on the wire.
func (b *Backend) ProbeBody() ([]byte, error) {
	m := pyjson.NewOrderedMap()
	m.Set("model", b.Model)
	m.Set("input", []any{"test"})
	m.Set("encoding_format", "base64")
	if b.ExtraBody != nil {
		for k, v := range b.ExtraBody.All() {
			m.Set(k, v)
		}
	}
	s, err := pyjson.Dumps(m, pyjson.Options{Separators: &[2]string{",", ":"}})
	if err != nil {
		return nil, err
	}
	return []byte(s), nil
}

// splitBaseURL moves the query of a configured base URL into default query parameters (first
// value per name, blank values dropped).
func splitBaseURL(raw string) (string, [][2]string) {
	rest, frag, hasFrag := strings.Cut(raw, "#")
	base, query, ok := strings.Cut(rest, "?")
	if !ok || query == "" {
		return raw, nil
	}
	if hasFrag {
		base += "#" + frag
	}
	var out [][2]string
	for part := range strings.SplitSeq(query, "&") {
		name, value, ok := strings.Cut(part, "=")
		if !ok || value == "" {
			continue
		}
		name, value = unquotePlus(name), unquotePlus(value)
		if !slices.ContainsFunc(out, func(kv [2]string) bool { return kv[0] == name }) {
			out = append(out, [2]string{name, value})
		}
	}
	return base, out
}

func unquotePlus(s string) string {
	if u, err := url.QueryUnescape(s); err == nil {
		return u
	}
	return strings.ReplaceAll(s, "+", " ")
}

func extraBody(raw config.JSON) (*pyjson.OrderedMap, error) {
	if raw == nil {
		return nil, nil
	}
	v, err := pyjson.Loads(raw)
	if err != nil {
		return nil, err
	}
	if !truthy(v) {
		return nil, nil
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, &config.Error{Msg: fmt.Sprintf("HINDSIGHT_API_EMBEDDINGS_OPENAI_EXTRA_BODY must be a JSON object, got %s", raw)}
	}
	return m, nil
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case int64:
		return x != 0
	case *big.Int:
		return x.Sign() != 0
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case *pyjson.OrderedMap:
		return x.Len() > 0
	}
	return true
}

func (b *Backend) client() *http.Client {
	if b.Client != nil {
		return b.Client
	}
	return &http.Client{Timeout: b.Timeout}
}

func (b *Backend) sleep(ctx context.Context, d time.Duration) error {
	if b.Sleep != nil {
		return b.Sleep(ctx, d)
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

func (b *Backend) random() float64 {
	if b.Rand != nil {
		return b.Rand()
	}
	return rand.Float64()
}

func (b *Backend) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return clock.Real{}.Now()
}
