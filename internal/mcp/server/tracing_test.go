package server

import (
	"context"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/otlprecv"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
)

// A request has one server span, and a tool runs inside it, also on a session whose context is the initialize call's.
func TestRequestSpans(t *testing.T) {
	finish := otlprecv.On(t, nil)
	var inTool []string
	h := testHandler(&echoBackend{}, func(o *Options) {
		run := o.Tools
		o.Tools = func(ctx context.Context, c *Call) (*Result, error) {
			inTool = append(inTool, tracing.TraceID(ctx))
			return run(ctx, c)
		}
	})
	c := newClient(t, h, "/mcp/bank-a/")
	c.call("recall", `{"query":"q"}`)
	c.call("nothing", `{}`)
	c.rpc("ping", "")
	c.rpc("no/such/method", "")

	got := map[string]otlprecv.Span{}
	for _, s := range finish() {
		if s.Kind != 2 || s.Scope != "fastmcp" || s.Attrs["fastmcp.span.seam"] != true {
			t.Errorf("%+v", s)
		}
		got[s.Name] = s
	}
	if len(got) != 5 || len(inTool) != 1 {
		t.Fatalf("spans %v, tool runs %v", got, inTool)
	}
	s := got["tools/call recall"]
	if s.TraceID != inTool[0] || s.StatusCode != 0 || s.Attrs["fastmcp.component.key"] != "tool:recall@" || s.Attrs["jsonrpc.request.id"] != "7" ||
		s.Attrs["mcp.protocol.version"] != "2025-06-18" || s.Attrs["mcp.session.id"] == nil {
		t.Errorf("recall: %+v", s)
	}
	if s := got["tools/call nothing"]; s.StatusCode != 2 || s.StatusMessage != "Unknown tool: 'nothing'" || s.Attrs["error.type"] != "NotFoundError" ||
		len(s.Events) != 1 || s.Attrs["fastmcp.component.key"] != "nothing" {
		t.Errorf("nothing: %+v", s)
	}
	if s := got["no/such/method"]; s.StatusCode != 2 || s.Attrs["error.type"] != "-32601" {
		t.Errorf("no/such/method: %+v", s)
	}
}
