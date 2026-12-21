package tasks_test

import (
	"context"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

type pauseEffects struct {
	noEffects
	paused, webhooks int
}

func (p *pauseEffects) PauseAutomaticRefresh(context.Context)        { p.paused++ }
func (p *pauseEffects) RefreshFailed(context.Context, error, string) { p.webhooks++ }

// TestRefreshPausesOnlyOnceRetriesRunOut ports 8fcc7d992 (test_mental_model_scheduled_refresh.py): a
// failed attempt with a retry left does not pause automatic refresh; the last attempt, or a failure
// never retried, does, unless the failure is temporary.
func TestRefreshPausesOnlyOnceRetriesRunOut(t *testing.T) {
	refused := &pyerrors.Error{Class: "ReflectToolExecutionError", Msg: "search failed",
		Cause: &llm.StatusError{Status: 400, Class: "BadRequestError", Msg: "bad request"}}
	for _, tc := range []struct {
		name       string
		err        error
		retry      int
		hasOp      bool
		paused     int
		webhooks   int
		wantReturn bool
	}{
		{"retry-left", refused, 0, true, 0, 0, true},
		{"last-attempt", refused, 3, true, 1, 1, true},
		{"last-attempt-without-operation", refused, 3, false, 1, 0, true},
		{"last-attempt-5xx", &pyerrors.Error{Class: "ReflectToolExecutionError", Msg: "x",
			Cause: &llm.StatusError{Status: 503, Class: "InternalServerError", Msg: "down"}}, 3, true, 0, 1, true},
		{"last-attempt-refresh-error-over-5xx", &tasks.MentalModelRefreshError{Msg: "Refresh failed", Retryable: true,
			Err: &reflect.ToolExecutionError{Msg: "search failed", Err: &llm.StatusError{Status: 503, Class: "InternalServerError",
				Msg: "down"}}}, 3, true, 0, 1, true},
		{"last-attempt-refresh-error-over-400", &tasks.MentalModelRefreshError{Msg: "Refresh failed", Retryable: true,
			Err: &reflect.ToolExecutionError{Msg: "search failed", Err: &llm.StatusError{Status: 400, Class: "BadRequestError",
				Msg: "bad request"}}}, 3, true, 1, 1, true},
		{"last-attempt-reflect-timeout", &reflect.TimeoutError{Msg: "reflect timed out"}, 3, true, 0, 1, true},
		{"never-retried", &pyerrors.Error{Class: "ProviderContentPolicyError", Msg: "declined"}, 0, false, 1, 0, false},
		{"other-task-type", refused, 3, true, 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			typ := "refresh_mental_model"
			if tc.name == "other-task-type" {
				typ = "batch_retain"
			}
			fx := &pauseEffects{}
			out := tasks.Classify(context.Background(), tasks.Task{Type: typ, BankID: "b", HasOperation: tc.hasOp,
				RetryCount: tc.retry, MaxRetries: 3, RetryBackoff: time.Minute, Now: time.Unix(0, 0)}, tc.err, fx)
			if fx.paused != tc.paused || fx.webhooks != tc.webhooks || (out != nil) != tc.wantReturn {
				t.Fatalf("paused %d webhooks %d out %v", fx.paused, fx.webhooks, out)
			}
		})
	}
}
