// Package maintenance is the periodic housekeeping loop every API and worker process runs:
// retention sweeps, the consolidation reconcile, the scheduled mental-model refresh, terminal
// operation cleanup and the attachment sweep. There is no leader election; every job's work is
// idempotent across processes.
package maintenance

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
)

const (
	tickInterval           = 60 * time.Second
	defaultStopGrace       = 5 * time.Second
	defaultStopCancelGrace = 5 * time.Second
)

// Job is one maintenance job; an error ends the tick it runs in.
type Job func(ctx context.Context) error

// ArchiveDeleter removes stored files by key, logging failures.
type ArchiveDeleter interface {
	DeleteFilesQuietly(ctx context.Context, keys, prefixes []string)
}

// Loop runs the maintenance jobs on a 60 s tick, each when its own interval is due. The job
// fields default to the built-in jobs; Engine may be nil when every job used is replaced.
type Loop struct {
	Engine *engine.Engine
	Static *config.StaticConfig
	// Timers is the monotonic clock of the due checks and waits; nil is the real one.
	Timers clock.Timers
	// Uniform draws the start delay; nil is math/rand.
	Uniform func(lo, hi float64) float64
	// Archives deletes the stored archives of pruned export operations; nil keeps them.
	Archives ArchiveDeleter

	Retention        Job
	Reconcile        Job
	ScheduledRefresh Job
	OperationCleanup Job
	AttachmentSweep  Job

	submitConsolidation func(ctx context.Context, bankID string) error
	submitRefresh       func(ctx context.Context, bankID, mentalModelID string, o submit.RefreshOptions) (*submit.Result, error)
	getPrev             func(expr string, base time.Time) (time.Time, error)

	retentionBatchSize  int
	retentionMaxBatches int
	retentionPause      time.Duration
	stopGrace           time.Duration
	stopCancelGrace     time.Duration

	lastRun map[string]time.Time

	mu     sync.Mutex
	stopCh chan struct{}
	done   chan struct{}
	cancel context.CancelFunc
}

// New is the loop of e.
func New(e *engine.Engine) *Loop {
	return &Loop{Engine: e, Static: &e.Config.Static}
}

func (l *Loop) timers() clock.Timers {
	if l.Timers == nil {
		return clock.Monotonic{}
	}
	return l.Timers
}

func (l *Loop) uniform(lo, hi float64) float64 {
	if l.Uniform != nil {
		return l.Uniform(lo, hi)
	}
	return lo + (hi-lo)*rand.Float64()
}

func orDefault[T comparable](v, def T) T {
	var zero T
	if v == zero {
		return def
	}
	return v
}

func (l *Loop) stopChan() chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopCh == nil {
		l.stopCh = make(chan struct{})
	}
	return l.stopCh
}

func (l *Loop) signalStop() {
	ch := l.stopChan()
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case <-ch:
	default:
		close(ch)
	}
}

func (l *Loop) stopped() bool {
	select {
	case <-l.stopChan():
		return true
	default:
		return false
	}
}

func (l *Loop) running() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done == nil {
		return false
	}
	select {
	case <-l.done:
		return false
	default:
		return true
	}
}

// sleep waits d unless the loop is stopped first; it reports whether it was stopped.
func (l *Loop) sleep(d time.Duration) bool {
	stop := l.stopChan()
	select {
	case <-stop:
		return true
	default:
	}
	fired := make(chan struct{})
	t := l.timers().AfterFunc(d, func() { close(fired) })
	defer t.Stop()
	select {
	case <-stop:
		return true
	case <-fired:
		return false
	}
}

// pause waits d; only ctx ends it early.
func (l *Loop) pause(ctx context.Context, d time.Duration) error {
	fired := make(chan struct{})
	t := l.timers().AfterFunc(d, func() { close(fired) })
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-fired:
		return nil
	}
}

// Start runs the loop when some job is enabled; a running loop is left as is. The loop's jobs
// are cancelled only by Stop, not by ctx.
func (l *Loop) Start(ctx context.Context) {
	if l.running() {
		return
	}
	if !l.anyJobEnabled() {
		slog.Debug("Maintenance loop not started: no jobs enabled")
		return
	}
	l.mu.Lock()
	if l.stopCh != nil {
		select {
		case <-l.stopCh:
			l.stopCh = nil
		default:
		}
	}
	l.mu.Unlock()
	l.startTask(ctx, l.run)
}

func (l *Loop) startTask(ctx context.Context, fn func(ctx context.Context)) {
	l.stopChan()
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	l.mu.Lock()
	l.done, l.cancel = done, cancel
	l.mu.Unlock()
	go func() {
		defer close(done)
		fn(runCtx)
	}()
}

