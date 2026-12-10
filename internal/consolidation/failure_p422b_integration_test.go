//go:build integration

package consolidation_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/handlers"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/stats"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// failingFirst fails the first n consolidation calls.
func failingFirst(n int) func([]llm.Message, string) (any, error) {
	var mu sync.Mutex
	calls := 0
	return func(_ []llm.Message, scope string) (any, error) {
		if scope == "consolidation" {
			mu.Lock()
			calls++
			c := calls
			mu.Unlock()
			if c <= n {
				return nil, errors.New("Simulated LLM failure")
			}
		}
		return factAnswer(nil, nil, nil), nil
	}
}

type factState struct {
	ID                   string
	Consolidated, Failed bool
}

func (s *stack) factStates(bankID string) []factState {
	s.t.Helper()
	var out []factState
	s.withConn(func(c *tx.Conn) {
		rows, err := c.Query(context.Background(), `SELECT id::text, consolidated_at IS NOT NULL, consolidation_failed_at IS NOT NULL
            FROM `+s.table("memory_units")+` WHERE bank_id = $1 AND fact_type = 'experience' ORDER BY created_at, id`, bankID)
		if err != nil {
			s.t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var f factState
			if err := rows.Scan(&f.ID, &f.Consolidated, &f.Failed); err != nil {
				s.t.Fatal(err)
			}
			out = append(out, f)
		}
	})
	return out
}

func (s *stack) markFailed(id string) {
	s.exec(`UPDATE `+s.table("memory_units")+` SET consolidation_failed_at = NOW() WHERE id = $1`, id)
}

// retryFailed requeues the bank's failed facts and returns how many it requeued.
func (s *stack) retryFailed(bankID string) int64 {
	s.t.Helper()
	var n int64
	var err error
	s.withConn(func(c *tx.Conn) { n, err = s.store.RequeueFailedConsolidation(context.Background(), c, bankID) })
	if err != nil {
		s.t.Fatal(err)
	}
	return n
}

