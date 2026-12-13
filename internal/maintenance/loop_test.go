package maintenance

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
)

// tickConfig is the static configuration for tick tests, every job disabled unless overridden.
func tickConfig(edit func(s *config.StaticConfig)) *config.StaticConfig {
	s := &config.StaticConfig{
		ConsolidationReconcileIntervalSeconds: 0,
		AuditLogRetentionDays:                 0,
		LLMTraceEnabled:                       false,
		LLMTraceRetentionDays:                 0,
		MentalModelRefreshTickSeconds:         0,
		RetentionSweepIntervalSeconds:         3600,
		OperationRetentionDays:                0,
		OperationCleanupIntervalSeconds:       900,
		OperationCleanupBatchSize:             1000,
		AttachmentSweepIntervalSeconds:        0,
		MaintenanceStartJitterSeconds:         0,
	}
	if edit != nil {
		edit(s)
	}
	return s
}

type counter struct{ n atomic.Int32 }

func (c *counter) job(context.Context) error { c.n.Add(1); return nil }

func (c *counter) get() int { return int(c.n.Load()) }

func TestIsDueRunsAtStartThenWaitsInterval(t *testing.T) {
	fake := clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	l := &Loop{Static: tickConfig(nil), Timers: fake}
	if !l.isDue("job", 3600) {
		t.Fatal("never run: want due")
	}
	if l.isDue("job", 3600) {
		t.Fatal("just ran: want not due")
	}
	fake.Advance(4000 * time.Second)
	if !l.isDue("job", 3600) {
		t.Fatal("interval elapsed: want due")
	}
	if !l.isDue("huge", 1_000_000_000_000) || l.isDue("huge", 1_000_000_000_000) {
		t.Fatal("an interval past time.Duration's range runs once")
	}
}

func TestRetentionSweepCadenceIsConfigurable(t *testing.T) {
	s := tickConfig(func(s *config.StaticConfig) { s.AuditLogRetentionDays = 7; s.RetentionSweepIntervalSeconds = 0 })
	var c counter
	l := &Loop{Static: s, Timers: clock.NewFake(time.Unix(0, 0)), Retention: c.job}
	if err := l.tick(context.Background()); err != nil || c.get() != 0 {
		t.Fatalf("interval 0: ran %d times (err %v), want 0", c.get(), err)
	}
	s.RetentionSweepIntervalSeconds = 3600
	if err := l.tick(context.Background()); err != nil || c.get() != 1 {
		t.Fatalf("interval 3600: ran %d times (err %v), want 1", c.get(), err)
	}
}

func TestOperationCleanupTick(t *testing.T) {
	t.Run("schedules_cleanup_only_when_retention_enabled", func(t *testing.T) {
		s := tickConfig(func(s *config.StaticConfig) { s.OperationRetentionDays = 0 })
		var c counter
		l := &Loop{Static: s, Timers: clock.NewFake(time.Unix(0, 0)), OperationCleanup: c.job}
		_ = l.tick(context.Background())
		if c.get() != 0 {
			t.Fatal("retention 0: cleanup ran")
		}
		s.OperationRetentionDays = 30
		_ = l.tick(context.Background())
		if c.get() != 1 {
			t.Fatalf("retention 30: cleanup ran %d times, want 1", c.get())
		}
	})
	t.Run("cleanup_cadence_is_configurable", func(t *testing.T) {
		s := tickConfig(func(s *config.StaticConfig) { s.OperationRetentionDays = 30; s.OperationCleanupIntervalSeconds = 0 })
		var c counter
		l := &Loop{Static: s, Timers: clock.NewFake(time.Unix(0, 0)), OperationCleanup: c.job}
		_ = l.tick(context.Background())
		if c.get() != 0 {
			t.Fatal("interval 0: cleanup ran")
		}
		s.OperationCleanupIntervalSeconds = 900
		_ = l.tick(context.Background())
		if c.get() != 1 {
			t.Fatalf("interval 900: cleanup ran %d times, want 1", c.get())
		}
	})
}

func TestAttachmentSweepCadenceIsConfigurable(t *testing.T) {
	s := tickConfig(func(s *config.StaticConfig) {
		s.RetentionSweepIntervalSeconds = 0
		s.AttachmentSweepIntervalSeconds = 0
	})
	var c counter
	l := &Loop{Static: s, Timers: clock.NewFake(time.Unix(0, 0)), AttachmentSweep: c.job}
	_ = l.tick(context.Background())
	if c.get() != 0 {
		t.Fatal("interval 0: sweep ran")
	}
	s.AttachmentSweepIntervalSeconds = 86400
	_ = l.tick(context.Background())
	_ = l.tick(context.Background())
	if c.get() != 1 {
		t.Fatalf("daily sweep ran %d times over two ticks, want 1", c.get())
	}
}

