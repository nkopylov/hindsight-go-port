package consolidation

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	cprompts "github.com/nkopylov/hindsight-go-port/internal/prompts/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// budgetLLM records each request and answers with err, or with an empty answer.
type budgetLLM struct {
	err  error
	reqs []llm.Request
}

func (b *budgetLLM) Call(_ context.Context, r llm.Request) (llm.Result, error) {
	b.reqs = append(b.reqs, r)
	if b.err != nil {
		return llm.Result{}, b.err
	}
	return llm.Result{Content: &core.FactBatchResponse{Facts: []core.FactDecision{}, Deletes: []core.DeleteAction{}}}, nil
}

// budgetConfig is the upstream mock_config: 3 attempts, no per-call retry cap or token cap,
// strict schema off, temperature 0.
func budgetConfig() *Config {
	cfg := dedupConfig(1.0)
	cfg.MaxAttempts = 3
	return cfg
}

func runBudget(t *testing.T, cfg *Config, err error) (*BatchLLMResult, *budgetLLM, []time.Duration, error) {
	t.Helper()
	l := &budgetLLM{err: err}
	var slept []time.Duration
	b := &Batcher{LLM: l, Config: cfg, Sleep: func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		return nil
	}}
	res, e := b.ConsolidateBatch(context.Background(), []BatchMemory{{ID: "m1", Text: "test"}}, nil, nil, nil, -1, nil)
	return res, l, slept, e
}

func intp(n int) *int { return &n }

// TestRetryBudgetUpstream ports test_consolidation_retry_budget.py::TestConsolidationRetryBudget.
func TestRetryBudgetUpstream(t *testing.T) {
	t.Run("ConfigurableMaxAttempts", func(t *testing.T) {
		cfg := budgetConfig()
		cfg.MaxAttempts = 5
		res, l, _, err := runBudget(t, cfg, errors.New("fail"))
		if err != nil || !res.Failed || len(l.reqs) != 5 {
			t.Fatalf("res %+v err %v calls %d", res, err, len(l.reqs))
		}
	})
	t.Run("MaxRetriesThreadedToCall", func(t *testing.T) {
		cfg := budgetConfig()
		cfg.LLMMaxRetries = intp(3)
		_, l, _, _ := runBudget(t, cfg, nil)
		if r := l.reqs[len(l.reqs)-1].MaxRetries; r == nil || *r != 3 {
			t.Fatalf("max_retries %v", r)
		}
	})
	t.Run("StrictSchemaThreadedToCall", func(t *testing.T) {
		cfg := budgetConfig()
		cfg.StrictSchema = true
		_, l, _, _ := runBudget(t, cfg, nil)
		if s := l.reqs[len(l.reqs)-1].StrictSchema; s == nil || !*s {
			t.Fatalf("strict_schema %v", s)
		}
	})
	t.Run("TemperatureThreadedToCall", func(t *testing.T) {
		cfg := budgetConfig()
		temp := 0.65
		cfg.Temperature = &temp
		_, l, _, _ := runBudget(t, cfg, nil)
		if v := l.reqs[len(l.reqs)-1].Temperature; v == nil || *v != 0.65 {
			t.Fatalf("temperature %v", v)
		}
	})
	t.Run("StrictSchemaPassedAsExplicitFalse", func(t *testing.T) {
		_, l, _, _ := runBudget(t, budgetConfig(), nil)
		if s := l.reqs[len(l.reqs)-1].StrictSchema; s == nil || *s {
			t.Fatalf("strict_schema must be an explicit false, got %v", s)
		}
	})
	t.Run("MaxCompletionTokensThreadedToCall", func(t *testing.T) {
		cfg := budgetConfig()
		cfg.MaxCompletionTokens = intp(8192)
		_, l, _, _ := runBudget(t, cfg, nil)
		if v := l.reqs[len(l.reqs)-1].MaxCompletionTokens; v == nil || *v != 8192 {
			t.Fatalf("max_completion_tokens %v", v)
		}
	})
	t.Run("MaxCompletionTokensNotPassedWhenNone", func(t *testing.T) {
		_, l, _, _ := runBudget(t, budgetConfig(), nil)
		if v := l.reqs[len(l.reqs)-1].MaxCompletionTokens; v != nil {
			t.Fatalf("max_completion_tokens %v", *v)
		}
	})
	t.Run("MaxRetriesNotPassedWhenNone", func(t *testing.T) {
		_, l, _, _ := runBudget(t, budgetConfig(), nil)
		if v := l.reqs[len(l.reqs)-1].MaxRetries; v != nil {
			t.Fatalf("max_retries %v", *v)
		}
	})
	t.Run("ReducedBudgetLimitsTotalCalls", func(t *testing.T) {
		cfg := budgetConfig()
		cfg.MaxAttempts, cfg.LLMMaxRetries = 2, intp(2)
		res, l, _, err := runBudget(t, cfg, errors.New("upstream 503"))
		if err != nil || !res.Failed || len(l.reqs) != 2 {
			t.Fatalf("res %+v err %v calls %d", res, err, len(l.reqs))
		}
		for _, r := range l.reqs {
			if r.MaxRetries == nil || *r.MaxRetries != 2 {
				t.Fatalf("max_retries %v", r.MaxRetries)
			}
		}
	})
}

