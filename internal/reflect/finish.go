package reflect

import (
	"context"
	"errors"
	"log/slog"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	reflectp "github.com/nkopylov/hindsight-go-port/internal/prompts/reflect"
)

// errAnswerStepPending is returned where the answer step (closing done, standalone synthesis)
// takes over from the loop until that step is ported.
var errAnswerStepPending = errors.New("reflect: the answer step is not ported yet")

// askForDone asks for the answer as a done call on the conversation it was gathered in, with
// done's id fields limited to the handles given out. Nil when the last message is not a tool
// result or the call fails.
func (a *agent) askForDone(ctx context.Context, feedback []llm.Message) (*llm.ToolCallResult, error) {
	if len(a.messages) == 0 || a.messages[len(a.messages)-1].Role != "tool" {
		return nil, nil
	}
	limited, err := reflectp.WithCitedHandles(a.tools, a.presenter.Aliases)
	if err != nil {
		return nil, err
	}
	limitedTools, err := llmTools(limited)
	if err != nil {
		return nil, err
	}
	msgs := make([]llm.Message, 0, len(a.messages)+1+len(feedback))
	msgs = append(msgs, a.messages...)
	msgs = append(msgs, llm.Message{Role: "user",
		Content: reflectp.DoneRequestPrompt(a.p.Query, a.p.MaxTokens, a.p.OutputLanguage, a.p.AnswerAsDocument)})
	msgs = append(msgs, feedback...)
	strict := a.p.StrictToolTurns
	start := clock.MonoNow()
	res, err := a.p.LLM.CallWithTools(ctx, llm.ToolCallParams{
		Messages: msgs, Tools: limitedTools, DeclaredTools: a.llmTools, Scope: "reflect",
		ToolChoice:  llm.ToolChoice{Mode: llm.ToolChoiceNamed, FunctionName: "done"},
		Temperature: a.p.Temperature, StrictSchema: &strict, MaxCompletionTokens: a.p.MaxCompletionTokens,
	})
	if err != nil {
		if cancelled(ctx, err) {
			return nil, err
		}
		a.logf(slog.LevelWarn, "closing done call failed, using the standalone prompt: %s", err.Error())
		return nil, nil
	}
	a.addUsage(res)
	a.recordLLM("closing_done", clock.Since(start), res.InputTokens, res.OutputTokens)
	return res, nil
}

// finish produces the answer of a loop that stopped retrieving.
func (a *agent) finish(ctx context.Context, iterations int) (*Result, error) {
	a.exit = exitFinish
	reply, err := a.askForDone(ctx, nil)
	if err != nil {
		return nil, err
	}
	a.closing = reply
	return a.partialResult(iterations), errAnswerStepPending
}

// forcedFinalSynthesis answers without tools from the gathered tool results.
func (a *agent) forcedFinalSynthesis(_ context.Context, iterations int) (*Result, error) {
	a.exit = exitSynthesis
	return a.partialResult(iterations), errAnswerStepPending
}

func (a *agent) partialResult(iterations int) *Result {
	return &Result{Iterations: iterations, ToolsCalled: a.totalToolsCalled, ToolTrace: a.toolTrace,
		LLMTrace: a.llmTrace, Usage: a.usage, DirectivesApplied: a.directivesApplied}
}