func TestTickOrderAndFailure(t *testing.T) {
	s := tickConfig(func(s *config.StaticConfig) {
		s.ConsolidationReconcileIntervalSeconds = 300
		s.MentalModelRefreshTickSeconds = 300
		s.OperationRetentionDays = 1
		s.AttachmentSweepIntervalSeconds = 86400
	})
	var order []string
	rec := func(name string, err error) Job {
		return func(context.Context) error { order = append(order, name); return err }
	}
	l := &Loop{Static: s, Timers: clock.NewFake(time.Unix(0, 0)),
		Retention: rec("retention", nil), Reconcile: rec("reconcile", errors.New("boom")),
		ScheduledRefresh: rec("mm", nil), OperationCleanup: rec("cleanup", nil), AttachmentSweep: rec("attachments", nil)}
	if err := l.tick(context.Background()); err == nil {
		t.Fatal("a failing job fails the tick")
	}
	if len(order) != 2 || order[0] != "retention" || order[1] != "reconcile" {
		t.Fatalf("order %v: a failure ends the tick", order)
	}
	if _, stamped := l.lastRun["mm_refresh"]; stamped {
		t.Fatal("a job the failed tick never reached is not stamped")
	}
	order = nil
	l.Reconcile = rec("reconcile", nil)
	_ = l.tick(context.Background())
	if want := []string{"mm", "cleanup", "attachments"}; len(order) != 3 || order[0] != want[0] || order[1] != want[1] || order[2] != want[2] {
		t.Fatalf("second tick %v, want %v", order, want)
	}
}

