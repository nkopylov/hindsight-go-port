//go:build integration

package llmtrace

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const itSchema = "llmtrace_it"

func itPool(t *testing.T) *pool.Pool {
	t.Helper()
	ctx := context.Background()
	db, err := pool.Open(ctx, pool.Options{URL: dbtest.URL(t), MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	c, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	for _, q := range []string{
		`DROP SCHEMA IF EXISTS ` + fq.Quote(itSchema) + ` CASCADE`,
		`CREATE SCHEMA ` + fq.Quote(itSchema),
		`CREATE TABLE ` + fq.Quote(itSchema) + `.llm_requests (id uuid PRIMARY KEY, bank_id text, operation text, scope text,
			trace_id text, span_id text, parent_span_id text, provider text, model text, status text NOT NULL,
			started_at timestamptz NOT NULL, ended_at timestamptz, duration_ms integer, input_tokens integer,
			output_tokens integer, cached_tokens integer, total_tokens integer, input jsonb, output jsonb, error text,
			llm_info jsonb DEFAULT '{}'::jsonb, metadata jsonb DEFAULT '{}'::jsonb, thoughts_tokens integer)`,
	} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func count(t *testing.T, db *pool.Pool, where string) int {
	ctx := context.Background()
	c, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	var n int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM `+fq.Quote(itSchema)+`.llm_requests WHERE `+where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTimerFlushAndRowFallback(t *testing.T) {
	db := itPool(t)
	r := NewRecorder(&config.StaticConfig{LLMTraceEnabled: true, LLMTraceMaxChars: 50000}, func() *pool.Pool { return db },
		fq.Names{Configured: itSchema}, clock.NewFixed(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)))
	r.FlushInterval = 50 * time.Millisecond
	bank := "b"
	tc := &llm.TraceContext{BankID: &bank, TraceID: "t1", Metadata: pyjson.NewOrderedMap()}
	ctx := llm.WithTraceContext(context.Background(), tc)
	r.RecordLLMCall(ctx, llm.CallRecord{Scope: "memory", ResponseContent: "ok"})
	r.RecordLLMCall(ctx, llm.CallRecord{Scope: "memory", ResponseContent: []any{math.NaN()}})
	start := clock.MonoNow()
	for count(t, db, "true") == 0 && clock.Since(start) < 5*time.Second {
		time.Sleep(20 * time.Millisecond)
	}
	r.Flush()
	if n := count(t, db, "true"); n != 1 {
		t.Fatalf("rows after the timer: %d, want 1 (the NaN row is refused alone)", n)
	}
	llm.RecordCreatedMemoryIDs(ctx, []string{"m2", "m1"})
	r.AttachMemoryIDs(ctx, tc, []string{"m1"}, []string{"s1"})
	r.FlushOnShutdown()
	if n := count(t, db, `metadata = '{"memory_ids": ["m1", "m2"], "source_memory_ids": ["s1"]}'::jsonb`); n != 1 {
		t.Fatalf("patched rows: %d", n)
	}
}

func TestAttachWaitsForTheFlushTimer(t *testing.T) {
	db := itPool(t)
	r := NewRecorder(&config.StaticConfig{LLMTraceEnabled: true, LLMTraceMaxChars: 50000}, func() *pool.Pool { return db },
		fq.Names{Configured: itSchema}, clock.NewFixed(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)))
	r.FlushInterval = 600 * time.Millisecond
	bank := "b"
	tc := &llm.TraceContext{BankID: &bank, TraceID: "t2", Metadata: pyjson.NewOrderedMap()}
	ctx := llm.WithTraceContext(context.Background(), tc)
	r.RecordLLMCall(ctx, llm.CallRecord{Scope: "memory", ResponseContent: "ok"})
	start := clock.MonoNow()
	r.AttachMemoryIDs(ctx, tc, []string{"m1"}, nil)
	patched := `metadata = '{"memory_ids": ["m1"]}'::jsonb`
	for count(t, db, patched) == 0 && clock.Since(start) < 5*time.Second {
		time.Sleep(10 * time.Millisecond)
	}
	if took := clock.Since(start); took < 600*time.Millisecond || took > 3*time.Second {
		t.Fatalf("patched after %v, want once the 600ms flush timer has run out", took)
	}
	r.FlushOnShutdown()
}
