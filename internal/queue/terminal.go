package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const maxErrorMessage = 5000

func truncate(s string) string {
	r := []rune(s)
	if len(r) > maxErrorMessage {
		return string(r[:maxErrorMessage])
	}
	return s
}

// MarkCompletedSQL completes a processing operation of table: $1 operation_id.
func MarkCompletedSQL(table string) string {
	return `
                    UPDATE ` + table + `
                    SET status = 'completed', error_message = NULL, completed_at = now(), updated_at = now()
                    WHERE operation_id = $1 AND status = 'processing'
                    `
}

// MarkFailedSQL fails an operation of table that is not cancelled: $1 operation_id, $2 message.
func MarkFailedSQL(table string) string {
	return `
                    UPDATE ` + table + `
                    SET status = 'failed', error_message = $2, completed_at = now(), updated_at = now()
                    WHERE operation_id = $1 AND status <> 'cancelled'
                    `
}

// ScheduleRetrySQL puts an operation of table that is not cancelled back to pending, counting a
// retry: $1 operation_id, $2 next_retry_at, $3 message, $4 metadata merged into result_metadata.
func ScheduleRetrySQL(table string) string {
	return `
                UPDATE ` + table + `
                SET status = 'pending', next_retry_at = $2, worker_id = NULL, claimed_at = NULL,
                    retry_count = retry_count + 1, error_message = $3, updated_at = now(),
                    result_metadata = COALESCE(result_metadata, '{}'::jsonb) || $4::jsonb
                WHERE operation_id = $1 AND status <> 'cancelled'
                `
}

// DeferSQL puts an operation of table that is not cancelled back to pending without counting a
// retry: $1 operation_id, $2 next_retry_at, $3 metadata merged into result_metadata.
func DeferSQL(table string) string {
	return `
                UPDATE ` + table + `
                SET status = 'pending', next_retry_at = $2, worker_id = NULL, claimed_at = NULL,
                    updated_at = now(),
                    result_metadata = COALESCE(result_metadata, '{}'::jsonb) || $3::jsonb
                WHERE operation_id = $1 AND status <> 'cancelled'
                `
}

// OperationsTableProbeSQL reads nothing from table; it fails only when table cannot be reached.
func OperationsTableProbeSQL(table string) string {
	return "SELECT 1 FROM " + table + " WHERE 1 = 0"
}

// ProbeOperationsTable runs OperationsTableProbeSQL.
func ProbeOperationsTable(ctx context.Context, p *pool.Pool, table string) error {
	c, err := p.Acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	var one int
	err = c.QueryRow(ctx, OperationsTableProbeSQL(table)).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

// MarkCompleted completes a processing operation of table and rolls its parent up.
func MarkCompleted(ctx context.Context, p *pool.Pool, table, operationID string) error {
	c, err := p.Acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	return c.Transaction(ctx, func(ctx context.Context) error {
		tag, err := c.Exec(ctx, MarkCompletedSQL(table), operationID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			operations.WorkerUpdateParent(ctx, table, c.Conn, operationID)
		}
		return nil
	})
}

// MarkFailed fails an operation of table that is not cancelled and rolls its parent up; the
// message is cut to 5000 characters.
func MarkFailed(ctx context.Context, p *pool.Pool, table, operationID, errorMessage string) error {
	errorMessage = truncate(errorMessage)
	c, err := p.Acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	return c.Transaction(ctx, func(ctx context.Context) error {
		tag, err := c.Exec(ctx, MarkFailedSQL(table), operationID, errorMessage)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			slog.InfoContext(ctx, fmt.Sprintf("Operation %s was cancelled or deleted, skipping mark-failed", operationID))
			return nil
		}
		operations.WorkerUpdateParent(ctx, table, c.Conn, operationID)
		return nil
	})
}

func metadataJSON(m *pyjson.OrderedMap) (string, error) {
	return pyjson.Dumps(m, pyjson.Options{EnsureASCII: true})
}

// ScheduleRetry puts an operation of table that is not cancelled back to pending until retryAt,
// counting a retry and keeping the error as result_metadata.last_retry_error.
func ScheduleRetry(ctx context.Context, p *pool.Pool, table, operationID string, retryAt time.Time, errorMessage string) error {
	errorMessage = truncate(errorMessage)
	md := pyjson.NewOrderedMap()
	md.Set("last_retry_error", errorMessage)
	mdText, err := metadataJSON(md)
	if err != nil {
		return err
	}
	c, err := p.Acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	tag, err := c.Exec(ctx, ScheduleRetrySQL(table), operationID, retryAt, errorMessage, mdText)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		slog.InfoContext(ctx, fmt.Sprintf("Task %s was cancelled or deleted, not scheduling a retry", operationID))
		return nil
	}
	slog.WarnContext(ctx, fmt.Sprintf("Task %s scheduled for retry at %s: %s", operationID, retryAt, errorMessage))
	return nil
}

// Defer puts an operation of table that is not cancelled back to pending until execAt without
// counting a retry, merging metadata (nil: none) into result_metadata.
func Defer(ctx context.Context, p *pool.Pool, table, operationID string, execAt time.Time, reason string, metadata *pyjson.OrderedMap) error {
	if metadata == nil {
		metadata = pyjson.NewOrderedMap()
	}
	mdText, err := metadataJSON(metadata)
	if err != nil {
		return err
	}
	c, err := p.Acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	tag, err := c.Exec(ctx, DeferSQL(table), operationID, execAt, mdText)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		slog.InfoContext(ctx, fmt.Sprintf("Task %s was cancelled or deleted, not deferring", operationID))
		return nil
	}
	slog.InfoContext(ctx, fmt.Sprintf("Task %s deferred until %s: %s", operationID, execAt, reason))
	return nil
}

// DeferCountSQL reads the result_metadata counter key of one operation of table.
func DeferCountSQL(table, key string) string {
	return "SELECT result_metadata->>'" + key + "' FROM " + table + " WHERE operation_id = $1"
}

// DeferCount is result_metadata[key] of an operation of table as int(value or 0).
func DeferCount(ctx context.Context, p *pool.Pool, table, operationID, key string) (int, error) {
	c, err := p.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer c.Release()
	var v *string
	if err := c.QueryRow(ctx, DeferCountSQL(table, key), operationID).Scan(&v); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil
		}
		return 0, err
	}
	if v == nil || *v == "" {
		return 0, nil
	}
	return strconv.Atoi(strings.TrimSpace(*v))
}
