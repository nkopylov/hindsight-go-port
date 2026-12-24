// Package providers builds the LLM implementation the process-wide settings name.
package providers

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/anthropic"
	"github.com/nkopylov/hindsight-go-port/internal/llm/bedrock"
	"github.com/nkopylov/hindsight-go-port/internal/llm/gemini"
	"github.com/nkopylov/hindsight-go-port/internal/llm/mock"
	"github.com/nkopylov/hindsight-go-port/internal/llm/none"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
)

// Supported are the LLM provider names New builds.
func Supported() []string {
	all := append(slices.Clone(openaicompat.Providers), "anthropic", bedrock.Provider, gemini.Provider, gemini.VertexProvider, "mock", none.Provider)
	return append(append(all, subscriptions...), agents...)
}

// notPorted are the providers Hindsight has and this port does not (DV-49); its custom
// "package.module:ClassName" ones are told by their colon.
var notPorted = []string{"llamacpp", "litellm", "litellmrouter"}

func checkProvider(name string) error {
	works := Supported()
	if slices.Contains(works, name) {
		return nil
	}
	if strings.Contains(name, ":") || slices.Contains(notPorted, strings.ToLower(name)) {
		return &config.UnsupportedError{Msg: fmt.Sprintf("LLM provider '%s' is not available in this port. Use one of: %s",
			name, strings.Join(works, ", "))}
	}
	return &config.Error{Msg: fmt.Sprintf("Invalid LLM provider: %s. Must be one of: %s", name, strings.Join(works, ", "))}
}

// New is the configured implementation with its provider and model names: timeout (seconds, nil:
// the global one) caps an attempt, clk reads rate-limit resets and rec traces the calls (nil:
// untraced).
func New(c *config.Config, timeout *float64, clk clock.Clock, rec llm.Recorder) (impl llm.Interface, name, model string, err error) {
	s := &c.Static
	if err := checkProvider(s.LLMProvider); err != nil {
		return nil, "", "", err
	}
	if slices.Contains(subscriptions, s.LLMProvider) {
		return newSubscription(s, timeout, clk, rec)
	}
	if slices.Contains(agents, s.LLMProvider) {
		return newAgent(s, timeout, rec)
	}
	switch s.LLMProvider {
	case "mock":
		m := mock.New("mock", s.LLMModel)
		if rec != nil {
			m.Recorder = rec
		}
		return m, "mock", s.LLMModel, nil
	case none.Provider:
		return none.LLM{}, s.LLMProvider, s.LLMModel, nil
	case "anthropic":
		o, err := anthropic.OptionsFromConfig(s)
		if err != nil {
			return nil, "", "", err
		}
		if timeout != nil {
			o.Timeout = *timeout
		}
		l := anthropic.New(o)
		if rec != nil {
			l.Recorder = rec
		}
		return l, s.LLMProvider, s.LLMModel, nil
	case bedrock.Provider:
		o, err := bedrock.OptionsFromConfig(s)
		if err != nil {
			return nil, "", "", err
		}
		if timeout != nil {
			o.Timeout = *timeout
		}
		l, err := bedrock.New(o)
		if err != nil {
			return nil, "", "", err
		}
		if rec != nil {
			l.Recorder = rec
		}
		return l, s.LLMProvider, s.LLMModel, nil
	case gemini.Provider, gemini.VertexProvider:
		o, err := gemini.OptionsFromConfig(c)
		if err != nil {
			return nil, "", "", err
		}
		if timeout != nil {
			o.Timeout = *timeout
		}
		l, err := gemini.New(o)
		if err != nil {
			return nil, "", "", err
		}
		if rec != nil {
			l.Recorder = rec
		}
		return l, s.LLMProvider, l.Model(), nil
	}
	o, err := openaicompat.OptionsFromConfig(s)
	if err != nil {
		return nil, "", "", err
	}
	if timeout != nil {
		o.Timeout = *timeout
	}
	l, err := openaicompat.New(o)
	if err != nil {
		return nil, "", "", err
	}
	if rec != nil {
		l.Recorder = rec
	}
	l.Clock = clk
	return l, o.Provider, o.Model, nil
}

// Operations whose LLM settings ForOperation resolves.
const (
	Retain             = "retain"
	Reflect            = "reflect"
	Consolidation      = "consolidation"
	MentalModelRefresh = "mental_model_refresh"
)

type opSettings struct {
	provider, apiKey, model, baseURL, effort, affinity *string
	extraBody                                          config.JSON
}

func settings(s *config.StaticConfig, op string) opSettings {
	switch op {
	case Retain:
		return opSettings{s.RetainLLMProvider, s.RetainLLMAPIKey, s.RetainLLMModel, s.RetainLLMBaseURL,
			s.RetainLLMReasoningEffort, s.RetainLLMCacheAffinity, s.RetainLLMExtraBody}
	case Reflect:
		return opSettings{s.ReflectLLMProvider, s.ReflectLLMAPIKey, s.ReflectLLMModel, s.ReflectLLMBaseURL,
			s.ReflectLLMReasoningEffort, s.ReflectLLMCacheAffinity, s.ReflectLLMExtraBody}
	case Consolidation:
		return opSettings{s.ConsolidationLLMProvider, s.ConsolidationLLMAPIKey, s.ConsolidationLLMModel,
			s.ConsolidationLLMBaseURL, s.ConsolidationLLMReasoningEffort, s.ConsolidationLLMCacheAffinity,
			s.ConsolidationLLMExtraBody}
	case MentalModelRefresh:
		return opSettings{s.MentalModelRefreshLLMProvider, s.MentalModelRefreshLLMAPIKey, s.MentalModelRefreshLLMModel,
			s.MentalModelRefreshLLMBaseURL, s.MentalModelRefreshLLMReasoningEffort, s.MentalModelRefreshLLMCacheAffinity,
			s.MentalModelRefreshLLMExtraBody}
	}
	panic("providers: unknown operation " + op)
}

