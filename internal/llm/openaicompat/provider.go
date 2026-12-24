// Package openaicompat is the provider for OpenAI-compatible chat completion APIs (OpenRouter,
// OpenAI, Groq, Ollama and the other base-URL aliases): the request body, headers, the
// per-attempt retry loop, rate-limit deferral, reasoning-tag and fence stripping, and the
// startup probe.
package openaicompat

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
	"github.com/nkopylov/hindsight-go-port/internal/version"
)

// Providers are the provider names this implementation serves.
var Providers = []string{
	"openai", "groq", "ollama", "ollama-cloud", "lmstudio", "minimax", "deepseek", "volcano",
	"openrouter", "requesty", "zai", "opencode-go", "atlas", "meta", "fireworks", responsesProvider,
}

var defaultBaseURLs = map[string]string{
	"groq":         "https://api.groq.com/openai/v1",
	"ollama":       "http://localhost:11434/v1",
	"ollama-cloud": "https://ollama.com/v1",
	"lmstudio":     "http://localhost:1234/v1",
	"minimax":      "https://api.minimax.io/v1",
	"deepseek":     "https://api.deepseek.com",
	"openrouter":   "https://openrouter.ai/api/v1",
	"requesty":     "https://router.requesty.ai/v1",
	"zai":          "https://api.z.ai/api/coding/paas/v4",
	"opencode-go":  "https://opencode.ai/zen/go/v1",
	"atlas":        "https://api.atlascloud.ai/v1",
	"meta":         "https://api.meta.ai/v1",
	"fireworks":    "https://api.fireworks.ai/inference/v1",
}

var keyRequired = []string{
	"openai", "groq", "minimax", "deepseek", "openrouter", "requesty", "zai", "opencode-go", "atlas", "meta", "ollama-cloud",
	responsesProvider,
}

const (
	defaultSeed                     = 4242
	jsonModeUserHint                = "Return valid json only."
	verificationMaxCompletionTokens = 512
	schemaInstruction               = "Respond with one JSON object holding your answer, shaped as this JSON Schema describes. " +
		"The schema is a description, not the answer: never repeat it."
)

// Options are the provider's construction values and the global settings it reads per call.
type Options struct {
	Provider        string
	APIKey          string
	BaseURL         string
	Model           string
	ReasoningEffort *string
	// Timeout is the per-attempt wall-clock cap in seconds; ConnectTimeout caps the TCP connect
	// (0 or less: no separate cap).
	Timeout           float64
	ConnectTimeout    float64
	GroqServiceTier   *string
	OpenAIServiceTier *string
	ExtraBody         *pyjson.OrderedMap
	DefaultHeaders    [][2]string
	CacheAffinity     *string
	OllamaNumCtx      *int
	// OpencodeDomains are the hosts besides opencode.ai that get the x-opencode-session header.
	OpencodeDomains []string

	JSONMode          *bool
	RetainJSONMode    *bool
	EnforceSchema     bool
	LlamacppNoGrammar bool
	SendBankAsUser    bool

	// Fireworks holds the settings of its Batch API.
	Fireworks FireworksBatch
}

// OptionsFromConfig reads the process-wide LLM settings, as the default provider is built from them.
func OptionsFromConfig(c *config.StaticConfig) (Options, error) {
	o := Options{
		Provider:          c.LLMProvider,
		Model:             c.LLMModel,
		ReasoningEffort:   c.LLMReasoningEffort,
		Timeout:           c.LLMTimeout,
		ConnectTimeout:    c.LLMConnectTimeout,
		OpenAIServiceTier: c.LLMOpenaiServiceTier,
		CacheAffinity:     c.LLMCacheAffinity,
		OllamaNumCtx:      c.LLMOllamaNumCtx,
		JSONMode:          c.LLMOpenaiCompatibleJSONMode,
		RetainJSONMode:    c.RetainLLMOpenaiCompatibleJSONMode,
		EnforceSchema:     c.LLMOpenaiCompatibleEnforceSchema,
		LlamacppNoGrammar: c.LlamacppNoGrammar,
		SendBankAsUser:    c.LLMSendBankAsUser,
		OpencodeDomains:   c.LLMOpencodeDomains,
		Fireworks:         FireworksBatch{BaseURL: c.FireworksBatchBaseURL, MaxWaitSeconds: c.FireworksBatchMaxWaitSeconds},
	}
	if c.FireworksAccountID != nil {
		o.Fireworks.AccountID = *c.FireworksAccountID
	}
	if c.LLMAPIKey != nil {
		o.APIKey = *c.LLMAPIKey
	}
	if c.LLMBaseURL != nil {
		o.BaseURL = *c.LLMBaseURL
	}
	if c.LLMGroqServiceTier != "" {
		o.GroqServiceTier = &c.LLMGroqServiceTier
	}
	if o.APIKey == "" && !slices.Contains([]string{"ollama", "lmstudio", "nous", chatgptProvider}, o.Provider) {
		return o, fmt.Errorf("HINDSIGHT_API_LLM_API_KEY environment variable is required for provider '%s'", o.Provider)
	}
	var err error
	if o.ExtraBody, err = jsonObject(c.LLMExtraBody); err != nil {
		return o, err
	}
	if o.DefaultHeaders, err = headerList(c.LLMDefaultHeaders); err != nil {
		return o, err
	}
	return o, nil
}

