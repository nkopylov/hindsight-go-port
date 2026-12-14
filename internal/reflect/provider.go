package reflect

import (
	"errors"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/mock"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
)

// NewLLM is the reflect model: the configured provider with the reflect call defaults and timeout,
// the permits and rec (nil: untraced). Provider "none" gives nil.
func NewLLM(s *config.StaticConfig, clk clock.Clock, rec llm.Recorder) (*llm.Provider, error) {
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
	p := &llm.Provider{Defaults: defaults, StrictSchema: s.LLMStrictSchema, Permits: permits, Recorder: rec}
	if s.LLMProvider == "mock" {
		m := mock.New("mock", s.LLMModel)
		if rec != nil {
			m.Recorder = rec
		}
		p.Name, p.Model, p.Impl = "mock", s.LLMModel, m
		return p, nil
	}
	o, err := openaicompat.OptionsFromConfig(s)
	if err != nil {
		return nil, err
	}
	if defaults.Timeout != nil {
		o.Timeout = *defaults.Timeout
	}
	l, err := openaicompat.New(o)
	if err != nil {
		return nil, err
	}
	if rec != nil {
		l.Recorder = rec
	}
	l.Clock = clk
	p.Name, p.Model, p.Impl = o.Provider, o.Model, l
	return p, nil
}
