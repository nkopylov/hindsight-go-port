package reflect

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// hangAfterFirst answers the first tool turn from its script and blocks every later one until
// the context ends.
type hangAfterFirst struct{ *scripted }

func (h hangAfterFirst) CallWithTools(ctx context.Context, p llm.ToolCallParams) (*llm.ToolCallResult, error) {
	h.mu.Lock()
	n := len(h.seen)
	h.mu.Unlock()
	if n >= 1 {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return h.scripted.CallWithTools(ctx, p)
}

// test_wall_timeout_logs_the_trace_so_far
func TestWallTimeoutLogsTheTraceSoFar(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(prev)

	s := &scripted{turns: []turn{{calls: []llm.ToolCall{recallCall("1")}}}}
	p := newParams(s, &fakeTools{})
	p.LLM = &llm.Provider{Name: "openrouter", Model: "openai/gpt-6-luna", Impl: hangAfterFirst{s}}
	p.ReflectID = "rid"
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := Run(ctx, p); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
	var line string
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, "[REFLECT rid] interrupted") {
			line = l
		}
	}
	if !strings.Contains(line, "iterations=1 |") || !strings.Contains(line, "tools=[recall(") {
		t.Fatalf("interrupted line = %q", line)
	}
}

// test_is_context_overflow_error_ollama, test_is_context_overflow_error_llama_cpp
func TestIsContextOverflowErrorOllamaAndLlamaCpp(t *testing.T) {
	for _, msg := range []string{
		`HTTP 400 from http://127.0.0.1:11434/api/chat: {"error":"the prompt is longer than the context ` +
			`length currently available to the model; shorten the prompt"}`,
		"the request exceeds the available context size, try increasing it",
	} {
		if !isContextOverflowError(errors.New(msg)) {
			t.Errorf("not an overflow: %q", msg)
		}
	}
}
