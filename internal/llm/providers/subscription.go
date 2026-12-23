package providers

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/chatgpt"
	"github.com/nkopylov/hindsight-go-port/internal/llm/codex"
	"github.com/nkopylov/hindsight-go-port/internal/llm/none"
	"github.com/nkopylov/hindsight-go-port/internal/llm/nous"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/llm/xaioauth"
)

// subscriptions are the providers that sign in with a subscription through OAuth.
var subscriptions = []string{codex.Provider, chatgpt.Provider, xaioauth.Provider, nous.Provider}

// newSubscription is New for subscriptions. A missing login does not stop the server: its calls fail, so that a chain
// goes on to its next model.
func newSubscription(s *config.StaticConfig, timeout *float64, clk clock.Clock, rec llm.Recorder) (llm.Interface, string, string, error) {
	impl, err := signedIn(s, timeout, clk, rec)
	var missing *llm.UnavailableError
	if errors.As(err, &missing) {
		slog.Warn(fmt.Sprintf("LLM %s/%s is unavailable and will fail every call until it is fixed and the server restarted: %s",
			s.LLMProvider, s.LLMModel, missing))
		return none.Unavailable{Err: missing}, s.LLMProvider, s.LLMModel, nil
	}
	return impl, s.LLMProvider, s.LLMModel, err
}

func signedIn(s *config.StaticConfig, timeout *float64, clk clock.Clock, rec llm.Recorder) (llm.Interface, error) {
	limit := s.LLMTimeout
	if timeout != nil {
		limit = *timeout
	}
	switch s.LLMProvider {
	case codex.Provider:
		o, err := codex.OptionsFromConfig(s)
		if err != nil {
			return nil, err
		}
		o.Timeout = limit
		l, err := codex.New(o, clk)
		if err != nil {
			return nil, err
		}
		l.Recorder = rec
		return l, nil
	case xaioauth.Provider:
		l, err := xaioauth.New(s, limit, clk)
		if err != nil {
			return nil, err
		}
		l.Recorder = rec
		return l, nil
	}
	o, err := openaicompat.OptionsFromConfig(s)
	if err != nil {
		return nil, err
	}
	o.Timeout = limit
	if s.LLMProvider == nous.Provider {
		o.BaseURL = cmp.Or(o.BaseURL, nous.InferenceURL)
		l, err := nous.New(o, clk)
		if err != nil {
			return nil, err
		}
		if rec != nil {
			l.Recorder = rec
		}
		return l, nil
	}
	l, err := chatgpt.New(s, o, clk)
	if err != nil {
		return nil, err
	}
	if rec != nil {
		l.Recorder = rec
	}
	return l, nil
}