func headerList(raw config.JSON) ([][2]string, error) {
	headers, err := jsonObject(raw)
	if headers == nil || err != nil {
		return nil, err
	}
	var out [][2]string
	for k, v := range headers.All() {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("LLM default header %q must be a string", k)
		}
		out = append(out, [2]string{k, s})
	}
	return out, nil
}

func jsonObject(raw config.JSON) (*pyjson.OrderedMap, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	v, err := pyjson.Loads(raw)
	if err != nil || v == nil {
		return nil, err
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, errors.New("expected a JSON object")
	}
	return m, nil
}

// LLM is one OpenAI-compatible provider. It implements llm.Interface.
type LLM struct {
	opts     Options
	baseURL  string
	query    [][2]string
	headers  [][2]string
	affinity affinityMode
	// login is set for the provider "chatgpt" only.
	login   PlanLogin
	batches *http.Client

	// Client sends the requests; nil uses a client whose dialer honours ConnectTimeout.
	Client   *http.Client
	Recorder llm.Recorder
	Clock    clock.Clock
	// Token is the bearer token of the next request, for a login whose token changes; nil: the API key.
	Token func() string
	// Sleep and Rand replace the backoff sleep and the jitter draw in tests.
	Sleep func(context.Context, time.Duration) error
	Rand  func() float64
}

// New validates the options and resolves the base URL, key, cache affinity and headers.
func New(o Options) (*LLM, error) {
	if !slices.Contains(Providers, o.Provider) {
		return nil, fmt.Errorf("OpenAICompatibleLLM only supports: %s. Got: %s", strings.Join(Providers, ", "), o.Provider)
	}
	return build(o)
}

func build(o Options) (*LLM, error) {
	mode, err := parseCacheAffinity(o.CacheAffinity)
	if err != nil {
		return nil, err
	}
	base := o.BaseURL
	if base == "" {
		base = defaultBaseURLs[o.Provider]
	}
	if (o.Provider == "lmstudio" || o.Provider == "ollama") && base != "" {
		base = ensureV1(base)
	}
	if (o.Provider == "ollama" || o.Provider == "lmstudio") && o.APIKey == "" {
		o.APIKey = "local"
	}
	if slices.Contains(keyRequired, o.Provider) && o.APIKey == "" {
		return nil, fmt.Errorf("API key is required for %s", o.Provider)
	}
	if o.OllamaNumCtx != nil && *o.OllamaNumCtx < 1 {
		return nil, fmt.Errorf("ollama_num_ctx must be >= 1, got %d", *o.OllamaNumCtx)
	}
	l := &LLM{opts: o, baseURL: base, batches: BatchClient(o.Timeout, o.ConnectTimeout)}
	if o.Provider == "fireworks" {
		l.batches = &http.Client{Transport: remote.Transport(fireworksTimeout)}
	}
	if u, err := url.Parse(base); err == nil && u.RawQuery != "" {
		vals, _ := url.ParseQuery(u.RawQuery)
		for _, kv := range strings.Split(u.RawQuery, "&") {
			k, _, _ := strings.Cut(kv, "=")
			k, _ = url.QueryUnescape(k)
			if v := vals[k]; len(v) > 0 && !slices.ContainsFunc(l.query, func(p [2]string) bool { return p[0] == k }) {
				l.query = append(l.query, [2]string{k, v[0]})
			}
		}
		u.RawQuery = ""
		l.baseURL = u.String()
	}
	l.affinity = resolveCacheAffinity(mode, o.Provider, l.baseURL)
	l.headers = slices.Clone(o.DefaultHeaders)
	if o.Provider == "openrouter" {
		l.headers = withOpenRouterAttribution(l.headers)
	}
	if !slices.ContainsFunc(l.headers, func(h [2]string) bool { return strings.EqualFold(h[0], "user-agent") }) {
		l.headers = append(l.headers, [2]string{"User-Agent", "hindsight/openai-compatible/" + version.API})
	}
	l.headers = withSDKHeaders(l.headers)
	return l, nil
}

