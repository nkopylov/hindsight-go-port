package llmtrace

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func TestMicros(t *testing.T) {
	for _, c := range []struct {
		ns   int64
		want int64
	}{{0, 0}, {1500, 2}, {2500, 2}, {3500, 4}, {500, 0}, {1000000500, 1000001}, {123456789, 123457}, {999999999999, 1000000000}, {-5, 0}} {
		if got := micros(time.Duration(c.ns)); got != c.want {
			t.Errorf("micros(%d ns) = %d, want %d", c.ns, got, c.want)
		}
	}
}

func TestScopeMatches(t *testing.T) {
	for _, c := range []struct {
		scope    string
		patterns []string
		want     bool
	}{
		{"embedding_query", []string{"embedding_*"}, true},
		{"memory", []string{"embedding_*", "memory"}, true},
		{"memoryx", []string{"memory"}, false},
		{"anything", []string{"*"}, true},
		{"x", nil, false},
	} {
		if got := ScopeMatches(c.scope, c.patterns); got != c.want {
			t.Errorf("%q %v: %v", c.scope, c.patterns, got)
		}
	}
}

func TestIsEnabled(t *testing.T) {
	mk := func(enabled bool, backend string, allowed, excluded []string) *Recorder {
		return NewRecorder(&config.StaticConfig{LLMTraceEnabled: enabled, DatabaseBackend: backend, LLMTraceScopes: allowed,
			LLMTraceExcludeScopes: excluded}, nil, fq.Names{}, clock.Real{})
	}
	if mk(false, "postgresql", nil, nil).IsEnabled("memory") {
		t.Error("disabled recorder traces")
	}
	if mk(true, "oracle", nil, nil).IsEnabled("memory") {
		t.Error("oracle backend traces")
	}
	r := mk(true, "postgresql", []string{"retain*", "verification"}, []string{"retain_x"})
	for scope, want := range map[string]bool{"retain_extract_facts": true, "verification": true, "retain_x": false, "memory": false} {
		if r.IsEnabled(scope) != want {
			t.Errorf("%s: want %v", scope, want)
		}
	}
}

type pyErr struct{}

func (pyErr) Error() string   { return "quota" }
func (pyErr) PyClass() string { return "RateLimitError" }

func TestErrorText(t *testing.T) {
	if got := ErrorText(fmt.Errorf("wrapped: %w", pyErr{})); got != "RateLimitError: quota" {
		t.Errorf("got %q", got)
	}
	if got := ErrorText(fmt.Errorf("plain")); got != "Exception: plain" {
		t.Errorf("got %q", got)
	}
}

func TestSafeJSON(t *testing.T) {
	m := pyjson.NewOrderedMap()
	m.Set("b", "ü")
	m.Set("a", []any{int64(1), 2.5, nil})
	if got := *SafeJSON(m, 0); got != `{"b": "\u00fc", "a": [1, 2.5, null]}` {
		t.Errorf("got %s", got)
	}
	if got := *SafeJSON(m, 10); got != `{"_truncated": true, "_original_chars": 36, "preview": "{\"b\": \"\\u0"}` {
		t.Errorf("truncated: %s", got)
	}
	if SafeJSON(nil, 10) != nil {
		t.Error("nil is not NULL")
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC)
	if got := *SafeJSON([]any{at, []byte("x")}, 0); got != `["2026-01-02T03:04:05.000006+00:00", "<bytes>"]` {
		t.Errorf("defaults: %s", got)
	}
}

func TestRowsWrittenBounded(t *testing.T) {
	r := NewRecorder(&config.StaticConfig{LLMTraceEnabled: true}, nil, fq.Names{}, clock.Real{})
	for i := range rowsWrittenMax + 10 {
		r.markWritten(fmt.Sprint("t", i))
	}
	r.markWritten("t10")
	r.markWritten("new")
	if len(r.written) != rowsWrittenMax || r.writtenOrder.Len() != rowsWrittenMax {
		t.Fatalf("size %d/%d", len(r.written), r.writtenOrder.Len())
	}
	if _, ok := r.written["t10"]; !ok {
		t.Error("a re-marked trace was evicted")
	}
	if _, ok := r.written["t11"]; ok {
		t.Error("the oldest trace was kept")
	}
}

