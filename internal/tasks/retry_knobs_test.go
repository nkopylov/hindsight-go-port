package tasks_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

type noEffects struct{}

func (noEffects) MarkFailed(context.Context, string)               {}
func (noEffects) ConsolidationFailed(context.Context, string)      {}
func (noEffects) RefreshFailed(context.Context, error, string)     {}
func (noEffects) PauseAutomaticRefresh(context.Context)            {}
func (noEffects) OtherPendingConsolidation(context.Context) string { return "" }
func (noEffects) MarkSuperseded(context.Context, string, string)   {}

// TestWorkerRetryKnobs ports test_worker_retry_knobs.py: HINDSIGHT_API_WORKER_MAX_RETRIES caps
// the retries of a failing batch_retain and HINDSIGHT_API_WORKER_TASK_RETRY_BACKOFF_SECONDS sets
// their delay, with defaults 3 and 60 s.
func TestWorkerRetryKnobs(t *testing.T) {
	now := time.Date(2026, 3, 14, 12, 0, 0, 0, time.UTC)
	transient := &pyerrors.Error{Class: "RuntimeError", Msg: "transient embeddings outage"}
	classify := func(t *testing.T, env []string, retryCount int) error {
		t.Helper()
		cfg, err := config.Load(env)
		if err != nil {
			t.Fatal(err)
		}
		s := &cfg.Static
		return tasks.Classify(context.Background(), tasks.Task{Type: "batch_retain", BankID: "b", HasOperation: true,
			RetryCount: retryCount, MaxRetries: s.WorkerMaxRetries,
			RetryBackoff: time.Duration(s.WorkerTaskRetryBackoffSeconds) * time.Second, Now: now}, transient, noEffects{})
	}
	retryAt := func(t *testing.T, err error) time.Time {
		t.Helper()
		var r *tasks.RetryTaskAt
		if !errors.As(err, &r) {
			t.Fatalf("want a RetryTaskAt, got %v", err)
		}
		return r.At
	}

	t.Run("retry_count_cap_honors_env_var", func(t *testing.T) {
		retryAt(t, classify(t, []string{"HINDSIGHT_API_WORKER_MAX_RETRIES=5"}, 4))
	})

	t.Run("retry_stops_at_env_var_cap", func(t *testing.T) {
		err := classify(t, []string{"HINDSIGHT_API_WORKER_MAX_RETRIES=2"}, 2)
		var r *tasks.RetryTaskAt
		if errors.As(err, &r) || err == nil || err.Error() != "transient embeddings outage" {
			t.Fatalf("at the cap want the error itself, got %#v", err)
		}
	})

	t.Run("retry_backoff_honors_env_var", func(t *testing.T) {
		at := retryAt(t, classify(t, []string{"HINDSIGHT_API_WORKER_MAX_RETRIES=5", "HINDSIGHT_API_WORKER_TASK_RETRY_BACKOFF_SECONDS=300"}, 0))
		if d := at.Sub(now); d != 300*time.Second {
			t.Fatalf("retry in %s, want 300s", d)
		}
	})

	t.Run("defaults_preserve_existing_behavior", func(t *testing.T) {
		at := retryAt(t, classify(t, nil, 2))
		if d := at.Sub(now); d != 60*time.Second {
			t.Fatalf("retry in %s, want 60s", d)
		}
		if err := classify(t, nil, 3); errors.As(err, new(*tasks.RetryTaskAt)) {
			t.Fatal("the default cap is not 3")
		}
	})
}
