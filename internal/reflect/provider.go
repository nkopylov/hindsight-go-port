package reflect

import (
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
)

// NewLLM is the reflect model. Provider "none" gives nil.
func NewLLM(c *config.Config, clk clock.Clock, rec llm.Recorder) (*llm.Provider, error) {
	if providers.ForOperation(c, providers.Reflect).Static.LLMProvider == "none" {
		return nil, nil
	}
	return providers.LLM(c, providers.Reflect, clk, rec)
}