func TestBufferWithoutPool(t *testing.T) {
	clk := clock.NewFixed(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	r := NewRecorder(&config.StaticConfig{LLMTraceEnabled: true, LLMTraceMaxChars: 50000}, func() *pool.Pool { return nil }, fq.Names{Configured: "public"}, clk)
	r.MaxRows = 2
	ctx := llm.WithTraceContext(context.Background(), &llm.TraceContext{TraceID: "t1"})
	r.RecordLLMCall(ctx, llm.CallRecord{Scope: "memory"})
	r.mu.Lock()
	n, scheduled := len(r.buffer), r.flushScheduled
	r.mu.Unlock()
	if n != 1 || !scheduled {
		t.Fatalf("after one row: buffer %d, timer %v", n, scheduled)
	}
	r.RecordLLMCall(ctx, llm.CallRecord{Scope: "memory"})
	r.Flush()
	if len(r.buffer) != 0 {
		t.Fatalf("buffer kept %d rows", len(r.buffer))
	}
	r.AttachMemoryIDs(ctx, llm.TraceContextFrom(ctx), []string{"m"}, nil)
	r.FlushOnShutdown()
	if !strings.HasPrefix(LockedInIDOrder(`"s".llm_requests`, "bank_id = $1"), `WITH target AS MATERIALIZED (SELECT id FROM "s".llm_requests WHERE bank_id = $1 ORDER BY id FOR UPDATE)`) {
		t.Error("lock CTE")
	}
}

// The memory-id patch of one request follows its own Flush, so that Flush must also wait for rows another
// request's Flush is still writing.
func TestFlushWaitsForTheRowsOfAnotherFlush(t *testing.T) {
	writing, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r := NewRecorder(&config.StaticConfig{LLMTraceEnabled: true}, func() *pool.Pool {
		once.Do(func() { close(writing) })
		<-release
		return nil
	}, fq.Names{Configured: "public"}, clock.NewFixed(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)))
	r.flushScheduled = true // the timer has fired: no pending timer holds the second Flush
	r.RecordLLMCall(context.Background(), llm.CallRecord{Scope: "memory"})
	go r.Flush()
	<-writing
	done := make(chan struct{})
	go func() { r.Flush(); close(done) }()
	select {
	case <-done:
		t.Error("Flush returned while the rows were still being written")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	<-done
}

// test_background_operation_stamps_calls_through_nested_call_metadata (1b19d8e1a).
func TestBackgroundOperationStampsCalls(t *testing.T) {
	r := NewRecorder(&config.StaticConfig{LLMTraceEnabled: true}, func() *pool.Pool { return nil }, fq.Names{Configured: "public"},
		clock.NewFixed(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)))
	doc := pyjson.NewOrderedMap()
	doc.Set("document_id", "doc-1")
	ctx := llm.WithCallMetadata(llm.WithBackgroundOperation(context.Background(), "op-1"), doc)
	r.RecordLLMCall(ctx, llm.CallRecord{Scope: "retain_extract_facts"})
	r.RecordLLMCall(context.Background(), llm.CallRecord{Scope: "retain_extract_facts"})
	r.mu.Lock()
	defer r.mu.Unlock()
	if got := *SafeJSON(r.buffer[0].rec.metadata, 0); got != `{"document_id": "doc-1", "operation_id": "op-1"}` {
		t.Errorf("stamped: %s", got)
	}
	if _, ok := r.buffer[1].rec.metadata.Get("operation_id"); ok {
		t.Error("a call outside a background operation carries an operation_id")
	}
}