func TestAnyJobEnabled(t *testing.T) {
	cases := []struct {
		name string
		edit func(s *config.StaticConfig)
		want bool
	}{
		{"none", nil, false},
		{"reconcile", func(s *config.StaticConfig) { s.ConsolidationReconcileIntervalSeconds = 300 }, true},
		{"audit", func(s *config.StaticConfig) { s.AuditLogRetentionDays = 1 }, true},
		{"audit_without_sweep", func(s *config.StaticConfig) { s.AuditLogRetentionDays = 1; s.RetentionSweepIntervalSeconds = 0 }, false},
		{"trace", func(s *config.StaticConfig) { s.LLMTraceEnabled = true; s.LLMTraceRetentionDays = 1 }, true},
		{"trace_disabled", func(s *config.StaticConfig) { s.LLMTraceRetentionDays = 1 }, false},
		{"mm", func(s *config.StaticConfig) { s.MentalModelRefreshTickSeconds = 300 }, true},
		{"cleanup", func(s *config.StaticConfig) { s.OperationRetentionDays = 1 }, true},
		{"cleanup_without_interval", func(s *config.StaticConfig) { s.OperationRetentionDays = 1; s.OperationCleanupIntervalSeconds = 0 }, false},
		{"attachments", func(s *config.StaticConfig) { s.AttachmentSweepIntervalSeconds = 1 }, true},
	}
	for _, c := range cases {
		if got := (&Loop{Static: tickConfig(c.edit)}).anyJobEnabled(); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestStartJitter(t *testing.T) {
	t.Run("zero_jitter_starts_immediately", func(t *testing.T) {
		l := &Loop{Static: tickConfig(nil), Timers: clock.NewFake(time.Unix(0, 0))}
		if !l.waitStartJitter() {
			t.Fatal("want true")
		}
	})
	t.Run("delay_is_drawn_from_the_configured_window", func(t *testing.T) {
		var draws [][2]float64
		l := &Loop{Static: tickConfig(func(s *config.StaticConfig) { s.MaintenanceStartJitterSeconds = 60 }),
			Timers: clock.Monotonic{}, Uniform: func(lo, hi float64) float64 { draws = append(draws, [2]float64{lo, hi}); return 0 }}
		if !l.waitStartJitter() {
			t.Fatal("want true")
		}
		if len(draws) != 1 || draws[0] != [2]float64{0, 60} {
			t.Fatalf("draws %v, want [[0 60]]", draws)
		}
	})
	t.Run("stop_during_jitter_aborts_the_loop", func(t *testing.T) {
		l := &Loop{Static: tickConfig(func(s *config.StaticConfig) { s.MaintenanceStartJitterSeconds = 60 }),
			Timers: clock.Monotonic{}, Uniform: func(_, _ float64) float64 { return 30 }}
		l.signalStop()
		if l.waitStartJitter() {
			t.Fatal("want false")
		}
	})
	t.Run("the_first_tick_waits_out_the_delay", func(t *testing.T) {
		fake := clock.NewFake(time.Unix(0, 0))
		var c counter
		l := &Loop{Static: tickConfig(func(s *config.StaticConfig) { s.MaintenanceStartJitterSeconds = 60; s.AuditLogRetentionDays = 1 }),
			Timers: fake, Uniform: func(_, _ float64) float64 { return 30 }, Retention: c.job}
		l.Start(context.Background())
		defer l.Stop()
		waitTimer(t, fake)
		if c.get() != 0 {
			t.Fatal("ticked before the delay")
		}
		fake.Advance(30 * time.Second)
		deadline := clock.MonoNow().Add(5 * time.Second)
		for c.get() == 0 && clock.MonoNow().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if c.get() != 1 {
			t.Fatalf("ran %d times after the delay, want 1", c.get())
		}
	})
}

func waitTimer(t *testing.T, f *clock.Fake) {
	t.Helper()
	deadline := clock.MonoNow().Add(5 * time.Second)
	for {
		if _, ok := f.Next(); ok {
			return
		}
		if clock.MonoNow().After(deadline) {
			t.Fatal("no timer armed")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestStartIsIdempotentAndNeedsAJob(t *testing.T) {
	l := &Loop{Static: tickConfig(func(s *config.StaticConfig) {
		s.RetentionSweepIntervalSeconds = 0
		s.OperationCleanupIntervalSeconds = 0
	})}
	l.Start(context.Background())
	if l.running() {
		t.Fatal("started with no job enabled")
	}
	var c counter
	l = &Loop{Static: tickConfig(func(s *config.StaticConfig) { s.AuditLogRetentionDays = 1 }), Timers: clock.NewFake(time.Unix(0, 0)), Retention: c.job}
	l.Start(context.Background())
	first := l.done
	l.Start(context.Background())
	if l.done != first {
		t.Fatal("a second Start replaced the running loop")
	}
	deadline := clock.MonoNow().Add(5 * time.Second)
	for c.get() == 0 && clock.MonoNow().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	l.Stop()
	if c.get() != 1 {
		t.Fatalf("retention ran %d times, want 1 (the first tick)", c.get())
	}
}

func TestStop(t *testing.T) {
	t.Run("a_job_that_does_not_reach_a_stopping_point_is_cancelled", func(t *testing.T) {
		l := &Loop{Static: tickConfig(nil), stopGrace: 100 * time.Millisecond}
		started, cancelled := make(chan struct{}), make(chan struct{})
		l.startTask(context.Background(), func(ctx context.Context) {
			close(started)
			<-ctx.Done()
			close(cancelled)
		})
		<-started
		stopWithin(t, l, 2*time.Second)
		select {
		case <-cancelled:
		default:
			t.Fatal("the job was not cancelled")
		}
		if l.running() {
			t.Fatal("the loop still holds its task")
		}
	})
	t.Run("a_job_that_ignores_the_cancel_is_left_behind", func(t *testing.T) {
		l := &Loop{Static: tickConfig(nil), stopGrace: 50 * time.Millisecond, stopCancelGrace: 50 * time.Millisecond}
		started, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
		l.startTask(context.Background(), func(context.Context) {
			close(started)
			<-release
			close(finished)
		})
		<-started
		t0 := clock.MonoNow()
		stopWithin(t, l, 2*time.Second)
		if clock.Since(t0) >= time.Second {
			t.Fatal("stop waited on the job")
		}
		select {
		case <-finished:
			t.Fatal("the job should still run")
		default:
		}
		close(release)
		<-finished
	})
	t.Run("a_job_that_reaches_a_stopping_point_finishes_on_its_own", func(t *testing.T) {
		l := &Loop{Static: tickConfig(nil)}
		finished := make(chan struct{})
		l.startTask(context.Background(), func(context.Context) {
			for !l.stopped() {
				time.Sleep(10 * time.Millisecond)
			}
			close(finished)
		})
		stopWithin(t, l, 2*time.Second)
		select {
		case <-finished:
		default:
			t.Fatal("the job did not finish")
		}
	})
	t.Run("a_job_failing_while_stopping_does_not_raise", func(t *testing.T) {
		started := make(chan struct{})
		l := &Loop{Static: tickConfig(func(s *config.StaticConfig) { s.AuditLogRetentionDays = 1 }), Timers: clock.NewFake(time.Unix(0, 0))}
		l.Retention = func(context.Context) error {
			close(started)
			for !l.stopped() {
				time.Sleep(time.Millisecond)
			}
			return errors.New("boom")
		}
		l.Start(context.Background())
		<-started
		stopWithin(t, l, 2*time.Second)
		if l.running() {
			t.Fatal("the loop still runs")
		}
	})
	t.Run("stop_without_a_task_is_a_noop", func(t *testing.T) {
		stopWithin(t, &Loop{Static: tickConfig(nil)}, time.Second)
	})
}

func stopWithin(t *testing.T, l *Loop, d time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() { l.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatal("Stop did not return")
	}
}
