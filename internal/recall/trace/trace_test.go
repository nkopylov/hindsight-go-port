package trace_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/recall/trace"
)

func TestPhasesLogLines(t *testing.T) {
	tr := trace.New(false, trace.Query{})
	tr.AddPhase("backend_acquisition", 2*time.Millisecond)
	tr.AddPhase("generate_query_embedding", 40*time.Millisecond)
	tr.AddPhase("rrf_merge", 2*time.Millisecond, "candidates_merged", 3)
	tr.AddPhase("retrieval_semantic", 30*time.Millisecond, "diagnostic", true)
	tr.AddPhase("connection_wait", 5*time.Millisecond, "diagnostic", true)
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
	tr := trace.New(false, trace.Query{})
	tr.AddPhase("a", 2500*time.Microsecond)
	tr.AddPhase("b", 500*time.Microsecond)
	got := tr.LogLines(3500 * time.Microsecond)
	want := []string{"  [phases] a=2ms, b=0ms | accounted=3ms of 4ms"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestPhasesEmptyAndDiagnosticOnly(t *testing.T) {
	if got := trace.New(false, trace.Query{}).LogLines(time.Second); len(got) != 0 {
		t.Fatalf("no phases: got %q", got)
	}
	tr := trace.New(false, trace.Query{})
	tr.AddPhase("semaphore_wait", time.Millisecond, "diagnostic", true)
	if got := tr.LogLines(time.Second); len(got) != 0 {
		t.Fatalf("diagnostic only: got %q", got)
	}
}

func TestRecallLogLines(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 12, 345678000, time.UTC)
	id := trace.RecallID("bänk-abcdefgh", now, "0123456789abcdef")
	if want := "bänk-abc-12345-012345"; id != want {
		t.Fatalf("id %q want %q", id, want)
	}
	q := trace.QueryLine(id, "Ⅰ"+strings.Repeat("q", 60), 100, 4096, nil, "any")
	if want := "[RECALL " + id + "] query_length=61 (budget=100, max_tokens=4096)"; q != want {
		t.Fatalf("query %q\nwant %q", q, want)
	}
	q = trace.QueryLine("x", "hi", 50, 10, []string{"a", "it's"}, "all_strict")
	if want := `[RECALL x] query_length=2 (budget=50, max_tokens=10, tags=['a', "it's"], tags_match=all_strict)`; q != want {
		t.Fatalf("query %q\nwant %q", q, want)
	}
	// The query is the user's words: INFO lines carry its length, the DEBUG line the preview (#7428).
	if s, want := trace.StartLine("x", "Ⅰ divorce", []string{"a"}, "any"), "[RECALL x] Starting recall, query_length=9, tags=['a'] (any)"; s != want {
		t.Fatalf("start %q\nwant %q", s, want)
	}
	if d, want := trace.QueryPreviewLine("x", "it's "+strings.Repeat("q", 60)), "[RECALL x] query preview: \"it's "+strings.Repeat("q", 45)+"\""; d != want {
		t.Fatalf("preview %q\nwant %q", d, want)
	}
	c := trace.CompleteLine("x", trace.Summary{Facts: 3, FactTokens: 40, Chunks: 1, ChunkTokens: 7,
		FactTypes: []string{"world", "observation", "world"}, Total: 1234567 * time.Microsecond,
		SemaphoreWait: 20 * time.Millisecond})
	if want := "[RECALL x] Complete: 3 facts (40 tok), 1 chunks (7 tok), 0 entities (0 tok) | observation=1, world=2 | 1.235s | waits: sem=0.020s"; c != want {
		t.Fatalf("complete %q\nwant %q", c, want)
	}
	if c := trace.CompleteLine("x", trace.Summary{}); c != "[RECALL x] Complete: 0 facts (0 tok), 0 chunks (0 tok), 0 entities (0 tok) |  | 0.000s" {
		t.Fatalf("empty complete %q", c)
	}
}

func TestPhasesKeptInOrder(t *testing.T) {
	tr := trace.New(true, trace.Query{})
	tr.AddPhase("x", time.Millisecond)
	tr.AddPhase("y", 3*time.Millisecond, "diagnostic", true)
	ph := tr.Phases()
	if len(ph) != 2 || ph[0].Name != "x" || ph[1].Name != "y" || !ph[1].Diagnostic() || ph[0].Diagnostic() {
		t.Fatalf("phases %+v", ph)
	}
	if !tr.Enabled() {
		t.Fatal("trace=true tracer not enabled")
	}
}
