//go:build hsstress

package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nkopylov/hindsight-go-port/internal/queue"
	"github.com/nkopylov/hindsight-go-port/internal/worker"
)

// The hsstress build (G4.8) adds two env knobs: HSSTRESS_GO_CLAIM=executable claims every type this
// worker executes (the ported ones plus consolidation), and HSSTRESS_EXEC_LOG_URL records each
// execution interval in harness._exec_log.
func init() { stressHook = hsstressHook }

func hsstressHook(x *worker.Executor, allow *queue.Allow) (*queue.Allow, func(context.Context, *worker.Task) error) {
	if os.Getenv("HSSTRESS_GO_CLAIM") == "executable" {
		a := worker.PortedOnly()
		if x.Consolidation != nil && !slices.Contains(a.OperationTypes, "consolidation") {
			a.OperationTypes = append(a.OperationTypes, "consolidation")
		}
		allow = a
	}
	url := os.Getenv("HSSTRESS_EXEC_LOG_URL")
	if url == "" {
		return allow, x.Execute
	}
	l := &execLog{url: url, worker: os.Getenv("HSSTRESS_WORKER"), pid: os.Getpid()}
	return allow, func(ctx context.Context, t *worker.Task) error {
		seq := l.start(t)
		err := x.Execute(ctx, t)
		l.end(seq, err)
		return err
	}
}

type execLog struct {
	url    string
	worker string
	pid    int
	once   sync.Once
	pool   *pgxpool.Pool
}

func (l *execLog) db() *pgxpool.Pool {
	l.once.Do(func() {
		p, err := pgxpool.New(context.Background(), l.url)
		if err != nil {
			slog.Error(fmt.Sprintf("hsstress exec log: %v", err))
			return
		}
		l.pool = p
	})
	return l.pool
}

func (l *execLog) start(t *worker.Task) int64 {
	db := l.db()
	if db == nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var seq int64
	err := db.QueryRow(ctx, `INSERT INTO harness._exec_log (operation_ids, operation_type, worker_id, pid, side, started_at)
		VALUES ($1::uuid[], $2, $3, $4, 'go', clock_timestamp()) RETURNING seq`,
		t.AllOperationIDs(), t.OperationType, l.worker, l.pid).Scan(&seq)
	if err != nil {
		slog.Error(fmt.Sprintf("hsstress exec log start: %v", err))
	}
	return seq
}

func (l *execLog) end(seq int64, runErr error) {
	if seq == 0 {
		return
	}
	outcome := "ok"
	if runErr != nil {
		outcome = "error"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := l.db().Exec(ctx, `UPDATE harness._exec_log SET ended_at = clock_timestamp(), outcome = $2 WHERE seq = $1`,
		seq, outcome); err != nil {
		slog.Error(fmt.Sprintf("hsstress exec log end: %v", err))
	}
}