type connReset struct{}

func (connReset) Error() string   { return "connection reset" }
func (connReset) PyClass() string { return "ConnectionResetError" }

func schemaValidationError() error {
	return &pyerrors.ValidationError{Title: "_Probe", Errors: []pyerrors.LineError{
		{Loc: []any{"creates"}, Type: "list_type", Msg: "Input should be a valid list", Input: "not-a-list"}}}
}

// TestFailureClassificationUpstream ports
// test_consolidation_retry_budget.py::TestConsolidationFailureClassification.
func TestFailureClassificationUpstream(t *testing.T) {
	t.Run("QuotaDeferPropagatesInsteadOfFailingTheBatch", func(t *testing.T) {
		at := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
		_, l, _, err := runBudget(t, budgetConfig(), &llm.RateLimitResetError{RetryAt: at, Msg: "quota"})
		var rl *llm.RateLimitResetError
		if !errors.As(err, &rl) || !rl.RetryAt.Equal(at) || len(l.reqs) != 1 {
			t.Fatalf("err %v calls %d", err, len(l.reqs))
		}
	})
	t.Run("AuthErrorPropagates", func(t *testing.T) {
		for _, code := range []int{401, 403} {
			_, l, _, err := runBudget(t, budgetConfig(), statusErr{code})
			var se statusErr
			if !errors.As(err, &se) || len(l.reqs) != 1 {
				t.Fatalf("%d: err %v calls %d", code, err, len(l.reqs))
			}
		}
	})
	failFast := map[string]error{
		"JSONDecodeErrorIsNotReSent":             &pyerrors.Error{Class: "JSONDecodeError", Msg: "Expecting ',' delimiter: line 1 column 2 (char 1)"},
		"ValidationErrorIsNotReSent":             &pyerrors.ValidationError{Title: "_Shape"},
		"OutputTooLongIsNotReSent":               &llm.OutputTooLongError{Msg: "too long"},
		"ProviderFlaggedNonRetryableIsNotReSent": &llm.ResponseError{Msg: "empty body", Retryable: false},
	}
	for name, e := range failFast {
		t.Run(name, func(t *testing.T) {
			res, l, _, err := runBudget(t, budgetConfig(), e)
			if err != nil || !res.Failed || len(l.reqs) != 1 {
				t.Fatalf("res %+v err %v calls %d", res, err, len(l.reqs))
			}
		})
	}
	t.Run("TransportErrorStillRetries", func(t *testing.T) {
		res, l, _, err := runBudget(t, budgetConfig(), connReset{})
		if err != nil || !res.Failed || len(l.reqs) != 3 {
			t.Fatalf("res %+v err %v calls %d", res, err, len(l.reqs))
		}
	})
	t.Run("OuterLoopBacksOffBetweenRetries", func(t *testing.T) {
		_, _, slept, _ := runBudget(t, budgetConfig(), connReset{})
		if len(slept) != 2 || slept[0] >= slept[1] {
			t.Fatalf("slept %v", slept)
		}
	})
	t.Run("NoBackoffWhenFailingFast", func(t *testing.T) {
		_, _, slept, _ := runBudget(t, budgetConfig(), &pyerrors.Error{Class: "JSONDecodeError", Msg: "bad"})
		if len(slept) != 0 {
			t.Fatalf("slept %v", slept)
		}
	})
}