// ForOperation is c with the global LLM settings replaced by op's: each of provider, key, model, base URL,
// reasoning effort, cache affinity and extra body is op's own when set and non-empty, else the global one.
// The mental model refresh falls back to the reflect settings, and drops reflect's base URL when it names a
// provider of its own. The settings are static: a bank cannot change them.
func ForOperation(c *config.Config, op string) *config.Config {
	base := c
	if op == MentalModelRefresh {
		base = ForOperation(c, Reflect)
	}
	oc := *base
	b, st := &base.Static, &oc.Static
	o := settings(&c.Static, op)
	st.LLMProvider = deref(or(o.provider, &b.LLMProvider))
	st.LLMModel = deref(or(o.model, &b.LLMModel))
	st.LLMAPIKey = or(o.apiKey, b.LLMAPIKey)
	st.LLMBaseURL = or(o.baseURL, b.LLMBaseURL)
	if op == MentalModelRefresh && o.baseURL == nil && or(o.provider, nil) != nil {
		st.LLMBaseURL = nil
	}
	st.LLMReasoningEffort = or(o.effort, b.LLMReasoningEffort)
	st.LLMCacheAffinity = or(o.affinity, b.LLMCacheAffinity)
	if jsonTruthy(o.extraBody) {
		st.LLMExtraBody = o.extraBody
	}
	return &oc
}

func ownVision(s *config.StaticConfig) bool {
	return or(s.VLMProvider, nil) != nil || or(s.VLMModel, nil) != nil || or(s.VLMAPIKey, nil) != nil || or(s.VLMBaseURL, nil) != nil
}

// vision is the model of HINDSIGHT_API_VLM_*: what is unset is retain's, except the base URL of a
// provider named here.
func vision(c *config.Config) member {
	m := primary(c, Retain)
	s, st := &c.Static, &m.cfg.Static
	st.LLMProvider = deref(or(s.VLMProvider, &st.LLMProvider))
	st.LLMAPIKey = or(s.VLMAPIKey, st.LLMAPIKey)
	st.LLMModel = deref(or(s.VLMModel, &st.LLMModel))
	if or(s.VLMProvider, nil) != nil {
		st.LLMBaseURL = nil
	}
	st.LLMBaseURL = or(s.VLMBaseURL, st.LLMBaseURL)
	st.LLMReasoningEffort = or(s.VLMReasoningEffort, st.LLMReasoningEffort)
	st.LLMCacheAffinity = or(s.VLMCacheAffinity, st.LLMCacheAffinity)
	if jsonTruthy(s.VLMExtraBody) {
		st.LLMExtraBody = s.VLMExtraBody
	}
	d := &m.defaults
	d.Timeout = first(s.VLMTimeout, d.Timeout)
	d.MaxRetries = first(s.VLMMaxRetries, d.MaxRetries)
	d.InitialBackoff = first(s.VLMInitialBackoff, d.InitialBackoff)
	d.MaxBackoff = first(s.VLMMaxBackoff, d.MaxBackoff)
	return m
}

func first[T any](v, fallback *T) *T {
	if v != nil {
		return v
	}
	return fallback
}

// Vision is the model that reads retained attachments: its own when HINDSIGHT_API_VLM_* names one,
// without the fallbacks of retain's chain, else retain itself.
func Vision(c *config.Config, retain *llm.Provider, clk clock.Clock, rec llm.Recorder) (*llm.Provider, error) {
	if !ownVision(&c.Static) {
		return retain, nil
	}
	permits, err := llm.SharedPermits(&c.Static)
	if err != nil {
		return nil, err
	}
	m := vision(c)
	m.env = "HINDSIGHT_API_VLM_"
	p, err := m.provider(permits, clk, rec)
	if err == nil {
		p.Router = router(c, permits, clk, rec)
	}
	return p, err
}

func or(v, fallback *string) *string {
	if v != nil && *v != "" {
		return v
	}
	return fallback
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func jsonTruthy(raw config.JSON) bool {
	switch string(bytes.TrimSpace(raw)) {
	case "", "null", "{}", "[]", "false", "0", `""`:
		return false
	}
	return true
}

// RefreshOverride reports whether any HINDSIGHT_API_MENTAL_MODEL_REFRESH_LLM_* variable is set: only then does the
// refresh get an LLM of its own instead of reflect's.
func RefreshOverride(s *config.StaticConfig) bool {
	return s.MentalModelRefreshLLMProvider != nil || s.MentalModelRefreshLLMAPIKey != nil || s.MentalModelRefreshLLMModel != nil ||
		s.MentalModelRefreshLLMBaseURL != nil || s.MentalModelRefreshLLMMaxConcurrent != nil || s.MentalModelRefreshLLMMaxRetries != nil ||
		s.MentalModelRefreshLLMInitialBackoff != nil || s.MentalModelRefreshLLMMaxBackoff != nil || s.MentalModelRefreshLLMTimeout != nil ||
		s.MentalModelRefreshLLMReasoningEffort != nil || s.MentalModelRefreshLLMCacheAffinity != nil ||
		len(s.MentalModelRefreshLLMMembers) > 0 || s.MentalModelRefreshLLMStrategy != nil ||
		!slices.Contains([]string{"", "null", "{}", "[]"}, string(bytes.TrimSpace(s.MentalModelRefreshLLMExtraBody)))
}
