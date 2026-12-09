package llm

import (
	"context"
	"errors"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func sp(s string) *string { return &s }

func TestOperationTraceContext(t *testing.T) {
	ctx := context.Background()
	if OperationTraceContext(ctx, nil, nil, nil) != nil {
		t.Error("no attribution must give no run")
	}
	bound := NewTraceContext(sp("b"), sp("retain"), nil)
	if bound.TraceID == "" || bound.OperationSpanID == "" || bound.TraceID == bound.OperationSpanID {
		t.Fatalf("ids %q %q", bound.TraceID, bound.OperationSpanID)
	}
	ctx = WithTraceContext(ctx, bound)
	if OperationTraceContext(ctx, sp("b"), sp("retain"), pyjson.NewOrderedMap()) != bound {
		t.Error("same bank and operation must join the bound run")
	}
	meta := pyjson.NewOrderedMap()
	meta.Set("k", "v")
	for _, tc := range []*TraceContext{
		OperationTraceContext(ctx, sp("b"), sp("reflect"), nil),
		OperationTraceContext(ctx, sp("c"), sp("retain"), nil),
		OperationTraceContext(ctx, sp("b"), sp("retain"), meta),
	} {
		if tc == bound || tc == nil {
			t.Error("a different run must be fresh")
		}
	}
	if OperationRun(ctx, sp("x"), "y") != ctx {
		t.Error("OperationRun must join a bound run")
	}
	if tc := TraceContextFrom(OperationRun(context.Background(), sp("x"), "y")); tc == nil || *tc.Operation != "y" {
		t.Error("OperationRun must bind a fresh run")
	}
}

func TestMemoryIDs(t *testing.T) {
	RecordCreatedMemoryIDs(context.Background(), []string{"lost"})
	tc := NewTraceContext(nil, sp("consolidation"), nil)
	ctx := WithTraceContext(context.Background(), tc)
	RecordCreatedMemoryIDs(ctx, []string{"a", "b"})
	RecordSourceMemoryIDs(ctx, []string{"s"})
	c, s := tc.MemoryIDs()
	if len(c) != 2 || c[1] != "b" || len(s) != 1 {
		t.Errorf("created %v source %v", c, s)
	}
}

type modelRec struct{ got []ModelCallRecord }

func (m *modelRec) RecordModelCall(_ context.Context, r ModelCallRecord) { m.got = append(m.got, r) }

func TestTraceModelCall(t *testing.T) {
	rec := &modelRec{}
	out, err := TraceModelCall(context.Background(), rec, ModelOwner{"openai", "emb"}, "embedding_query", 2, "req",
		func(ctx context.Context) ([]float64, error) {
			AddProviderInputTokens(ctx, 3)
			AddProviderInputTokens(ctx, 4)
			return []float64{1}, nil
		}, nil)
	if err != nil || len(out) != 1 {
		t.Fatal(out, err)
	}
	boom := errors.New("boom")
	_, err = TraceModelCall(context.Background(), rec, ModelOwner{"x", ""}, "rerank", 1, nil,
		func(context.Context) (int, error) { return 0, boom }, func(int) any { return "scores" })
	if err != boom {
		t.Fatal(err)
	}
	g := rec.got
	if len(g) != 2 || g[0].Usage.InputTokens != 7 || g[0].InputCount != 2 || g[0].StructuredInput != "req" || g[0].ResponseContent != nil {
		t.Errorf("first: %+v", g[0])
	}
	if g[1].Err != boom || g[1].ResponseContent != nil || g[1].Provider != "x" {
		t.Errorf("second: %+v", g[1])
	}
}
