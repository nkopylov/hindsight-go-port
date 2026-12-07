package trace_test

import (
	"slices"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/recall/trace"
)

func TestPhasesLogLines(t *testing.T) {
	tr := trace.New(false)
	tr.AddPhase("backend_acquisition", 2*time.Millisecond, nil)
	tr.AddPhase("generate_query_embedding", 40*time.Millisecond, nil)
	tr.AddPhase("rrf_merge", 2*time.Millisecond, map[string]any{"candidates_merged": 3})
	tr.AddPhase("retrieval_semantic", 30*time.Millisecond, map[string]any{"diagnostic": true})
	tr.AddPhase("connection_wait", 5*time.Millisecond, map[string]any{"diagnostic": true})
	got := tr.LogLines(100 * time.Millisecond)
	want := []string{
		"  [phases] generate_query_embedding=40ms, backend_acquisition=2ms, rrf_merge=2ms | accounted=44ms of 100ms",
		"  [phases:subsets] retrieval_semantic=30ms, connection_wait=5ms",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestPhasesRoundHalfEven(t *testing.T) {
	tr := trace.New(false)
	tr.AddPhase("a", 2500*time.Microsecond, nil)
	tr.AddPhase("b", 500*time.Microsecond, nil)
	got := tr.LogLines(3500 * time.Microsecond)
	want := []string{"  [phases] a=2ms, b=0ms | accounted=3ms of 4ms"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestPhasesEmptyAndDiagnosticOnly(t *testing.T) {
	if got := trace.New(false).LogLines(time.Second); len(got) != 0 {
		t.Fatalf("no phases: got %q", got)
	}
	tr := trace.New(false)
	tr.AddPhase("semaphore_wait", time.Millisecond, map[string]any{"diagnostic": true})
	if got := tr.LogLines(time.Second); len(got) != 0 {
		t.Fatalf("diagnostic only: got %q", got)
	}
}

func TestPhasesKeptInOrder(t *testing.T) {
	tr := trace.New(true)
	tr.AddPhase("x", time.Millisecond, nil)
	tr.AddPhase("y", 3*time.Millisecond, map[string]any{"diagnostic": true})
	ph := tr.Phases()
	if len(ph) != 2 || ph[0].Name != "x" || ph[1].Name != "y" || !ph[1].Diagnostic() || ph[0].Diagnostic() {
		t.Fatalf("phases %+v", ph)
	}
	if !tr.Enabled() {
		t.Fatal("trace=true tracer not enabled")
	}
}
