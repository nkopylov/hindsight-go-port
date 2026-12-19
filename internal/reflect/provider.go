package reflect

import (
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
)

// NewLLM is the reflect model: the configured provider with the reflect call defaults and timeout,
// the permits and rec (nil: untraced). Provider "none" gives nil.
func NewLLM(c *config.Config, clk clock.Clock, rec llm.Recorder) (*llm.Provider, error) {
	s := &c.Static
	oc := providers.ForOperation(c, providers.Reflect)
	if oc.Static.LLMProvider == "none" {
		return nil, nil
	}
	permits, err := llm.SharedPermits(s)
	if err != nil {
		return nil, err
	}
	defaults := llm.ResolveOperationDefaults(s).Reflect
	impl, name, model, err := providers.New(oc, defaults.Timeout, clk, rec)
	if err != nil {
		return nil, err
	}
	return &llm.Provider{Name: name, Model: model, Impl: impl, Defaults: defaults, StrictSchema: s.LLMStrictSchema,
		Permits: permits, Recorder: rec}, nil
}
