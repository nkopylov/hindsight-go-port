package worker

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

const (
	terminalWriteDeadline   = 300 * time.Second
	terminalWriteMaxBackoff = 30 * time.Second
)

var missingRelationSQLStates = map[string]bool{"42P01": true, "3F000": true}

const missingRelationMarker = "ORA-00942"

// isMissingRelation reports whether err, or anything it wraps, says a table or schema does not exist.
func isMissingRelation(err error) bool {
	return pyerrors.Walk(err, func(link error) bool {
		if pg, ok := link.(*pgconn.PgError); ok && missingRelationSQLStates[pg.Code] {
			return true
		}
		return strings.Contains(pyerrors.StrOf(link), missingRelationMarker)
	})
}

// operationsTableDropped reports whether the task's own operations table is gone: a missing
// relation in err confirmed by a probe of that table. A probe failing otherwise proves nothing.
func (p *Poller) operationsTableDropped(ctx context.Context, t *Task, err error) bool {
	if t.Schema == "" || !isMissingRelation(err) {
		return false
	}
	probe := queue.ProbeOperationsTable(ctx, p.Pool, fq.TableExplicit("async_operations", t.Schema))
	return probe != nil && isMissingRelation(probe)
}

// exitSelf shuts the process down through the same path as kill; the release that follows
// spends a retry, as crash recovery would.
func (p *Poller) exitSelf() {
	p.selfExit.Store(true)
	if p.exitProcess != nil {
		p.exitProcess()
		return
	}
	sigtermSelf()
}

func sigtermSelf() {
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		slog.Error(fmt.Sprintf("Could not signal worker shutdown: %v", err))
	}
}

// writeTerminal applies write to every operation of t, retrying with backoff until it lands, and
// reports whether it did. A dropped operations table drops the task. Past the deadline the process
// is sent SIGTERM so that recovery on restart hands the rows back. A cancelled ctx writes nothing.
func (p *Poller) writeTerminal(ctx context.Context, t *Task, status string, write func(id string) error) bool {
	monoNow, sleep := p.monoNow, p.sleep
	if monoNow == nil {
		monoNow = clock.MonoNow
	}
	if sleep == nil {
		sleep = func(ctx context.Context, d time.Duration) { wait(ctx, nil, d) }
	}
	deadline := monoNow().Add(terminalWriteDeadline)
	delay := time.Second
	for {
		err := func() error {
			for _, id := range t.AllOperationIDs() {
				if err := write(id); err != nil {
					return err
				}
			}
			return nil
		}()
		if err == nil {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		if p.operationsTableDropped(ctx, t, err) {
			slog.WarnContext(ctx, fmt.Sprintf("Not marking task %s %s: schema %s no longer has an operations table "+
				"(dropped while the task ran); dropping the task", t.OperationID, status, t.Schema))
			return false
		}
		if monoNow().Add(delay).After(deadline) {
			slog.ErrorContext(ctx, fmt.Sprintf("Could not mark task %s %s for %.0fs (%s); shutting worker %s down so the task is recovered on restart",
				t.OperationID, status, terminalWriteDeadline.Seconds(), FormatTaskError(err), p.WorkerID))
			p.exitSelf()
			return false
		}
		slog.WarnContext(ctx, fmt.Sprintf("Could not mark task %s %s (%s); retrying in %.0fs", t.OperationID, status, FormatTaskError(err), delay.Seconds()))
		sleep(ctx, delay)
		if ctx.Err() != nil {
			return false
		}
		delay = min(delay*2, terminalWriteMaxBackoff)
	}
}
