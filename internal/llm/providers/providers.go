// Package providers builds the LLM implementation the process-wide settings name.
package providers

import (
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/anthropic"
	"github.com/nkopylov/hindsight-go-port/internal/llm/gemini"
	"github.com/nkopylov/hindsight-go-port/internal/llm/mock"
	"github.com/nkopylov/hindsight-go-port/internal/llm/none"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
)

// New is the configured implementation with its provider and model names: timeout (seconds, nil:
// the global one) caps an attempt, clk reads rate-limit resets and rec traces the calls (nil:
// untraced).
func New(c *config.Config, timeout *float64, clk clock.Clock, rec llm.Recorder) (impl llm.Interface, name, model string, err error) {
	s := &c.Static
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
	case gemini.Provider:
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
		return l, s.LLMProvider, s.LLMModel, nil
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
