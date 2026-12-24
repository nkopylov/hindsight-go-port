package consolidation

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

type statusErr struct{ code int }

func (e statusErr) Error() string   { return fmt.Sprintf("status %d", e.code) }
func (e statusErr) StatusCode() int { return e.code }
func (e statusErr) PyClass() string { return "APIStatusError" }

func TestClassifyBatchFailure(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want FailureClass
	}{
		{&llm.RateLimitResetError{Msg: "quota"}, Propagate},
		{statusErr{401}, Propagate},
		{statusErr{403}, Propagate},
		{statusErr{500}, Retry},
		{&pyerrors.Error{Class: "JSONDecodeError", Msg: "x"}, FailFast},
		{&pyerrors.ValidationError{Title: "_Constrained"}, FailFast},
		{&llm.OutputTooLongError{Msg: "x"}, FailFast},
		{&IncompleteAnswerError{Msg: "x"}, FailFast},
		{&llm.ResponseError{Msg: "x", Retryable: false}, FailFast},
		{&llm.ResponseError{Msg: "x", Retryable: true}, Retry},
		{errors.New("boom"), Retry},
		{fmt.Errorf("wrapped: %w", statusErr{401}), Propagate},
	} {
		if got := ClassifyBatchFailure(tc.err); got != tc.want {
			t.Errorf("%T %v: got %s, want %s", tc.err, tc.err, got, tc.want)
		}
	}
}

func TestCallWithOneReaskAsksOnceWithTheErrors(t *testing.T) {
	valid := pyjson.NewOrderedMap()
	valid.Set("facts", []any{})
	valid.Set("deletes", []any{})
	answer := &core.FactBatchResponse{Facts: []core.FactDecision{}, Deletes: []core.DeleteAction{}}
	l := &fakeLLM{content: []any{[]any{valid}, answer}}
	msgs := []llm.Message{{Role: "system", Content: "S"}, {Role: "user", Content: "U"}}
	got, err := CallWithOneReask(context.Background(), l, llm.Request{Messages: msgs, Scope: "consolidation"}, noCorrections)
	if err != nil || got != answer {
		t.Fatalf("got %v %v", got, err)
	}
	if len(l.reqs) != 2 || !l.reqs[0].SkipValidation || l.reqs[1].SkipValidation {
		t.Fatalf("want a skip-validation call then a validated one, got %+v", l.reqs)
	}
	second := l.reqs[1].Messages
	if len(second) != 4 || !reflect.DeepEqual(second[:2], msgs) || second[2].Role != "assistant" ||
		second[2].Content != `[{"facts": [], "deletes": []}]` || second[3].Role != "user" ||
		!strings.HasPrefix(second[3].Content, "Your previous answer was discarded because it did not match the schema:\n- (top level): ") {
		t.Fatalf("re-ask %+v", second)
	}
}

func TestCallWithOneReaskValidFirstReply(t *testing.T) {
	valid := pyjson.NewOrderedMap()
	valid.Set("facts", []any{})
	l := &fakeLLM{content: []any{valid}}
	got, err := CallWithOneReask(context.Background(), l, llm.Request{}, noCorrections)
	if err != nil || got == nil || len(l.reqs) != 1 {
		t.Fatalf("got %v %v, %d calls", got, err, len(l.reqs))
	}
}

func noCorrections(*core.FactBatchResponse) []string { return nil }

type failingLLM struct {
	err   error
	calls int
}

func (f *failingLLM) Call(context.Context, llm.Request) (llm.Result, error) {
	f.calls++
	return llm.Result{}, f.err
}

func ladder(t *testing.T, err error) (*BatchLLMResult, *failingLLM, []time.Duration, error) {
	t.Helper()
	l := &failingLLM{err: err}
	var slept []time.Duration
	cfg := dedupConfig(1.0)
	cfg.MaxAttempts = 3
	b := &Batcher{LLM: l, Config: cfg, Sleep: func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		return nil
	}}
	res, e := b.ConsolidateBatch(context.Background(), []BatchMemory{{ID: "m1", Text: "fact"}}, nil, nil, nil, -1, nil)
	return res, l, slept, e
}

func TestConsolidateBatchRetriesWithBackoff(t *testing.T) {
	res, l, slept, err := ladder(t, errors.New("connection reset"))
	if err != nil || !res.Failed || res.FailedAttempts != 3 || l.calls != 3 {
		t.Fatalf("res %+v err %v calls %d", res, err, l.calls)
	}
	if !reflect.DeepEqual(slept, []time.Duration{time.Second, 2 * time.Second}) {
		t.Fatalf("slept %v", slept)
	}
}

func TestConsolidateBatchFailFast(t *testing.T) {
	res, l, slept, err := ladder(t, &pyerrors.Error{Class: "JSONDecodeError", Msg: "bad"})
	if err != nil || !res.Failed || res.FailedAttempts != 1 || l.calls != 1 || len(slept) != 0 {
		t.Fatalf("res %+v err %v calls %d", res, err, l.calls)
	}
}

func TestConsolidateBatchFailuresAreCounted(t *testing.T) {
	r := metrics.New()
	metrics.SetDefault(r)
	defer metrics.SetDefault(nil)
	for _, err := range []error{errors.New("connection reset"), &pyerrors.Error{Class: "JSONDecodeError", Msg: "bad"}, &llm.RateLimitResetError{Msg: "quota"}} {
		_, _, _, _ = ladder(t, err)
	}
	text, err := r.Render()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`{error_type="Exception",failure_class="retry",`, `{error_type="JSONDecodeError",failure_class="fail_fast",`,
		`{error_type="ProviderRateLimitResetError",failure_class="propagate",`} {
		if !strings.Contains(string(text), "hindsight_consolidation_batch_failures_calls_total"+want) {
			t.Errorf("no %s", want)
		}
	}
}

func TestConsolidateBatchPropagates(t *testing.T) {
	_, l, _, err := ladder(t, &llm.RateLimitResetError{Msg: "quota"})
	if err == nil || l.calls != 1 {
		t.Fatalf("err %v calls %d", err, l.calls)
	}
}

func TestConsolidateBatchReportsAnOutageOnOneFact(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		outage bool
	}{
		{"transport", &llm.TransportError{Class: "ConnectionResetError", Msg: "connection reset"}, true},
		{"5xx", statusErr{503}, true},
		{"429-without-reset", statusErr{429}, true},
		{"402-out-of-credit", statusErr{402}, true},
		{"400", statusErr{400}, false},
		{"plain", errors.New("boom"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, l, _, err := ladder(t, tc.err)
			if err != nil || !res.Failed || l.calls != 3 {
				t.Fatalf("res %+v err %v calls %d", res, err, l.calls)
			}
			if (res.Outage != nil) != tc.outage || (tc.outage && res.Outage != tc.err) {
				t.Fatalf("outage %v, want %v", res.Outage, tc.outage)
			}
		})
	}
}

func TestConsolidateBatchBisectsABiggerBatchOnAnOutage(t *testing.T) {
	cfg := dedupConfig(1.0)
	cfg.MaxAttempts = 1
	b := &Batcher{LLM: &failingLLM{err: statusErr{503}}, Config: cfg, Sleep: func(context.Context, time.Duration) error { return nil }}
	res, err := b.ConsolidateBatch(context.Background(), []BatchMemory{{ID: "m1", Text: "a"}, {ID: "m2", Text: "b"}}, nil, nil, nil, -1, nil)
	if err != nil || !res.Failed || res.Outage != nil {
		t.Fatalf("res %+v err %v", res, err)
	}
}
