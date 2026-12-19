//go:build integration

package consolidation_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

type providerStatusError struct{ code int }

func (e *providerStatusError) Error() string   { return fmt.Sprintf("provider returned %d", e.code) }
func (e *providerStatusError) StatusCode() int { return e.code }

// raising fails the Nth consolidation call with errs[N] (nil answers); the last entry repeats.
func raising(errs ...error) func([]llm.Message, string) (any, error) {
	var mu sync.Mutex
	calls := 0
	return func(_ []llm.Message, scope string) (any, error) {
		if scope == "consolidation" {
			mu.Lock()
			e := errs[min(calls, len(errs)-1)]
			calls++
			mu.Unlock()
			if e != nil {
				return nil, e
			}
		}
		return factAnswer(nil, nil, nil), nil
	}
}

func TestProviderOutageDefersUpstream(t *testing.T) {
	s := newStack(t)
	defer s.setLLM(nil)
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"5xx", &providerStatusError{503}},
		{"timeout", &llm.TransportError{Class: "TimeoutError", Msg: "read timed out"}},
		{"429-without-reset", &providerStatusError{429}},
		{"402-out-of-credit", &providerStatusError{402}},
	} {
		t.Run("OutageRaisesAndLeavesFactsPending/"+tc.name, func(t *testing.T) {
			b := s.bank("test-outage")
			s.insert(b, "Gina runs a bakery.", nil)
			s.insert(b, "Gina opens at 6am.", nil)
			s.setLLM(raising(tc.err))
			_, err := s.runErr(b, nil)
			fatalIf(t, !errors.Is(err, tc.err), "err %v, want %v", err, tc.err)
			rows := s.factStates(b)
			fatalIf(t, len(rows) != 2, "rows %v", rows)
			for _, r := range rows {
				fatalIf(t, r.Failed || r.Consolidated, "an outage must leave the fact pending: %+v", r)
			}
		})
	}
	t.Run("BadRequestStillMarksTheFactFailed", func(t *testing.T) {
		b := s.bank("test-badreq")
		id := s.insert(b, "Hugo sails on weekends.", nil)
		s.setLLM(raising(&providerStatusError{400}))
		out := s.run(b, nil)
		fatalIf(t, num(out, "memories_failed") != 1, "result %v", out)
		rows := s.factStates(b)
		fatalIf(t, rows[0].ID != id || !rows[0].Failed, "rows %+v", rows)
	})
	t.Run("OutageMidRunKeepsWhatAlreadyCommitted", func(t *testing.T) {
		b := s.bank("test-outage-mid")
		s.insert(b, "Iris plays the cello.", nil)
		s.insert(b, "Iris joined an orchestra.", nil)
		outage := &providerStatusError{503}
		s.setLLM(raising(outage, outage, outage, nil, outage))
		_, err := s.runErr(b, nil)
		fatalIf(t, !errors.Is(err, outage), "err %v", err)
		done, pending := 0, 0
		for _, r := range s.factStates(b) {
			fatalIf(t, r.Failed, "memory %+v", r)
			if r.Consolidated {
				done++
			} else {
				pending++
			}
		}
		fatalIf(t, done != 1 || pending != 1, "consolidated %d pending %d", done, pending)
	})
	t.Run("RecoverClearsFailuresAcrossBatches", func(t *testing.T) {
		defer func(n int) { pg.RequeueBatchSize = n }(pg.RequeueBatchSize)
		pg.RequeueBatchSize = 2
		b := s.bank("test-recover-batches")
		for i := range 5 {
			s.markFailed(s.insert(b, fmt.Sprintf("Grace ran race number %d.", i), nil))
		}
		healthy := s.insert(b, "Grace likes tea.", nil)
		s.exec(`UPDATE `+s.table("memory_units")+` SET consolidated_at = NOW() WHERE id = $1`, healthy)
		fatalIf(t, s.retryFailed(b) != 5, "retried_count")
		for _, r := range s.factStates(b) {
			fatalIf(t, r.Failed, "memory %+v", r)
			fatalIf(t, r.Consolidated != (r.ID == healthy), "memory %+v", r)
		}
	})
}

func TestAFactThatAlwaysFailsOnAnOutageGivesUpAfterTheBound(t *testing.T) {
	s := newStack(t, "HINDSIGHT_API_CONSOLIDATION_MAX_OUTAGE_RETRIES=2", "HINDSIGHT_API_CONSOLIDATION_MAX_ATTEMPTS=1")
	defer s.setLLM(nil)
	b := s.bank("test-outage-bound")
	id := s.insert(b, "Jade fixes bikes.", nil)
	outage := &providerStatusError{503}
	s.setLLM(raising(outage))
	// Upstream sets the count interval to zero; moving the last count back does the same.
	run := func() (int64, error) {
		s.exec(`UPDATE `+s.table("memory_units")+` SET consolidation_outage_at = consolidation_outage_at - interval '1 hour' WHERE id = $1`, id)
		out, err := s.runErr(b, nil)
		if err != nil {
			return 0, err
		}
		return num(out, "memories_failed"), nil
	}
	_, err := run()
	fatalIf(t, !errors.Is(err, outage), "run 1: err %v", err)
	fatalIf(t, s.factStates(b)[0].Failed, "run 1 must leave the fact pending")

	failed, err := run()
	fatalIf(t, err != nil || failed != 1, "run 2: failed %d err %v", failed, err)
	fatalIf(t, !s.factStates(b)[0].Failed, "run 2 must mark the fact failed")

	fatalIf(t, s.retryFailed(b) != 1, "retried_count")
	_, err = run()
	fatalIf(t, !errors.Is(err, outage), "after recover: err %v", err)
	fatalIf(t, s.factStates(b)[0].Failed, "recover must reset the count")
}

func TestOutageCountsAtMostOncePerIntervalAndResetsWhenTheFactConsolidates(t *testing.T) {
	s := newStack(t)
	b := s.bank("test-outage-count")
	id := s.insert(b, "Kai keeps bees.", nil)
	interval := 30 * time.Minute
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	s.withConn(func(c *tx.Conn) {
		record := func(at time.Time) int {
			n, err := s.store.RecordConsolidationOutage(ctx, c, b, id, at, interval)
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
		fatalIf(t, record(t0) != 1, "first")
		fatalIf(t, record(t0.Add(5*time.Second)) != 1, "within the interval")
		fatalIf(t, record(t0.Add(10*time.Minute)) != 1, "within the interval")
		fatalIf(t, record(t0.Add(31*time.Minute)) != 2, "after the interval")
		ids := []uuid.UUID{uuid.MustParse(id)}
		if err := s.store.MarkConsolidated(ctx, c, b, ids, &t0, false); err != nil {
			t.Fatal(err)
		}
		if err := s.store.MarkConsolidated(ctx, c, b, ids, nil, false); err != nil {
			t.Fatal(err)
		}
		fatalIf(t, record(t0.Add(32*time.Minute)) != 1, "consolidating starts the count over")
	})
}
