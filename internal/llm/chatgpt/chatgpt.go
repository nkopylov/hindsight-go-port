package chatgpt

import (
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
)

// Provider is the configured provider name this implementation serves.
const Provider = "chatgpt"

// New is the provider with the login of c; without a login the error is an *llm.UnavailableError.
func New(c *config.StaticConfig, o openaicompat.Options, clk clock.Clock) (*openaicompat.LLM, error) {
	home, err := Home(c)
	if err != nil {
		return nil, err
	}
	auth, err := Shared(home, clk)
	if err != nil {
		return nil, &llm.UnavailableError{Msg: "chatgpt provider unavailable: " + err.Error()}
	}
	l, err := openaicompat.NewChatGPT(o, auth)
	if err != nil {
		return nil, err
	}
	l.Clock = clk
	return l, nil
}
