package reflect

import (
	"context"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/otlprecv"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
)

// test_reflect_tracing.py: every tool run has a span under the reflect.
func TestToolSpans(t *testing.T) {
	finish := otlprecv.On(t, nil)
	s := &scripted{turns: []turn{{calls: []llm.ToolCall{obsCall("a")}}, {calls: []llm.ToolCall{recallCall("b")}},
		{calls: []llm.ToolCall{ready("c", true)}}, {calls: []llm.ToolCall{done("d")}}}}
	ctx, root := tracing.StartOperation(context.Background(), "reflect", "b")
	if _, err := Run(ctx, newParams(s, &fakeTools{})); err != nil {
		t.Fatal(err)
	}
	root.End()
	got := map[string]otlprecv.Span{}
	for _, sp := range finish() {
		got[sp.Name] = sp
	}
	parent := got["hindsight.reflect"]
	for name, id := range map[string]string{"search_observations": "a", "recall": "b"} {
		sp := got["hindsight.reflect_tool_exec."+name]
		if sp.ParentID != parent.SpanID || sp.StatusCode != 1 || sp.Attrs["hindsight.tool.name"] != name || sp.Attrs["hindsight.tool.id"] != id ||
			sp.Attrs["hindsight.tool.arguments"] == nil || sp.Attrs["hindsight.tool.duration_ms"] == nil {
			t.Errorf("%s: %+v", name, sp)
		}
	}
}
