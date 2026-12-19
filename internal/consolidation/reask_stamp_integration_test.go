//go:build integration

package consolidation

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// stampSpy records every success stamp, so a test can tell a fact was stamped exactly once.
type stampSpy struct {
	WriteStore
	mu      sync.Mutex
	stamped []string
}

func (s *stampSpy) MarkConsolidated(ctx context.Context, c *tx.Conn, bankID string, ids []uuid.UUID, when *time.Time, failed bool) error {
	if !failed && when != nil {
		s.mu.Lock()
		for _, id := range ids {
			s.stamped = append(s.stamped, id.String())
		}
		s.mu.Unlock()
	}
	return s.WriteStore.MarkConsolidated(ctx, c, bankID, ids, when, failed)
}

// reaskRig runs the job with answer as the LLM and a stamp spy on the writes.
func reaskRig(a *applyEnv, batchSize int, answer func(mems []BatchMemory) (*BatchLLMResult, error)) (*Runner, *stampSpy) {
	spy := &stampSpy{WriteStore: a.store}
	r := (&jobRig{a: a, settings: func(s *Settings) { s.LLMParallelism, s.LLMBatchSize = 1, batchSize }}).runner()
	newPass := r.NewPass
	r.NewPass = func(ctx context.Context, bankID string, rc *engine.RequestContext, cfg *Config) (*Pass, error) {
		p, err := newPass(ctx, bankID, rc, cfg)
		if err != nil {
			return nil, err
		}
		p.Writes = spy
		p.consolidate = func(_ context.Context, _ *Batcher, mems []BatchMemory) (*BatchLLMResult, error) { return answer(mems) }
		return p, nil
	}
	return r, spy
}

func createFor(mems []BatchMemory, wanted func(text string) bool) *BatchLLMResult {
	out := emptyResult()
	for _, m := range mems {
		if wanted(m.Text) {
			out.Creates = append(out.Creates, &core.CreateAction{Text: "Obs: " + m.Text, SourceFactIDs: []string{m.ID}})
		}
	}
	return out
}

type factState struct {
	consolidated, failed bool
	observations         int
}

func (a *applyEnv) factState(bankID, id string) factState {
	a.t.Helper()
	c, err := a.e.Pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	var st factState
	err = c.QueryRow(context.Background(), `SELECT consolidated_at IS NOT NULL, consolidation_failed_at IS NOT NULL,
            (SELECT count(*) FROM `+a.table("memory_units")+` o WHERE o.bank_id = $1 AND o.fact_type = 'observation' AND $2::uuid = ANY(o.source_memory_ids))
        FROM `+a.table("memory_units")+` WHERE bank_id = $1 AND id = $2`, bankID, id).Scan(&st.consolidated, &st.failed, &st.observations)
	if err != nil {
		a.t.Fatal(err)
	}
	return st
}

func sortedCopy(xs []string) []string { return slices.Sorted(slices.Values(xs)) }

