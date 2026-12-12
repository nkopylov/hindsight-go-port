package stage

import (
	"context"
	"testing"
)

func TestSetOutsideATaskIsANoOp(t *testing.T) {
	Set(context.Background(), "retain.extract_and_embed")
	if _, ok := Get(context.Background()); ok {
		t.Fatal("a stage outside a task")
	}
}

func TestSetUpdatesTheBoundHolderAndFiresProgress(t *testing.T) {
	h := NewHolder("executor.consolidation")
	ctx := Bind(context.Background(), h)
	fired := 0
	h.SetOnProgress(func() { fired++ })
	Set(ctx, "consolidation.llm_batch.1")
	h.SetOnProgress(nil)
	Set(ctx, "consolidation.cleanup")
	if s, ok := Get(ctx); !ok || s != "consolidation.cleanup" || fired != 1 {
		t.Fatalf("%q %v %d", s, ok, fired)
	}
}