// Stop lets the job in progress reach its next stopping point, cancels it after the grace
// period, and leaves it behind if the cancel does not land within a second grace period.
func (l *Loop) Stop() {
	l.signalStop()
	l.mu.Lock()
	done, cancel := l.done, l.cancel
	l.done, l.cancel = nil, nil
	l.mu.Unlock()
	if done == nil {
		return
	}
	defer cancel()
	select {
	case <-done:
		return
	default:
	}
	grace := orDefault(l.stopGrace, defaultStopGrace)
	if waitClosed(done, grace) {
		return
	}
	slog.Info(fmt.Sprintf("Maintenance: cancelling the job in progress after %.0fs to stop", grace.Seconds()))
	cancel()
	cancelGrace := orDefault(l.stopCancelGrace, defaultStopCancelGrace)
	if !waitClosed(done, cancelGrace) {
		slog.Warn(fmt.Sprintf("Maintenance: the job in progress did not stop within %.0fs of being cancelled; leaving it behind", cancelGrace.Seconds()))
	}
}

func waitClosed(done chan struct{}, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

func (l *Loop) anyJobEnabled() bool {
	s := l.Static
	reconcileOn := s.ConsolidationReconcileIntervalSeconds > 0
	sweepOn := s.RetentionSweepIntervalSeconds > 0
	auditOn := sweepOn && s.AuditLogRetentionDays > 0
	llmOn := sweepOn && s.LLMTraceEnabled && s.LLMTraceRetentionDays > 0
	sessionsOn := sweepOn && s.EnableSessions && s.SessionRetentionDays > 0
	mmRefreshOn := s.MentalModelRefreshTickSeconds > 0
	opCleanupOn := s.OperationCleanupIntervalSeconds > 0 && s.OperationRetentionDays > 0
	attachmentSweepOn := s.AttachmentSweepIntervalSeconds > 0
	return reconcileOn || auditOn || llmOn || sessionsOn || mmRefreshOn || opCleanupOn || attachmentSweepOn
}

func (l *Loop) run(ctx context.Context) {
	if !l.waitStartJitter() {
		return
	}
	for !l.stopped() {
		if err := l.tick(ctx); err != nil {
			slog.Error(fmt.Sprintf("Maintenance tick failed: %v", err))
		}
		if l.sleep(tickInterval) {
			return
		}
	}
}

// waitStartJitter delays the first tick by U(0, jitter) seconds; false when stopped meanwhile.
func (l *Loop) waitStartJitter() bool {
	jitter := l.Static.MaintenanceStartJitterSeconds
	if jitter <= 0 {
		return true
	}
	delay := l.uniform(0, float64(jitter))
	slog.Debug(fmt.Sprintf("Maintenance loop: delaying first tick by %.1fs", delay))
	return !l.sleep(time.Duration(delay * float64(time.Second)))
}

// isDue reports whether job never ran or its interval has elapsed, and stamps it run now.
func (l *Loop) isDue(job string, intervalSeconds int) bool {
	now := l.timers().Now()
	if l.lastRun == nil {
		l.lastRun = map[string]time.Time{}
	}
	if last, ok := l.lastRun[job]; ok && now.Sub(last).Seconds() < float64(intervalSeconds) {
		return false
	}
	l.lastRun[job] = now
	return true
}

func (l *Loop) tick(ctx context.Context) error {
	s := l.Static
	if s.RetentionSweepIntervalSeconds > 0 && l.isDue("retention", s.RetentionSweepIntervalSeconds) {
		if err := l.timed(ctx, "retention", orJob(l.Retention, l.runRetention)); err != nil {
			return err
		}
	}
	if s.ConsolidationReconcileIntervalSeconds > 0 && l.isDue("reconcile", s.ConsolidationReconcileIntervalSeconds) {
		if err := l.timed(ctx, "consolidation reconcile", orJob(l.Reconcile, l.runReconcile)); err != nil {
			return err
		}
	}
	if s.MentalModelRefreshTickSeconds > 0 && l.isDue("mm_refresh", s.MentalModelRefreshTickSeconds) {
		if err := l.timed(ctx, "scheduled mental model refresh", orJob(l.ScheduledRefresh, l.runScheduledRefresh)); err != nil {
			return err
		}
	}
	if s.OperationCleanupIntervalSeconds > 0 && s.OperationRetentionDays > 0 && l.isDue("operation_cleanup", s.OperationCleanupIntervalSeconds) {
		if err := l.timed(ctx, "operation cleanup", orJob(l.OperationCleanup, l.runOperationCleanup)); err != nil {
			return err
		}
	}
	if s.AttachmentSweepIntervalSeconds > 0 && l.isDue("attachment_sweep", s.AttachmentSweepIntervalSeconds) {
		if err := l.timed(ctx, "attachment sweep", orJob(l.AttachmentSweep, l.runAttachmentSweep)); err != nil {
			return err
		}
	}
	return nil
}

func orJob(j, def Job) Job {
	if j != nil {
		return j
	}
	return def
}

func (l *Loop) timed(ctx context.Context, name string, job Job) error {
	start := clock.MonoNow()
	defer func() {
		slog.Info(fmt.Sprintf("Maintenance: %s took %.3fs", name, clock.Since(start).Seconds()))
	}()
	return job(ctx)
}