// withOpenRouterAttribution adds Hindsight's OpenRouter app headers unless the operator set any
// of the three attribution headers: all or nothing.
func withOpenRouterAttribution(headers [][2]string) [][2]string {
	if slices.ContainsFunc(headers, func(h [2]string) bool {
		n := strings.ToLower(h[0])
		return n == "http-referer" || n == "x-title" || n == "x-openrouter-title"
	}) {
		return headers
	}
	return append(headers, [2]string{"HTTP-Referer", "https://github.com/vectorize-io/hindsight"},
		[2]string{"X-OpenRouter-Title", "Hindsight"})
}

// FromConfig is the default provider of the process-wide LLM settings.
func FromConfig(c *config.StaticConfig) (*LLM, error) {
	o, err := OptionsFromConfig(c)
	if err != nil {
		return nil, err
	}
	return New(o)
}

func ensureV1(base string) string {
	u, err := url.Parse(base)
	if err != nil || strings.Trim(u.Path, "/") != "" {
		return base
	}
	u.Path = "/v1"
	return u.String()
}

// BaseURL is the resolved base URL without its query.
func (l *LLM) BaseURL() string { return l.baseURL }

// SupportsAttemptScopedConcurrency is true: permits are held per upstream attempt.
func (l *LLM) SupportsAttemptScopedConcurrency() bool { return true }

// Cleanup closes idle connections.
func (l *LLM) Cleanup() error {
	l.batches.CloseIdleConnections()
	if l.Client != nil {
		l.Client.CloseIdleConnections()
	}
	return nil
}

// VerifyConnection is the startup probe: "Say 'ok'" with a 512-token budget, 2 retries and
// backoff 0.5..2 s.
func (l *LLM) VerifyConnection(ctx context.Context) error { return l.VerifyThrough(ctx, l.Call) }

// VerifyThrough is VerifyConnection for a provider that wraps Call.
func (l *LLM) VerifyThrough(ctx context.Context, call func(context.Context, llm.CallParams) (llm.Result, error)) error {
	n := verificationMaxCompletionTokens
	_, err := call(ctx, llm.CallParams{
		Messages:            []llm.Message{{Role: "user", Content: "Say 'ok'"}},
		MaxCompletionTokens: &n,
		MaxRetries:          2,
		InitialBackoff:      0.5,
		MaxBackoff:          2.0,
		Scope:               "verification",
	})
	if err != nil {
		return &VerifyError{Msg: fmt.Sprintf("Connection verification failed for %s/%s: %s", l.opts.Provider, l.opts.Model, err), Err: err}
	}
	return nil
}

// VerifyError is the RuntimeError a failed startup probe raises.
type VerifyError struct {
	Msg string
	Err error
}

func (e *VerifyError) Error() string   { return e.Msg }
func (e *VerifyError) Unwrap() error   { return e.Err }
func (e *VerifyError) PyClass() string { return "RuntimeError" }

func (l *LLM) client() *http.Client {
	if l.Client != nil {
		return l.Client
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if c := l.opts.ConnectTimeout; c > 0 {
		d := &net.Dialer{Timeout: seconds(min(c, l.opts.Timeout)), KeepAlive: 30 * time.Second}
		tr.DialContext = d.DialContext
	}
	l.Client = &http.Client{Transport: tr}
	return l.Client
}

func (l *LLM) now() time.Time {
	if l.Clock != nil {
		return l.Clock.Now()
	}
	return clock.Real{}.Now()
}

func (l *LLM) sleep(ctx context.Context, secs float64) error {
	d := seconds(secs)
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

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// TakesCredentials reports whether a call can carry its own key: not on Ollama's native route, the Responses API or
// a subscription, as in Hindsight.
func (l *LLM) TakesCredentials() bool {
	return l.opts.Provider != "ollama" && l.opts.Provider != responsesProvider && l.login == nil && l.Token == nil
}

// HeaderNames are the configured headers and those of the SDK's variables.
func (l *LLM) HeaderNames() []string { return Names(l.headers) }

// Names are the names of headers.
func Names(headers [][2]string) []string {
	out := make([]string, len(headers))
	for i, h := range headers {
		out[i] = h[0]
	}
	return out
}