func TestConsolidationFailureRecoveryUpstream(t *testing.T) {
	s := newStack(t)
	defer s.setLLM(nil)
	t.Run("SplittingRecoversAllMemories", func(t *testing.T) {
		b := s.bank("test-split-recovery")
		s.insert(b, "Alice runs marathons every spring.", nil)
		s.insert(b, "Alice trained for six months for her last race.", nil)
		l := s.setLLM(failingFirst(3))
		out := s.run(b, nil)
		fatalIf(t, get(out, "status") != "completed" || num(out, "memories_processed") != 2 || num(out, "memories_failed") != 0, "result %v", out)
		rows := s.factStates(b)
		fatalIf(t, len(rows) != 2, "rows %v", rows)
		for _, r := range rows {
			fatalIf(t, !r.Consolidated || r.Failed, "memory %+v", r)
		}
		fatalIf(t, l.scopeCalls("consolidation") != 5, "consolidation calls %d", l.scopeCalls("consolidation"))
	})
	t.Run("SplittingWithLargerBatch", func(t *testing.T) {
		b := s.bank("test-split-large")
		for _, x := range []string{"Bob plays chess competitively.", "Bob won a regional chess tournament.",
			"Bob practices tactics every morning.", "Bob coaches youth chess on weekends."} {
			s.insert(b, x, nil)
		}
		s.setLLM(failingFirst(3))
		out := s.run(b, nil)
		fatalIf(t, num(out, "memories_processed") != 4 || num(out, "memories_failed") != 0, "result %v", out)
		for _, r := range s.factStates(b) {
			fatalIf(t, !r.Consolidated || r.Failed, "memory %+v", r)
		}
	})
	t.Run("SingleMemoryPermanentFailure", func(t *testing.T) {
		b := s.bank("test-perm-fail")
		id := s.insert(b, "Carol enjoys painting watercolors.", nil)
		s.setLLM(failingFirst(999))
		out := s.run(b, nil)
		fatalIf(t, num(out, "memories_failed") != 1 || num(out, "memories_processed") != 1, "result %v", out)
		rows := s.factStates(b)
		fatalIf(t, len(rows) != 1 || rows[0].ID != id || rows[0].Consolidated || !rows[0].Failed, "rows %+v", rows)
	})
	t.Run("FailedMemoryExcludedFromNextRun", func(t *testing.T) {
		b := s.bank("test-excluded")
		id := s.insert(b, "Dave collects vinyl records.", nil)
		s.markFailed(id)
		s.setLLM(failingFirst(0))
		out := s.run(b, nil)
		st := get(out, "status")
		fatalIf(t, st != "no_new_memories" && st != "completed", "result %v", out)
		if st == "completed" {
			fatalIf(t, num(out, "memories_processed") != 0, "result %v", out)
		}
		rows := s.factStates(b)
		fatalIf(t, rows[0].Consolidated || !rows[0].Failed, "rows %+v", rows)
	})
	t.Run("PartialBatchFailure", func(t *testing.T) {
		b := s.bank("test-partial-fail")
		s.insert(b, "Eve speaks three languages fluently.", nil)
		s.insert(b, "Eve learned Japanese in two years.", nil)
		s.setLLM(failingFirst(6))
		out := s.run(b, nil)
		fatalIf(t, num(out, "memories_processed") != 2 || num(out, "memories_failed") != 1, "result %v", out)
		var failed, ok []string
		for _, r := range s.factStates(b) {
			if r.Failed {
				failed = append(failed, r.ID)
			}
			if r.Consolidated {
				ok = append(ok, r.ID)
			}
		}
		fatalIf(t, len(failed) != 1 || len(ok) != 1 || failed[0] == ok[0], "failed %v succeeded %v", failed, ok)
	})
	t.Run("RecoverResetsFailedMemories", func(t *testing.T) {
		b := s.bank("test-recover-reset")
		s.markFailed(s.insert(b, "Frank is a competitive cyclist.", nil))
		s.markFailed(s.insert(b, "Frank completed the Tour de France route.", nil))
		fatalIf(t, s.retryFailed(b) != 2, "retried_count")
		for _, r := range s.factStates(b) {
			fatalIf(t, r.Failed || r.Consolidated, "memory %+v", r)
		}
	})
	t.Run("RecoverReturnsZeroWhenNoneFailed", func(t *testing.T) {
		b := s.bank("test-recover-zero")
		fatalIf(t, s.retryFailed(b) != 0, "retried_count")
	})
	t.Run("RecoverThenConsolidateSucceeds", func(t *testing.T) {
		b := s.bank("test-recover-consolidate")
		id := s.insert(b, "Grace is an expert rock climber.", nil)
		s.markFailed(id)
		fatalIf(t, s.retryFailed(b) != 1, "retried_count")
		s.setLLM(failingFirst(0))
		out := s.run(b, nil)
		fatalIf(t, num(out, "memories_processed") != 1 || num(out, "memories_failed") != 0, "result %v", out)
		rows := s.factStates(b)
		fatalIf(t, !rows[0].Consolidated || rows[0].Failed, "rows %+v", rows)
	})
	t.Run("RecoverEndpointViaHTTP", func(t *testing.T) {
		b := s.bank("test-recover-http")
		s.markFailed(s.insert(b, "Henry is a professional chef.", nil))
		s.markFailed(s.insert(b, "Henry trained at Le Cordon Bleu.", nil))
		srv := s.httpServer()
		resp, err := http.Post(srv.URL+"/v1/default/banks/"+b+"/consolidation/recover", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var body struct {
			RetriedCount *int `json:"retried_count"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		fatalIf(t, resp.StatusCode != http.StatusOK, "status %d", resp.StatusCode)
		fatalIf(t, body.RetriedCount == nil || *body.RetriedCount != 2, "retried_count %v", body.RetriedCount)
	})
}

// httpServer serves the API over the stack's pool with authentication off.
func (s *stack) httpServer() *httptest.Server {
	s.t.Helper()
	e := engine.New(s.e.Config, s.e.Pool, apikey.None{Schema: stackSchema}, clock.Real{})
	h, err := handlers.New(handlers.Deps{Engine: e, Config: s.e.Config, Metrics: metrics.New(), Started: clock.MonoNow(), Embeddings: s.emb})
	if err != nil {
		s.t.Fatal(err)
	}
	srv := httptest.NewServer(h.Handler())
	s.t.Cleanup(srv.Close)
	s.t.Cleanup(h.Drain)
	return srv
}

var errRecallTimeout = errors.New("simulated DB command timeout")

func TestRecallFailureCancelsSiblingTagGroups(t *testing.T) {
	s := newStack(t)
	b := s.bank("test-cancel")
	s.insert(b, "Alice likes tea", []string{"boom"})
	s.insert(b, "Bob bikes daily", []string{"user:bob"})
	s.insert(b, "Carol reads books", []string{"user:carol"})
	s.setBankConfig(b, "consolidation_llm_parallelism", int64(3), "consolidation_llm_batch_size", int64(1))
	s.setLLM(onePerFact)
	var mu sync.Mutex
	parked := 0
	siblingsParked := make(chan struct{})
	var cancelled []string
	s.onRecall = func(ctx context.Context, r pipeline.Request) error {
		if slices.Contains(r.Tags, "boom") {
			<-siblingsParked
			return errRecallTimeout
		}
		mu.Lock()
		parked++
		if parked == 2 {
			close(siblingsParked)
		}
		mu.Unlock()
		select {
		case <-ctx.Done():
			mu.Lock()
			cancelled = append(cancelled, strings.Join(r.Tags, ","))
			mu.Unlock()
			return ctx.Err()
		case <-time.After(30 * time.Second):
			return nil
		}
	}
	started := clock.Real{}.Now()
	_, err := s.runErr(b, nil)
	elapsed := clock.Real{}.Now().Sub(started)
	fatalIf(t, !errors.Is(err, errRecallTimeout), "want the original recall error, got %v", err)
	mu.Lock()
	slices.Sort(cancelled)
	got := slices.Clone(cancelled)
	mu.Unlock()
	fatalIf(t, !slices.Equal(got, []string{"user:bob", "user:carol"}), "cancelled scopes %v", got)
	fatalIf(t, elapsed >= 10*time.Second, "the job waited %v on its cancelled siblings", elapsed)
	time.Sleep(200 * time.Millisecond)
	fatalIf(t, len(s.observations(b)) != 0, "a cancelled group wrote an observation")
}

func (s *stack) bankStats(bankID string) *pyjson.OrderedMap {
	s.t.Helper()
	out, err := stats.New(s.e, s.bs).BankStats(context.Background(), s.rc, bankID, true)
	if err != nil {
		s.t.Fatal(err)
	}
	return out
}

func schemaInvalid() error {
	return &pyerrors.ValidationError{Title: "_Probe", Errors: []pyerrors.LineError{
		{Loc: []any{"creates"}, Type: "list_type", Msg: "Input should be a valid list", Input: "not-a-list"}}}
}

// The batch-failure metric is not exported (DV4-34); the job's llm_batch_failures count is checked.
func TestBatchFailureVisibilityUpstream(t *testing.T) {
	s := newStack(t)
	defer s.setLLM(nil)
	insertAll := func(b, tag string, texts ...string) {
		for _, x := range texts {
			s.insert(b, x, []string{tag})
		}
	}
	t.Run("FailuresRescuedByBisectionAreStillCounted", func(t *testing.T) {
		b := s.bank("test-4151")
		insertAll(b, "user:alice", "Alice likes tea", "Alice bikes daily", "Alice reads books", "Alice runs races")
		s.setBankConfig(b, "consolidation_llm_batch_size", int64(4), "consolidation_llm_parallelism", int64(1))
		var mu sync.Mutex
		failures := 0
		s.setLLM(func(msgs []llm.Message, scope string) (any, error) {
			if scope != "consolidation" {
				return factAnswer(nil, nil, nil), nil
			}
			idList, _ := batchFacts(msgs)
			if len(idList) > 1 {
				mu.Lock()
				failures++
				mu.Unlock()
				return nil, schemaInvalid()
			}
			return onePerFact(msgs, scope)
		})
		out := s.run(b, nil)
		fatalIf(t, failures < 3, "validation failures %d", failures)
		st := s.bankStats(b)
		fatalIf(t, num(st, "failed_consolidation") != 0 || num(st, "pending_consolidation") != 0, "stats %v", st)
		fatalIf(t, num(out, "llm_batch_failures") != int64(failures), "llm_batch_failures %v, want %d", get(out, "llm_batch_failures"), failures)
	})
	t.Run("ACleanRunReportsNoBatchFailures", func(t *testing.T) {
		b := s.bank("test-4151-clean")
		insertAll(b, "user:dave", "Dave likes tea", "Dave bikes daily")
		s.setBankConfig(b, "consolidation_llm_batch_size", int64(2), "consolidation_llm_parallelism", int64(1))
		s.setLLM(onePerFact)
		out := s.run(b, nil)
		fatalIf(t, num(out, "llm_batch_failures") != 0, "result %v", out)
	})
	t.Run("ActionCitingNoBatchFactIsCountedNotSilent", func(t *testing.T) {
		b := s.bank("test-5273")
		insertAll(b, "user:erin", "Erin likes tea", "Erin bikes daily")
		s.setBankConfig(b, "consolidation_llm_batch_size", int64(2), "consolidation_llm_parallelism", int64(1))
		s.setLLM(func(msgs []llm.Message, scope string) (any, error) {
			if scope != "consolidation" {
				return factAnswer(nil, nil, nil), nil
			}
			idList, _ := batchFacts(msgs)
			if len(idList) < 2 {
				return nil, errors.New("IndexError: list index out of range")
			}
			return factAnswer([]create{{text: "Erin likes tea", sources: idList[:1]},
				{text: "Erin bikes", sources: []string{idList[1][:min(8, len(idList[1]))] + "-…", ids.NewUUID().String()}}}, nil, nil), nil
		})
		out := s.run(b, nil)
		fatalIf(t, num(out, "observations_created") != 1 || num(out, "unresolved_actions") != 1, "result %v", out)
	})
	t.Run("ActionWithEmptyTextIsDroppedNotEmbedded", func(t *testing.T) {
		b := s.bank("test-empty-obs")
		insertAll(b, "user:erin", "Erin likes tea", "Erin bikes daily")
		s.setBankConfig(b, "consolidation_llm_batch_size", int64(2), "consolidation_llm_parallelism", int64(1))
		s.setLLM(func(msgs []llm.Message, scope string) (any, error) {
			if scope != "consolidation" {
				return factAnswer(nil, nil, nil), nil
			}
			idList, _ := batchFacts(msgs)
			return factAnswer([]create{{text: "Erin likes tea", sources: idList[:1]}, {text: "  ", sources: idList[len(idList)-1:]}}, nil, nil), nil
		})
		var mu sync.Mutex
		var embedded []string
		s.onEmbed = func(texts []string) error {
			mu.Lock()
			defer mu.Unlock()
			embedded = append(embedded, texts...)
			for _, x := range texts {
				if strings.TrimSpace(x) == "" {
					return errors.New("input must be a non-empty string")
				}
			}
			return nil
		}
		defer func() { s.onEmbed = nil }()
		out := s.run(b, nil)
		fatalIf(t, num(out, "observations_created") != 1 || num(out, "llm_batch_failures") != 0, "result %v", out)
		for _, x := range embedded {
			fatalIf(t, strings.TrimSpace(x) == "", "an empty text was embedded")
		}
	})
}

func TestRetriedAttemptsEachCount(t *testing.T) {
	s := newStack(t, "HINDSIGHT_API_CONSOLIDATION_MAX_ATTEMPTS=3")
	b := s.bank("test-4151-retry")
	s.insert(b, "Erin likes tea", []string{"user:erin"})
	s.setBankConfig(b, "consolidation_llm_batch_size", int64(1), "consolidation_llm_parallelism", int64(1))
	s.setLLM(func(_ []llm.Message, scope string) (any, error) {
		if scope != "consolidation" {
			return factAnswer(nil, nil, nil), nil
		}
		return nil, errors.New("connection reset by peer")
	})
	out := s.run(b, nil)
	fatalIf(t, num(out, "llm_batch_failures") != 3, "result %v", out)
}

func TestFactsBisectionCannotRescueAreCountedInBothPlaces(t *testing.T) {
	s := newStack(t, "HINDSIGHT_API_CONSOLIDATION_MAX_ATTEMPTS=1")
	b := s.bank("test-4151-stuck")
	s.insert(b, "Bob likes tea", []string{"user:bob"})
	s.insert(b, "Bob bikes daily", []string{"user:bob"})
	s.setBankConfig(b, "consolidation_llm_batch_size", int64(2), "consolidation_llm_parallelism", int64(1))
	s.setLLM(func(_ []llm.Message, scope string) (any, error) {
		if scope != "consolidation" {
			return factAnswer(nil, nil, nil), nil
		}
		return nil, schemaInvalid()
	})
	out := s.run(b, nil)
	st := s.bankStats(b)
	fatalIf(t, num(st, "failed_consolidation") != 2, "stats %v", st)
	fatalIf(t, num(out, "llm_batch_failures") != 3, "result %v", out)
}