// test_consolidation_batch_failure_visibility.py::test_schema_validation_failure_is_fail_fast
func TestSchemaValidationFailureIsFailFast(t *testing.T) {
	if c := ClassifyBatchFailure(schemaValidationError()); c != FailFast {
		t.Fatalf("got %s", c)
	}
}

func utcDT(y int, m time.Month, d int) *pyiso.DateTime {
	v, err := core.AsDT(time.Date(y, m, d, 0, 0, 0, 0, time.UTC))
	if err != nil {
		panic(err)
	}
	return v
}

func sameDT(a, b *pyiso.DateTime) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Time().Equal(b.Time())
}

// TestAggregateSourceFieldsUpstream ports test_consolidation.py::TestAggregateSourceFields.
func TestAggregateSourceFieldsUpstream(t *testing.T) {
	agg := func(t *testing.T, src []core.SourceFields, tagList []string) core.SourceAggregation {
		t.Helper()
		a, err := core.AggregateSourceFields(src, tagList)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	all := func(t *testing.T, a core.SourceAggregation, want *pyiso.DateTime) {
		t.Helper()
		for _, got := range []*pyiso.DateTime{a.EventDate, a.OccurredStart, a.OccurredEnd, a.MentionedAt} {
			if !sameDT(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		}
	}
	t.Run("AllNoneTemporalFieldsStayNone", func(t *testing.T) {
		a := agg(t, []core.SourceFields{{Tags: []string{"t1"}}, {Tags: []string{"t1"}}}, nil)
		all(t, a, nil)
	})
	t.Run("TemporalFieldsAggregatedCorrectly", func(t *testing.T) {
		early, late := utcDT(2023, 1, 1), utcDT(2024, 6, 15)
		a := agg(t, []core.SourceFields{
			{Tags: []string{}, EventDate: late.Time(), OccurredStart: late.Time(), OccurredEnd: early.Time(), MentionedAt: early.Time()},
			{Tags: []string{}, EventDate: early.Time(), OccurredStart: early.Time(), OccurredEnd: late.Time(), MentionedAt: late.Time()},
		}, nil)
		if !sameDT(a.EventDate, early) || !sameDT(a.OccurredStart, early) || !sameDT(a.OccurredEnd, late) || !sameDT(a.MentionedAt, late) {
			t.Fatalf("%+v", a)
		}
	})
	t.Run("PartialTemporalFieldsIgnoredWhenNone", func(t *testing.T) {
		d := utcDT(2023, 3, 10)
		a := agg(t, []core.SourceFields{{Tags: []string{}},
			{Tags: []string{}, EventDate: d.Time(), OccurredStart: d.Time(), OccurredEnd: d.Time(), MentionedAt: d.Time()}}, nil)
		all(t, a, d)
	})
	t.Run("TagsInheritedFromFirstSourceMemory", func(t *testing.T) {
		a := agg(t, []core.SourceFields{{Tags: []string{"user:alice"}}, {Tags: []string{"user:alice"}}}, nil)
		if !reflect.DeepEqual(a.Tags, []string{"user:alice"}) {
			t.Fatalf("tags %v", a.Tags)
		}
	})
	t.Run("TagsOverrideTakesPrecedence", func(t *testing.T) {
		a := agg(t, []core.SourceFields{{Tags: []string{"user:alice"}}}, []string{"scope:override"})
		if !reflect.DeepEqual(a.Tags, []string{"scope:override"}) {
			t.Fatalf("tags %v", a.Tags)
		}
	})
	t.Run("EmptyTagsOverrideIsRespected", func(t *testing.T) {
		a := agg(t, []core.SourceFields{{Tags: []string{"user:alice"}}}, []string{})
		if a.Tags == nil || len(a.Tags) != 0 {
			t.Fatalf("tags %v", a.Tags)
		}
	})
	t.Run("SingleSourceMemory", func(t *testing.T) {
		d := utcDT(2024, 11, 5)
		a := agg(t, []core.SourceFields{{Tags: []string{"x"}, EventDate: d.Time(), OccurredStart: d.Time(), OccurredEnd: d.Time(), MentionedAt: d.Time()}}, nil)
		all(t, a, d)
		if !reflect.DeepEqual(a.Tags, []string{"x"}) {
			t.Fatalf("tags %v", a.Tags)
		}
	})
}

type recallTimeout struct{}

func (recallTimeout) Error() string { return "simulated DB command timeout" }

// TestGatherOrCancelUpstream ports the three unit tests of test_consolidation_failure_isolation.py.
func TestGatherOrCancelUpstream(t *testing.T) {
	t.Run("ReturnsResultsInOrder", func(t *testing.T) {
		out := make([]int, 3)
		if err := gatherOrCancel(context.Background(), 3, 0, func(_ context.Context, i int) error {
			out[i] = i + 1
			return nil
		}); err != nil || !reflect.DeepEqual(out, []int{1, 2, 3}) {
			t.Fatalf("%v %v", out, err)
		}
	})
	t.Run("CancelsSiblingsBeforeReturning", func(t *testing.T) {
		started := make(chan struct{})
		var mu sync.Mutex
		siblingFinished, siblingCancelled := false, false
		err := gatherOrCancel(context.Background(), 2, 0, func(ctx context.Context, i int) error {
			if i == 1 {
				close(started)
				select {
				case <-ctx.Done():
					mu.Lock()
					siblingCancelled = true
					mu.Unlock()
					return ctx.Err()
				case <-time.After(30 * time.Second):
				}
				mu.Lock()
				siblingFinished = true
				mu.Unlock()
				return nil
			}
			<-started
			return recallTimeout{}
		})
		mu.Lock()
		defer mu.Unlock()
		if !errors.Is(err, recallTimeout{}) || !siblingCancelled || siblingFinished {
			t.Fatalf("err %v cancelled %v finished %v", err, siblingCancelled, siblingFinished)
		}
	})
	t.Run("ReraisesOriginalExceptionUnwrapped", func(t *testing.T) {
		boom := &pgconn.PgError{Code: "23505", Message: "duplicate key"}
		err := gatherOrCancel(context.Background(), 2, 0, func(ctx context.Context, i int) error {
			if i == 0 {
				return boom
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(30 * time.Second):
				return nil
			}
		})
		if err != error(boom) {
			t.Fatalf("got %T %v, want the original error", err, err)
		}
		if !tasks.IsNonRetryable(err) {
			t.Fatal("a unique violation must classify as non-retryable")
		}
	})
}

// test_consolidation.py::test_consolidation_prompt_split_is_cacheable_and_complete
func TestConsolidationPromptSplitIsCacheableAndComplete(t *testing.T) {
	sys, err := cprompts.SystemPrompt("")
	if err != nil {
		t.Fatal(err)
	}
	again, _ := cprompts.SystemPrompt("")
	if sys != again {
		t.Fatal("system prompt is not byte-stable")
	}
	for _, s := range []string{"{facts_text}", "{observations_text}", "{{"} {
		if strings.Contains(sys, s) {
			t.Fatalf("system prompt contains %q", s)
		}
	}
	if !strings.Contains(sys, `{"facts"`) || !strings.Contains(sys, "proof_count") {
		t.Fatal("system prompt lacks the unescaped JSON example or the observation format")
	}
	input := func(facts, mission, note string) string {
		s, err := cprompts.Input(facts, "[]", mission, note, "")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	userA, userB := input("[id-a] Fact A.", "Track widgets.", ""), input("[id-b] Fact B.", "Track gadgets.", "")
	if !strings.Contains(userA, "Track widgets.") || strings.Contains(sys, "Track widgets.") || !strings.Contains(userA, "Fact A.") ||
		userA == userB || strings.Contains(userA, "proof_count") {
		t.Fatalf("per-batch input:\n%s", userA)
	}
	capped := input("[id] F.", "", "OBSERVATION LIMIT REACHED")
	if !strings.Contains(capped, "OBSERVATION LIMIT REACHED") || strings.Contains(sys, "OBSERVATION LIMIT REACHED") {
		t.Fatal("capacity note must ride in the per-batch input only")
	}
	if !strings.Contains(input("[id] F.", "", ""), "Track anything notable in the new facts") {
		t.Fatal("default mission missing")
	}
}

// test_consolidation.py::test_action_source_fact_ids_drop_repeats. Go builds actions only in
// ToActions, so the repeats come from an answer that cites the same facts over and over.
func TestActionSourceFactIDsDropRepeats(t *testing.T) {
	order := append(append(make([]string, 0, 1003), strings.Split(strings.Repeat("a,", 1000), ",")[:1000]...), "b", "a", "c")
	never := func(string, string) bool { return false }
	notes := []core.FactNote{{FactID: "a"}, {FactID: "b"}, {FactID: "c"}}

	a := "a"
	creates := &core.FactBatchResponse{Facts: []core.FactDecision{{FactID: "a", Kind: "lasting", Adds: "yes", New: []string{"t"}}}}
	for _, id := range order {
		creates.Facts = append(creates.Facts, core.FactDecision{FactID: id, Kind: "lasting", Adds: "no", SameAsFact: &a})
	}
	got, err := creates.ToActions(map[string]string{}, notes, never, never)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Creates) != 1 || !reflect.DeepEqual(got.Creates[0].SourceFactIDs, []string{"a", "b", "c"}) {
		t.Fatalf("creates %+v", got.Creates)
	}

	updates := &core.FactBatchResponse{}
	for _, id := range order {
		updates.Facts = append(updates.Facts, core.FactDecision{FactID: id, Kind: "lasting", Adds: "no",
			Existing: []core.ObservationChange{{ObservationID: "o", Effect: "changes", Text: "t"}}})
	}
	got, err = updates.ToActions(map[string]string{"o": "old"}, notes, never, never)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Updates) != 1 || !reflect.DeepEqual(got.Updates[0].SourceFactIDs, []string{"a", "b", "c"}) {
		t.Fatalf("updates %+v", got.Updates)
	}
}

// test_consolidation.py::test_build_observations_for_llm_shows_each_source_once
func TestBuildObservationsForLLMShowsEachSourceOnce(t *testing.T) {
	src := append(strings.Split(strings.Repeat("f1,", 3000), ",")[:3000], "f2")
	out, err := cprompts.ObservationsForLLM([]cprompts.Observation{{ID: "obs", Text: "Alice hikes.", SourceFactIDs: src}},
		map[string]cprompts.SourceFact{"f1": {Text: "fact f1"}, "f2": {Text: "fact f2"}}, nil, time.UTC)
	if err != nil || len(out) != 1 {
		t.Fatalf("%v %v", out, err)
	}
	if pc, _ := out[0].Get("proof_count"); pc != int64(2) {
		t.Fatalf("proof_count %v", pc)
	}
	mems, _ := out[0].Get("source_memories")
	var texts []string
	for _, m := range mems.([]any) {
		v, _ := m.(interface{ Get(string) (any, bool) }).Get("text")
		texts = append(texts, v.(string))
	}
	if !reflect.DeepEqual(texts, []string{"fact f1", "fact f2"}) {
		t.Fatalf("source texts %v", texts)
	}
}

func configurableFields() []string {
	var out []string
	for _, f := range config.Fields {
		if f.Configurable {
			out = append(out, f.Name)
		}
	}
	return out
}

// test_consolidation.py::test_observations_mission_config and the two max_observations_per_scope
// config tests.
func TestConsolidationConfigUpstream(t *testing.T) {
	t.Run("ObservationsMissionConfig", func(t *testing.T) {
		cfg, err := config.Load([]string{"HINDSIGHT_API_OBSERVATIONS_MISSION=Weekly sprint summaries only."})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Bank.ObservationsMission == nil || *cfg.Bank.ObservationsMission != "Weekly sprint summaries only." {
			t.Fatalf("mission %v", cfg.Bank.ObservationsMission)
		}
		if !slices.Contains(configurableFields(), "observations_mission") {
			t.Fatal("observations_mission is not configurable")
		}
	})
	t.Run("MaxObservationsPerScopeConfig", func(t *testing.T) {
		cfg, err := config.Load([]string{"HINDSIGHT_API_MAX_OBSERVATIONS_PER_SCOPE=42"})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Bank.MaxObservationsPerScope != 42 {
			t.Fatalf("got %d", cfg.Bank.MaxObservationsPerScope)
		}
		if !slices.Contains(configurableFields(), "max_observations_per_scope") {
			t.Fatal("max_observations_per_scope is not configurable")
		}
	})
	t.Run("MaxObservationsPerScopeDefault", func(t *testing.T) {
		cfg, err := config.Load(nil)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Bank.MaxObservationsPerScope != -1 {
			t.Fatalf("got %d", cfg.Bank.MaxObservationsPerScope)
		}
	})
}
