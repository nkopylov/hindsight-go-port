package admin

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// DecommissionWorker returns the processing tasks of workerID to pending and counts them.
func DecommissionWorker(ctx context.Context, conn *pgx.Conn, workerID, schema string) (int, error) {
	rows, err := conn.Query(ctx, fmt.Sprintf(`
            UPDATE %s
            SET status = 'pending', worker_id = NULL, claimed_at = NULL, updated_at = now()
            WHERE worker_id = $1 AND status = 'processing'
            RETURNING operation_id
            `, storeTable(schema, "async_operations")), workerID)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[pgtype.UUID])
	return len(ids), err
}

// Released is one task DecommissionAllWorkers returned to pending.
type Released struct {
	OperationID   pgtype.UUID
	WorkerID      *string
	OperationType string
}

// DecommissionAllWorkers returns every processing task to pending.
func DecommissionAllWorkers(ctx context.Context, conn *pgx.Conn, schema string) ([]Released, error) {
	rows, err := conn.Query(ctx, fmt.Sprintf(`
            UPDATE %s
            SET status = 'pending', worker_id = NULL, claimed_at = NULL, updated_at = now()
            WHERE status = 'processing'
            RETURNING operation_id, worker_id, operation_type
            `, storeTable(schema, "async_operations")))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Released, error) {
		var x Released
		err := r.Scan(&x.OperationID, &x.WorkerID, &x.OperationType)
		return x, err
	})
}

// Processing is one row of WorkerStatus.
type Processing struct {
	WorkerID      *string
	OperationID   pgtype.UUID
	OperationType string
	BankID        string
	ClaimedAt     *time.Time
	UpdatedAt     time.Time
	RunningFor    pgtype.Interval
	LastUpdateAgo pgtype.Interval
}

// WorkerStatus lists the processing tasks by worker, then claim time.
func WorkerStatus(ctx context.Context, conn *pgx.Conn, schema string) ([]Processing, error) {
	rows, err := conn.Query(ctx, fmt.Sprintf(`
            SELECT worker_id, operation_id, operation_type, bank_id,
                   claimed_at, updated_at,
                   now() - claimed_at AS running_for,
                   now() - updated_at AS last_update_ago
            FROM %s
            WHERE status = 'processing'
            ORDER BY worker_id, claimed_at
            `, storeTable(schema, "async_operations")))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Processing, error) {
		var p Processing
		err := r.Scan(&p.WorkerID, &p.OperationID, &p.OperationType, &p.BankID, &p.ClaimedAt, &p.UpdatedAt, &p.RunningFor, &p.LastUpdateAgo)
		return p, err
	})
}

// Timedelta formats an interval as "[N day[s], ]H:MM:SS[.ffffff]" with days floored (a month counts
// 30 days); "None" for NULL.
func Timedelta(iv pgtype.Interval) string {
	if !iv.Valid {
		return "None"
	}
	const dayUS = int64(86400_000_000)
	total := (int64(iv.Months)*30+int64(iv.Days))*dayUS + iv.Microseconds
	days := total / dayUS
	rem := total % dayUS
	if rem < 0 {
		rem += dayUS
		days--
	}
	secs, us := rem/1_000_000, rem%1_000_000
	s := ""
	if days != 0 {
		plural := "s"
		if days == 1 || days == -1 {
			plural = ""
		}
		s = fmt.Sprintf("%d day%s, ", days, plural)
	}
	s += fmt.Sprintf("%d:%02d:%02d", secs/3600, secs/60%60, secs%60)
	if us != 0 {
		s += fmt.Sprintf(".%06d", us)
	}
	return s
}
