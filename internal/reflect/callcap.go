package reflect

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// LLMCallLimitError is a run capped at MaxLLMCalls that needed one call more.
type LLMCallLimitError struct{ Limit int }

func (e *LLMCallLimitError) Error() string {
	return fmt.Sprintf("Reflect reached its cap of %d LLM call(s).", e.Limit)
}
func (e *LLMCallLimitError) PyClass() string { return "ReflectLLMCallLimitError" }

// caller is the part of *llm.Provider a run calls.
type caller interface {
	Call(context.Context, llm.Request) (llm.Result, error)
	CallWithTools(context.Context, llm.ToolCallParams) (*llm.ToolCallResult, error)
}

// callCap refuses any call past limit. A call counts when it is made, so a failed one spends its
// place; the provider's own retries run inside one call.
type callCap struct {
	llm   caller
	limit int
	calls atomic.Int64
}

// spent reports whether the run is out of calls; a nil cap never is.
func (c *callCap) spent() bool { return c != nil && c.calls.Load() >= int64(c.limit) }

func (c *callCap) spend() error {
	if c.calls.Add(1) > int64(c.limit) {
		return &LLMCallLimitError{Limit: c.limit}
	}
	return nil
}

func (c *callCap) Call(ctx context.Context, r llm.Request) (llm.Result, error) {
	if err := c.spend(); err != nil {
		return llm.Result{}, err
	}
	return c.llm.Call(ctx, r)
}

func (c *callCap) CallWithTools(ctx context.Context, p llm.ToolCallParams) (*llm.ToolCallResult, error) {
	if err := c.spend(); err != nil {
		return nil, err
	}
	return c.llm.CallWithTools(ctx, p)
}
