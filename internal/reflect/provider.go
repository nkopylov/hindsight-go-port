package reflect

import (
	"errors"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
)

// NewLLM is the reflect model: the configured provider with the reflect call defaults and timeout,
// the permits and rec (nil: untraced). Provider "none" gives nil.
func NewLLM(c *config.Config, clk clock.Clock, rec llm.Recorder) (*llm.Provider, error) {
	s := &c.Static
	if s.LLMProvider == "none" {
		return nil, nil
	}
	if s.ReflectLLMProvider != nil || s.ReflectLLMModel != nil || s.ReflectLLMBaseURL != nil || s.ReflectLLMAPIKey != nil {
		return nil, errors.New("a separate reflect LLM (HINDSIGHT_API_REFLECT_LLM_PROVIDER/MODEL/BASE_URL/API_KEY) is not wired")
	}
	permits, err := llm.SharedPermits(s)
	if err != nil {
		return nil, err
	}
	defaults := llm.ResolveOperationDefaults(s).Reflect
	impl, name, model, err := providers.New(c, defaults.Timeout, clk, rec)
	if err != nil {
		return nil, err
	}
	return &llm.Provider{Name: name, Model: model, Impl: impl, Defaults: defaults, StrictSchema: s.LLMStrictSchema,
		Permits: permits, Recorder: rec}, nil
}
