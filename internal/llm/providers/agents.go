package providers

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/agentcli"
	"github.com/nkopylov/hindsight-go-port/internal/llm/none"
)

// agents are the providers that use a subscription through its vendor's program.
var agents = []string{"claude-code", "cursor", "antigravity", "github-copilot"}

// newAgent is New for agents. A missing Copilot login does not stop the server: its calls fail, so that a chain goes
// on to its next model.
func newAgent(s *config.StaticConfig, timeout *float64, rec llm.Recorder) (llm.Interface, string, string, error) {
	o := agentcli.Options{APIKey: deref(s.LLMAPIKey), BaseURL: deref(s.LLMBaseURL), Model: s.LLMModel, ReasoningEffort: s.LLMReasoningEffort,
		Timeout: s.LLMTimeout, Settings: deref(s.LLMClaudeCodeSettings)}
	if timeout != nil {
		o.Timeout = *timeout
	}
	impl, err := agentcli.New(s.LLMProvider, o, rec)
	var missing *llm.UnavailableError
	if errors.As(err, &missing) {
		slog.Warn(fmt.Sprintf("LLM %s/%s is unavailable and will fail every call until it is fixed and the server restarted: %s",
			s.LLMProvider, s.LLMModel, missing))
		return none.Unavailable{Err: missing}, s.LLMProvider, s.LLMModel, nil
	}
	if err != nil {
		return nil, "", "", err
	}
	return impl, s.LLMProvider, s.LLMModel, nil
}