// The ported tests of upstream test_consolidation_reask_stamp.py (f3eecc0f5).
func TestReaskStampUpstream(t *testing.T) {
	a := newApplyEnv(t)
	ctx := context.Background()

	t.Run("ReaskThatSucceedsStampsTheFactOnceWithItsObservation", func(t *testing.T) {
		a.t = t
		bank := a.bank("test-7026-ok")
		texts := []string{"Ana likes tea", "Ana bikes daily", "Ana reads books", "Ana runs races"}
		var ids []string
		for _, s := range texts {
			ids = append(ids, a.insertFact(bank, s, nil))
		}
		var calls [][]string
		r, spy := reaskRig(a, 4, func(mems []BatchMemory) (*BatchLLMResult, error) {
			var batch []string
			for _, m := range mems {
				batch = append(batch, m.Text)
			}
			calls = append(calls, sortedCopy(batch))
			return createFor(mems, func(s string) bool { return len(mems) == 1 || s != texts[3] }), nil
		})
		if _, err := r.Run(ctx, Request{BankID: bank, RC: a.rc}); err != nil {
			t.Fatal(err)
		}
		if want := [][]string{sortedCopy(texts), {texts[3]}}; !slices.EqualFunc(calls, want, slices.Equal) {
			t.Fatalf("calls %q", calls)
		}
		for i, id := range ids {
			if st := a.factState(bank, id); !st.consolidated || st.failed || st.observations != 1 {
				t.Fatalf("%s: %+v", texts[i], st)
			}
		}
		if got := sortedCopy(spy.stamped); !slices.Equal(got, sortedCopy(ids)) {
			t.Fatalf("stamped %v, want each of %v once", got, ids)
		}
	})

	t.Run("ReaskThatFailsLeavesOnlyTheFailureStamp", func(t *testing.T) {
		a.t = t
		bank := a.bank("test-7026-fail")
		texts := []string{"Bo likes tea", "Bo bikes daily", "Bo reads books", "Bo runs races"}
		var ids []string
		for _, s := range texts {
			ids = append(ids, a.insertFact(bank, s, nil))
		}
		r, spy := reaskRig(a, 4, func(mems []BatchMemory) (*BatchLLMResult, error) {
			if len(mems) == 1 {
				out := emptyResult()
				out.Failed = true
				return out, nil
			}
			return createFor(mems, func(s string) bool { return s != texts[3] }), nil
		})
		out, err := r.Run(ctx, Request{BankID: bank, RC: a.rc})
		if err != nil {
			t.Fatal(err)
		}
		if statOf(out, "memories_failed") != 1 {
			t.Fatal(out)
		}
		if st := a.factState(bank, ids[3]); st.consolidated || !st.failed || st.observations != 0 {
			t.Fatalf("re-asked fact: %+v", st)
		}
		for i := range 3 {
			if st := a.factState(bank, ids[i]); !st.consolidated || st.failed {
				t.Fatalf("%s: %+v", texts[i], st)
			}
		}
		if slices.Contains(spy.stamped, ids[3]) {
			t.Fatal("the failed re-ask's fact was stamped consolidated")
		}
	})

	t.Run("ReaskCutOffByADeferringErrorLeavesTheFactPending", func(t *testing.T) {
		a.t = t
		bank := a.bank("test-7026-defer")
		texts := []string{"Cy likes tea", "Cy bikes daily", "Cy reads books", "Cy runs races"}
		var ids []string
		for _, s := range texts {
			ids = append(ids, a.insertFact(bank, s, nil))
		}
		reset := &llm.RateLimitResetError{RetryAt: clock.MonoNow().Add(time.Hour)}
		r, _ := reaskRig(a, 4, func(mems []BatchMemory) (*BatchLLMResult, error) {
			if len(mems) == 1 {
				return nil, reset
			}
			return createFor(mems, func(s string) bool { return s != texts[3] }), nil
		})
		if _, err := r.Run(ctx, Request{BankID: bank, RC: a.rc}); !errors.Is(err, reset) {
			t.Fatalf("error %v", err)
		}
		if st := a.factState(bank, ids[3]); st.consolidated || st.failed || st.observations != 0 {
			t.Fatalf("cut-off fact: %+v", st)
		}
		for i := range 3 {
			if st := a.factState(bank, ids[i]); !st.consolidated {
				t.Fatalf("%s: %+v", texts[i], st)
			}
		}
		if p := a.pending(bank); !slices.Equal(p, []string{texts[3]}) {
			t.Fatalf("pending %q", p)
		}
	})

	t.Run("MultiScopeHoldsBackOnlyFactsNoScopeAddressed", func(t *testing.T) {
		a.t = t
		bank := a.bank("test-7026-scopes")
		texts := []string{"Di likes tea", "Di bikes daily", "Di reads books"}
		both, firstOnly, neither := texts[0], texts[1], texts[2]
		var ids []string
		for _, s := range texts {
			ids = append(ids, a.insertScoped(bank, s, []string{"user:di", "topic:life"}, "per_tag"))
		}
		batchCalls := 0
		var reasks []string
		r, spy := reaskRig(a, 3, func(mems []BatchMemory) (*BatchLLMResult, error) {
			if len(mems) == 1 {
				reasks = append(reasks, mems[0].Text)
				return createFor(mems, func(string) bool { return true }), nil
			}
			batchCalls++
			return createFor(mems, func(s string) bool { return s == both || (batchCalls == 1 && s == firstOnly) }), nil
		})
		if _, err := r.Run(ctx, Request{BankID: bank, RC: a.rc}); err != nil {
			t.Fatal(err)
		}
		if batchCalls != 2 || !slices.Equal(reasks, []string{neither, neither}) {
			t.Fatalf("batch calls %d, re-asks %q", batchCalls, reasks)
		}
		for i, id := range ids {
			if st := a.factState(bank, id); !st.consolidated || st.failed {
				t.Fatalf("%s: %+v", texts[i], st)
			}
		}
		if got := sortedCopy(spy.stamped); !slices.Equal(got, sortedCopy(ids)) {
			t.Fatalf("stamped %v, want each of %v once", got, ids)
		}
		if p := a.pending(bank); len(p) != 0 {
			t.Fatalf("pending %q", p)
		}
	})
}
