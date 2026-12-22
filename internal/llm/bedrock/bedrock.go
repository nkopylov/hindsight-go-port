// Package bedrock is the provider for Amazon Bedrock's Converse API: the request each model family takes, AWS
// sign-in, the retry loop and the startup probe.
package bedrock

import (
	"cmp"
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Provider is the provider name.
const Provider = "bedrock"

const defaultTimeout = 300.0

// Options are the provider's construction values.
type Options struct {
	// APIKey is a Bedrock API key; empty signs requests with AWS credentials.
	APIKey  string
	BaseURL string
	Model   string
	Effort  string
	// Timeout is the per-attempt wall-clock cap in seconds (0: 300); ConnectTimeout caps the TCP
	// connect (0 or less: no separate cap).
	Timeout        float64
	ConnectTimeout float64
	ExtraBody      *pyjson.OrderedMap
	DefaultHeaders [][2]string
	ServiceTier    string
	// SchemaInPrompt puts the schema of a structured call in the prompt only.
	SchemaInPrompt bool
	// PromptCache overrides whether the system prompt is marked for caching (nil: for Claude).
	PromptCache *bool
	// VerifyTemperature is the temperature of the startup probe.
	VerifyTemperature *float64
}

// refusedExtra are extra body keys that would contradict what the provider derives from its settings.
var refusedExtra = []string{"thinking", "reasoning_effort", "output_config", "tools", "tool_choice", "response_format"}

// OptionsFromConfig reads the process-wide LLM settings.
func OptionsFromConfig(c *config.StaticConfig) (Options, error) {
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	o := Options{APIKey: str(c.LLMAPIKey), BaseURL: str(c.LLMBaseURL), Model: c.LLMModel, Effort: str(c.LLMReasoningEffort),
		Timeout: c.LLMTimeout, ConnectTimeout: c.LLMConnectTimeout, ServiceTier: str(c.LLMBedrockServiceTier),
		SchemaInPrompt: c.LLMStructuredOutputInPrompt, PromptCache: c.LLMLitellmPromptCache, VerifyTemperature: c.LLMTemperatureVerification}
	switch t := strings.ToLower(o.ServiceTier); t {
	case "auto":
		o.ServiceTier = ""
	case "standard", "standard_only":
		o.ServiceTier = "default"
	case "", "default", "flex", "priority", "reserved":
		o.ServiceTier = t
	default:
		return o, fmt.Errorf("HINDSIGHT_API_LLM_BEDROCK_SERVICE_TIER: invalid service tier '%s'. Must be one of: flex, priority, reserved", o.ServiceTier)
	}
	var err error
	if o.ExtraBody, err = openaicompat.JSONObject(c.LLMExtraBody); err != nil {
		return o, err
	}
	if o.ExtraBody != nil {
		for k := range o.ExtraBody.All() {
			if strings.HasPrefix(k, "aws_") || slices.Contains(refusedExtra, k) {
				return o, fmt.Errorf("HINDSIGHT_API_LLM_EXTRA_BODY cannot set '%s' for provider 'bedrock': use the AWS_* and "+
					"HINDSIGHT_API_LLM_* settings", k)
			}
		}
	}
	o.DefaultHeaders, err = openaicompat.HeaderList(c.LLMDefaultHeaders)
	return o, err
}

// LLM is the Bedrock provider. It implements llm.Interface.
type LLM struct {
	opts  Options
	model model
	// name is the model name traces and errors carry.
	name   string
	url    string
	auth   signer
	client *http.Client

	Recorder llm.Recorder
	// Sleep and Rand replace the backoff sleep and the jitter draw in tests.
	Sleep func(context.Context, time.Duration) error
	Rand  func() float64
}

// New is a provider with o's settings. It reads the AWS configuration of the environment.
func New(o Options) (*LLM, error) {
	o.Timeout = cmp.Or(o.Timeout, defaultTimeout)
	m, err := lookup(o.Model)
	if err != nil {
		return nil, err
	}
	auth, err := newSigner(o.APIKey, m.region)
	if err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if o.ConnectTimeout > 0 {
		d := &net.Dialer{Timeout: seconds(min(o.ConnectTimeout, o.Timeout)), KeepAlive: 30 * time.Second}
		tr.DialContext = d.DialContext
	}
	name := o.Model
	if !strings.HasPrefix(name, "bedrock/") {
		name = "bedrock/" + name
	}
	return &LLM{opts: o, model: m, name: name, url: endpoint(o.BaseURL, auth.region, m.id), auth: auth, client: &http.Client{Transport: tr}}, nil
}

// SupportsAttemptScopedConcurrency is true: permits are held per upstream attempt.
func (l *LLM) SupportsAttemptScopedConcurrency() bool { return true }

// CachesMarkedPrefix reports whether prompts are marked for Bedrock's prompt cache.
func (l *LLM) CachesMarkedPrefix() bool {
	if l.opts.PromptCache != nil {
		return *l.opts.PromptCache
	}
	return strings.Contains(strings.ToLower(l.name), "claude")
}

// Cleanup closes idle connections.
func (l *LLM) Cleanup() error {
	l.client.CloseIdleConnections()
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
