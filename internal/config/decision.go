package config

import (
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/cloudkey"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

// DecisionModel is the decision model of one operation.
type DecisionModel struct {
	Provider, APIKey, Model, BaseURL string
	Timeout                          float64
	MaxConcurrent                    int
	// MaxRequestTokens is the most tokens one request may carry; nil when the endpoint fits requests itself.
	MaxRequestTokens *int
	// MaxQuestions is the most questions one request may carry; nil takes the default.
	MaxQuestions *int
	// Tokenizer is what the tokens are counted with; "" takes the configured encoding.
	Tokenizer string
	Vision    bool
}

type decisionProviderDefaults struct {
	Model                  string
	BaseURL                *string
	Tokenizer              *string
	MaxRequestTokens       *int
	MaxQuestions           *int
	DefaultURLFitsRequests bool
}

func (s *StaticConfig) decisionSetting(op, name string) *string {
	table := map[string]map[string]*string{
		"recall":        {"provider": s.RecallDecisionModelProvider, "api_key": s.RecallDecisionModelAPIKey, "model": s.RecallDecisionModelModel, "base_url": s.RecallDecisionModelBaseURL},
		"reflect":       {"provider": s.ReflectDecisionModelProvider, "api_key": s.ReflectDecisionModelAPIKey, "model": s.ReflectDecisionModelModel, "base_url": s.ReflectDecisionModelBaseURL},
		"consolidation": {"provider": s.ConsolidationDecisionModelProvider, "api_key": s.ConsolidationDecisionModelAPIKey, "model": s.ConsolidationDecisionModelModel, "base_url": s.ConsolidationDecisionModelBaseURL},
		"":              {"provider": &s.DecisionModelProvider, "api_key": s.DecisionModelAPIKey, "model": s.DecisionModelModel, "base_url": s.DecisionModelBaseURL},
	}
	return table[op][name]
}

// DecisionModel is the decision model op ("recall", "reflect", "consolidation") uses, nil without one. An own
// setting of the operation wins; the shared key, model and URL count only for the shared provider.
func (s *StaticConfig) DecisionModel(op string) (*DecisionModel, error) {
	provider := pyLower(orStr(s.decisionSetting(op, "provider"), orStr(&s.DecisionModelProvider, pyDefaultDecisionModelProvider)))
	if !slices.Contains(pyDecisionModelProviders, provider) {
		return nil, cfgErr("Unknown decision model provider for %s: %s. Supported: %s", op, pyRepr(provider), strings.Join(pyDecisionModelProviders, ", "))
	}
	if provider == "none" {
		return nil, nil
	}
	defaults := pyDecisionModelProviderDefaults[provider]
	inherits := provider == pyLower(s.DecisionModelProvider)
	setting := func(name string) string {
		v := s.decisionSetting(op, name)
		if v == nil && inherits {
			v = s.decisionSetting("", name)
		}
		return orStr(v, "")
	}
	d := &DecisionModel{Provider: provider, Timeout: s.DecisionModelTimeout, MaxConcurrent: s.DecisionModelMaxConcurrent,
		MaxQuestions: defaults.MaxQuestions, Vision: s.DecisionModelVision}
	if d.BaseURL = setting("base_url"); d.BaseURL == "" {
		d.BaseURL = orStr(defaults.BaseURL, "")
	}
	switch {
	case s.DecisionModelMaxRequestTokens != nil && *s.DecisionModelMaxRequestTokens != 0:
		d.MaxRequestTokens = s.DecisionModelMaxRequestTokens
	case defaults.DefaultURLFitsRequests && strings.TrimRight(d.BaseURL, "/") == *defaults.BaseURL:
	case defaults.MaxRequestTokens != nil:
		d.MaxRequestTokens = defaults.MaxRequestTokens
	default:
		d.MaxRequestTokens = ptr(pyDefaultDecisionModelMaxRequestTokens)
	}
	if d.Timeout <= 0 {
		return nil, cfgErr("%s must be positive, not %s", envDecisionModelTimeout, pyFloatStr(d.Timeout))
	}
	if d.MaxConcurrent < 1 {
		return nil, cfgErr("%s must be at least 1, not %d", envDecisionModelMaxConcurrent, d.MaxConcurrent)
	}
	if n := d.MaxRequestTokens; n != nil && *n < pyMinDecisionModelMaxRequestTokens {
		return nil, cfgErr("%s must be at least %d, not %d", envDecisionModelMaxRequestTokens, pyMinDecisionModelMaxRequestTokens, *n)
	}
	if s.DecisionModelMaxQuestions != nil {
		d.MaxQuestions = s.DecisionModelMaxQuestions
	}
	if n := d.MaxQuestions; n != nil && *n < 1 {
		return nil, cfgErr("%s must be at least 1, not %d", envDecisionModelMaxQuestions, *n)
	}
	if d.Tokenizer = orStr(s.DecisionModelTokenizer, orStr(defaults.Tokenizer, "")); d.Tokenizer != "" {
		if err := tokenizer.CheckModel(d.Tokenizer); err != nil {
			return nil, cfgErr("%s: %s", envDecisionModelTokenizer, err)
		}
	}
	opEnv := func(setting string) string {
		return "HINDSIGHT_API_" + strings.ToUpper(op) + "_DECISION_MODEL_" + setting
	}
	d.APIKey = setting("api_key")
	if d.APIKey == "" && provider == "gemini" && s.LLMProvider == "gemini" {
		d.APIKey = orStr(s.LLMAPIKey, "")
	}
	if d.APIKey == "" && provider == "hindsight" {
		if d.APIKey = cloudkey.OrSaved(nil); d.APIKey == "" {
			return nil, cfgErr("The hindsight decision model needs a key: run `hindsight-admin cloud login`, or set HINDSIGHT_API_DECISION_MODEL_API_KEY (or %s)", opEnv("API_KEY"))
		}
	}
	required := func(value, name string) error {
		if value != "" {
			return nil
		}
		return cfgErr("HINDSIGHT_API_DECISION_MODEL_%s (or %s) is required when the %s decision model provider is %s", name, opEnv(name), op, pyRepr(provider))
	}
	if err := required(d.APIKey, "API_KEY"); err != nil {
		return nil, err
	}
	if d.Model = setting("model"); d.Model == "" {
		d.Model = defaults.Model
	}
	return d, required(d.BaseURL, "BASE_URL")
}
