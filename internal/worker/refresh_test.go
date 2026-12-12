package worker

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
)

func TestRefreshMentalModelDispatch(t *testing.T) {
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	x := &Executor{Engine: &engine.Engine{Config: cfg, Clock: clock.NewFixed(now)}}
	p := pyjson.NewOrderedMap()
	p.Set("type", "refresh_mental_model")
	p.Set("mental_model_id", "mm-1")
	task := &Task{OperationType: "refresh_mental_model", Payload: p}
	ctx := context.Background()

	err = x.dispatch(ctx, task, "refresh_mental_model", "")
	var retry *tasks.RetryTaskAt
	if !errors.As(err, &retry) || retry.Msg != "NotImplementedError: task type refresh_mental_model is not ported yet" {
		t.Fatalf("without a refresher: %#v", err)
	}
	if want := now.Add(time.Duration(cfg.Static.WorkerTaskRetryBackoffSeconds) * time.Second); !retry.At.Equal(want) {
		t.Fatalf("retry at %s, want %s", retry.At, want)
	}

	var got *Task
	x.RefreshMentalModel = func(_ context.Context, t *Task, opID string) error {
		got = t
		return nil
	}
	if err := x.dispatch(ctx, task, "refresh_mental_model", ""); err != nil || got != task {
		t.Fatalf("with a refresher: err %v, ran %v", err, got != nil)
	}

	x.RefreshMentalModel = func(context.Context, *Task, string) error {
		return &tasks.MentalModelRefreshError{Msg: "boom", Retryable: true}
	}
	if err := x.dispatch(ctx, task, "refresh_mental_model", ""); !errors.As(err, &retry) || retry.Msg != "MentalModelRefreshError: boom" {
		t.Fatalf("a failed refresh: %#v", err)
	}

	if a := PortedOnly(); slices.Contains(a.OperationTypes, "refresh_mental_model") {
		t.Fatalf("ported-only claim takes refresh_mental_model: %v", a.OperationTypes)
	}
}
