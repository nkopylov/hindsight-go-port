package worker

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
)

// defaultRecoveryMaxRetries is the recovery cap of the embedded worker, which never passes the
// configured WORKER_MAX_RETRIES.
const defaultRecoveryMaxRetries = 3

const (
	cancelDrainTimeout   = 5 * time.Second
	shutdownPollInterval = 500 * time.Millisecond
)

// lifecycle is the shutdown state of a Poller.
type lifecycle struct {
	mu         sync.Mutex
	begun      bool
	startedAt  time.Time
	stopLoop   context.CancelFunc
	maxRetries *int
}

// SetMaxRetries sets the recovery cap; a negative n is 0. Without it the cap is 3.
func (p *Poller) SetMaxRetries(n int) {
	n = max(0, n)
	p.life.mu.Lock()
	p.life.maxRetries = &n
	p.life.mu.Unlock()
}

func (p *Poller) recoveryMaxRetries() int {
	p.life.mu.Lock()
	defer p.life.mu.Unlock()
	if p.life.maxRetries == nil {
		return defaultRecoveryMaxRetries
	}
	return *p.life.maxRetries
}

// BeginShutdown stops claiming and starts the drain clock; it is idempotent and returns the
// monotonic time the shutdown began.
func (p *Poller) BeginShutdown() time.Time {
	p.life.mu.Lock()
	if !p.life.begun {
		p.life.begun = true
		p.life.startedAt = clock.MonoNow()
		slog.Info(fmt.Sprintf("Worker %s stopped claiming new tasks", p.WorkerID))
	}
	started, stop := p.life.startedAt, p.life.stopLoop
	p.life.mu.Unlock()
	if stop != nil {
		stop()
	}
	return started
}

// IsShutdown reports whether the shutdown has begun.
func (p *Poller) IsShutdown() bool {
	p.life.mu.Lock()
	defer p.life.mu.Unlock()
	return p.life.begun
}

// loopContext is ctx, also cancelled by BeginShutdown; ctx being done begins the shutdown.
func (p *Poller) loopContext(ctx context.Context) (context.Context, func()) {
	loop, stop := context.WithCancel(ctx)
	p.life.mu.Lock()
	p.life.stopLoop = stop
	begun := p.life.begun
	p.life.mu.Unlock()
	if begun {
		stop()
	}
	unhook := context.AfterFunc(ctx, func() { p.BeginShutdown() })
	return loop, func() {
		unhook()
		stop()
	}
}

func schemaDisplay(schema string) string {
	if schema == "" {
		return "None"
	}
	return `"` + schema + `"`
}

// recover returns how many rows went back to pending.
func (p *Poller) recover(ctx context.Context, claimedBefore time.Time) int {
	started, schemas := clock.MonoNow(), p.schemas()
	slog.InfoContext(ctx, fmt.Sprintf("Worker %s recovering stale tasks across %d schemas", p.WorkerID, len(schemas)))
	total := 0
	for _, schema := range schemas {
		if ctx.Err() != nil {
			return total
		}
		total += p.recoverSchema(ctx, schema, claimedBefore)
	}
	if ctx.Err() != nil {
		return total
	}
	slog.InfoContext(ctx, fmt.Sprintf("Worker %s recovered %d stale tasks from previous run (%d schemas in %.1fs)",
		p.WorkerID, total, len(schemas), clock.Since(started).Seconds()))
	return total
}

func (p *Poller) recoverSchema(ctx context.Context, schema string, claimedBefore time.Time) (total int) {
	table := table(schema)
	n, err := queue.RecoverBatchOperations(ctx, p.Pool, table, claimedBefore)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Failed to recover batch operations for schema %s: %v", schemaDisplay(schema), err))
		n = 0
	}
	total += n
	m, err := queue.ReclaimOwnProcessingTasks(ctx, p.Pool, table, p.WorkerID, p.recoveryMaxRetries(), &claimedBefore)
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Worker %s failed to recover tasks for schema %s: %v", p.WorkerID, schemaDisplay(schema), err))
		return total
	}
	total += m
	reconcileStarted := clock.MonoNow()
	candidates, r, err := queue.ReconcileOrphanedParentsCounted(ctx, p.Pool, table)
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Worker %s failed to reconcile orphaned parents in schema %s: %v", p.WorkerID, schemaDisplay(schema), err))
		return total
	}
	level := slog.LevelDebug
	if candidates > 0 {
		level = slog.LevelInfo
	}
	slog.Log(ctx, level, fmt.Sprintf("Worker %s batch parent recovery in schema %s: candidates=%d, reconciled=%d, elapsed=%.3fs",
		p.WorkerID, schemaDisplay(schema), candidates, r, clock.Since(reconcileStarted).Seconds()))
	if r > 0 {
		slog.WarnContext(ctx, fmt.Sprintf("Worker %s reconciled %d stranded batch_retain parent(s) in schema %s", p.WorkerID, r, schemaDisplay(schema)))
	}
	return total
}

// Shutdown begins the shutdown if Run's context has not, waits for the running tasks until
// timeout has passed since it began, cancels the rest and waits up to 5 s for them, stops the
// startup recovery, then hands back every row this worker still holds.
func (p *Poller) Shutdown(timeout time.Duration) {
	slog.Info(fmt.Sprintf("Worker %s initiating graceful shutdown", p.WorkerID))
	started := p.BeginShutdown()
	drained := false
	for clock.Since(started) < timeout {
		p.mu.Lock()
		inFlight := p.inFlight
		p.mu.Unlock()
		if inFlight == 0 {
			slog.Info(fmt.Sprintf("Worker %s graceful shutdown complete", p.WorkerID))
			drained = true
			break
		}
		slog.Info(fmt.Sprintf("Worker %s waiting for %d in-flight tasks", p.WorkerID, inFlight))
		wait(context.Background(), p.slotFreed, shutdownPollInterval)
	}
	if !drained {
		slog.Warn(fmt.Sprintf("Worker %s shutdown timeout after %ss, cancelling remaining tasks", p.WorkerID, pyfmt.FloatRepr(timeout.Seconds())))
		if p.cancelTask != nil {
			p.cancelTask()
			waitTimeout(&p.tasks, cancelDrainTimeout)
		}
	}
	waitTimeout(&p.recovery, cancelDrainTimeout)
	if n := p.releaseOwnTasks(); n > 0 {
		slog.Warn(fmt.Sprintf("Worker %s returned %d in-flight operations to 'pending'", p.WorkerID, n))
	}
}

// releaseOwnTasks hands back this worker's processing rows, without a cutoff, in the schemas it
// claimed in; nothing when it never claimed. Only a self-exit (exitSelf) spends a retry on them.
func (p *Poller) releaseOwnTasks() int {
	p.mu.Lock()
	schemas := slices.Sorted(maps.Keys(p.claimed))
	p.mu.Unlock()
	total := 0
	for _, schema := range schemas {
		var n int
		var err error
		if p.selfExit.Load() {
			n, err = queue.ReclaimOwnProcessingTasks(context.Background(), p.Pool, table(schema), p.WorkerID, p.recoveryMaxRetries(), nil)
		} else {
			n, err = queue.ReleaseOwnProcessingTasks(context.Background(), p.Pool, table(schema), p.WorkerID)
		}
		if err != nil {
			slog.Warn(fmt.Sprintf("Worker %s failed to release tasks for schema %s: %v", p.WorkerID, schemaDisplay(schema), err))
			continue
		}
		total += n
	}
	return total
}

func waitTimeout(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}
