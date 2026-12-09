package openaicompat

import (
	"context"
	"slices"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

func recordStages(ctx context.Context) (context.Context, *[]string) {
	h := stage.NewHolder("executor.batch_retain")
	var seen []string
	h.SetOnProgress(func() { seen = append(seen, h.Stage()) })
	return stage.Bind(ctx, h), &seen
}

// Each attempt is stamped once its permits are held; one that fails with them held leaves
// ".backoff" on the stage; without attempt permits a failure stamps nothing more.
func TestAttemptStages(t *testing.T) {
	l, _, _, _ := newScripted(t, reply{status: 500, body: errJSON("boom")}, reply{content: text("ok"), finish: "stop"})
	ctx, seen := recordStages(context.Background())
	p := params(nil)
	p.AttemptPermits = func(context.Context) (func(), error) { return func() {}, nil }
	if _, err := l.Call(ctx, p); err != nil {
		t.Fatal(err)
	}
	want := []string{"llm.openrouter.memory.attempt=1/4", "llm.openrouter.memory.attempt=1/4.backoff",
		"llm.openrouter.memory.attempt=2/4"}
	if !slices.Equal(*seen, want) {
		t.Fatalf("%q", *seen)
	}

	l, _, _, _ = newScripted(t, reply{status: 500, body: errJSON("boom")}, reply{content: text("ok"), finish: "stop"})
	ctx, seen = recordStages(context.Background())
	if _, err := l.Call(ctx, params(nil)); err != nil {
		t.Fatal(err)
	}
	if want := []string{"llm.openrouter.memory.attempt=1/4", "llm.openrouter.memory.attempt=2/4"}; !slices.Equal(*seen, want) {
		t.Fatalf("%q", *seen)
	}
}

// A call cancelled while its request is in flight leaves the attempt's stage marked ".backoff",
// the stage a wall-clock ceiling reports.
func TestCancelledAttemptStage(t *testing.T) {
	l, _, _, _ := newScripted(t, reply{fail: "timeout"})
	l.opts.Timeout = 0
	ctx, seen := recordStages(context.Background())
	ctx, cancel := context.WithCancel(ctx)
	p := params(nil)
	p.AttemptPermits = func(context.Context) (func(), error) { cancel(); return func() {}, nil }
	if _, err := l.Call(ctx, p); err == nil {
		t.Fatal("a cancelled call succeeded")
	}
	want := []string{"llm.openrouter.memory.attempt=1/4", "llm.openrouter.memory.attempt=1/4.backoff"}
	if !slices.Equal(*seen, want) {
		t.Fatalf("%q", *seen)
	}
}

// The provider wrapper marks the call queued until the attempt-scoped implementation stamps it.
func TestProviderQueuedStage(t *testing.T) {
	l, _, _, _ := newScripted(t, reply{content: text(`{"a": 1}`), finish: "stop"})
	ctx, seen := recordStages(context.Background())
	pr := &llm.Provider{Name: "openrouter", Impl: l}
	if _, err := pr.Call(ctx, llm.Request{Messages: []llm.Message{{Role: "user", Content: "hi json"}},
		ResponseFormat: fmtOnly{}, Scope: "retain_extract_facts", SkipValidation: true}); err != nil {
		t.Fatal(err)
	}
	want := []string{"llm.openrouter.retain_extract_facts+structured.queued", "llm.openrouter.retain_extract_facts.attempt=1/11"}
	if !slices.Equal(*seen, want) {
		t.Fatalf("%q", *seen)
	}
}
