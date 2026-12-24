package operations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

func parseID(operationID string) (uuid.UUID, error) {
	u, ok := ParseUUID(operationID)
	if !ok {
		if h := uuidDigits(operationID); utf8.RuneCountInString(h) == 32 {
			return u, &engine.ErrValue{Msg: "invalid literal for int() with base 16: " + pyval.Repr(h)}
		}
		return u, &engine.ErrValue{Msg: "badly formed hexadecimal UUID string"}
	}
	return u, nil
}

// Cancel marks a pending or processing operation cancelled and then, best-effort, finalizes its
// batch parent if this was the last outstanding child. A running task is not interrupted.
func (s *Service) Cancel(ctx context.Context, rc *engine.RequestContext, bankID, operationID string) (string, error) {
	ctx, err := s.e.BankWide(ctx, rc, "cancel the bank's operations", bankID, plugin.CancelOperation)
	if err != nil {
		return "", err
	}
	u, err := parseID(operationID)
	if err != nil {
		return "", err
	}
	id := u.String()
	c, err := s.acquire(ctx)
	if err != nil {
		return "", err
	}
	defer c.Release()
	table := s.table(ctx)
	var rowBank, status string
	err = c.QueryRow(ctx, "SELECT bank_id, status FROM "+table+" WHERE operation_id = $1 AND bank_id = $2", id, bankID).Scan(&rowBank, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", notFound(operationID, bankID)
	}
	if err != nil {
		return "", err
	}
	if status != "pending" && status != "processing" {
		return "", conflict(fmt.Sprintf("Operation %s cannot be cancelled: status is '%s', only 'pending' and 'processing' operations can be cancelled", operationID, status))
	}
	var updated string
	err = c.QueryRow(ctx, "UPDATE "+table+" SET status = 'cancelled', updated_at = now() "+
		"WHERE operation_id = $1 AND status IN ('pending', 'processing') RETURNING status", id).Scan(&updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", conflict(fmt.Sprintf("Operation %s cannot be cancelled: it reached a terminal state concurrently", operationID))
	}
	if err != nil {
		return "", err
	}
	if err := c.Transaction(ctx, func(ctx context.Context) error {
		return MaybeUpdateParent(ctx, s.e.Names, c.Conn, u)
	}); err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Failed to roll cancellation of %s up to its parent: %v", operationID, err))
	}
	return fmt.Sprintf("Operation %s cancelled", operationID), nil
}

const retryReset = `SET status = 'pending',
                    error_message = NULL,
                    completed_at = NULL,
                    next_retry_at = NULL,
                    worker_id = NULL,
                    claimed_at = NULL,
                    retry_count = 0,
                    updated_at = NOW()`

// Retry re-queues a failed or cancelled operation, or runs a deferred one now. A batch_retain
// parent re-queues its failed and cancelled children and is revived while any child is not
// completed.
func (s *Service) Retry(ctx context.Context, rc *engine.RequestContext, bankID, operationID string) (string, error) {
	ctx, err := s.e.BankWide(ctx, rc, "retry the bank's operations", bankID, plugin.RetryOperation)
	if err != nil {
		return "", err
	}
	u, err := parseID(operationID)
	if err != nil {
		return "", err
	}
	id := u.String()
	c, err := s.acquire(ctx)
	if err != nil {
		return "", err
	}
	defer c.Release()
	table := s.table(ctx)
	queued := fmt.Sprintf("Operation %s queued for retry", operationID)
	var got string
	err = c.QueryRow(ctx, `
                UPDATE `+table+`
                `+retryReset+`
                WHERE operation_id = $1
                  AND bank_id = $2
                  AND (
                      status IN ('failed', 'cancelled')
                      -- Deferred (e.g. parked until a provider-reported quota
                      -- reset): retrying runs it now instead of waiting it out.
                      OR (status = 'pending' AND next_retry_at > NOW())
                  )
                  -- A row without a task has nothing for a worker to run: a batch_retain
                  -- parent (handled below) or a restored record (refused below).
                  AND task_payload IS NOT NULL
                RETURNING operation_id
                `, id, bankID).Scan(&got)
	if err == nil {
		return queued, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	var status, opType string
	var payload *string
	err = c.QueryRow(ctx, "SELECT status, operation_type, task_payload FROM "+table+" "+
		"WHERE operation_id = $1 AND bank_id = $2", id, bankID).Scan(&status, &opType, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", notFound(operationID, bankID)
	}
	if err != nil {
		return "", err
	}
	if opType == "batch_retain" && payload == nil {
		filter, err := childFilter(operationID)
		if err != nil {
			return "", err
		}
		if _, err := c.Exec(ctx, `
                        UPDATE `+table+`
                        `+retryReset+`
                        WHERE bank_id = $1
                          AND result_metadata::jsonb @> $2::jsonb
                          AND task_payload IS NOT NULL
                          AND (
                              status IN ('failed', 'cancelled')
                              OR (status = 'pending' AND next_retry_at > NOW())
                          )
                        `, bankID, filter); err != nil {
			return "", err
		}
		err = c.QueryRow(ctx, `
                        UPDATE `+table+`
                        `+retryReset+`
                        WHERE operation_id = $1
                          AND bank_id = $2
                          AND EXISTS (
                              SELECT 1 FROM `+table+` child
                              WHERE child.bank_id = $2
                                AND child.result_metadata::jsonb @> $3::jsonb
                                AND child.status <> 'completed'
                                AND child.task_payload IS NOT NULL
                          )
                        RETURNING operation_id
                        `, id, bankID, filter).Scan(&got)
		if err == nil {
			return queued, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
		return "", conflict(fmt.Sprintf("Operation %s is a batch_retain parent with no incomplete sub-batches "+
			"to retry (its children have all completed, or it has none). Resubmit the source "+
			"documents to re-ingest them, then delete this record via "+
			"DELETE /operations/%s/delete.", operationID, operationID))
	}
	if payload == nil {
		return "", conflict(fmt.Sprintf("Operation %s has no task to re-run (restored operations keep their "+
			"record only). Resubmit the work to run it again.", operationID))
	}
	return "", conflict(fmt.Sprintf("Operation %s cannot be retried: status is '%s', expected 'failed', 'cancelled' or deferred", operationID, status))
}

// Delete removes a failed, cancelled or completed operation.
func (s *Service) Delete(ctx context.Context, rc *engine.RequestContext, bankID, operationID string) (string, error) {
	ctx, err := s.e.BankWide(ctx, rc, "delete the bank's operations", bankID, plugin.DeleteOperation)
	if err != nil {
		return "", err
	}
	u, err := parseID(operationID)
	if err != nil {
		return "", err
	}
	id := u.String()
	c, err := s.acquire(ctx)
	if err != nil {
		return "", err
	}
	defer c.Release()
	table := s.table(ctx)
	var got string
	var md *string
	err = c.QueryRow(ctx, `DELETE FROM `+table+`
                    WHERE operation_id = $1 AND bank_id = $2
                      AND status IN ('failed', 'cancelled', 'completed')
                    RETURNING operation_id, result_metadata`, id, bankID).Scan(&got, &md)
	if err == nil {
		c.Release()
		s.deleteExportArchive(ctx, md)
		return fmt.Sprintf("Operation %s deleted", operationID), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	var status string
	err = c.QueryRow(ctx, "SELECT status FROM "+table+" WHERE operation_id = $1 AND bank_id = $2", id, bankID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", notFound(operationID, bankID)
	}
	if err != nil {
		return "", err
	}
	return "", conflict(fmt.Sprintf("Operation %s cannot be deleted: status is '%s', expected 'failed', 'cancelled' or 'completed'", operationID, status))
}

// deleteExportArchive removes the archive a deleted export operation stored: its row was the
// only handle on it.
func (s *Service) deleteExportArchive(ctx context.Context, metadata *string) {
	var md struct {
		StorageKey any `json:"storage_key"`
	}
	if metadata == nil || json.Unmarshal([]byte(*metadata), &md) != nil {
		return
	}
	if key, _ := md.StorageKey.(string); key != "" {
		if err := s.e.Files.Delete(ctx, key); err != nil {
			slog.WarnContext(ctx, "Failed to delete export archive "+key, "error", err)
		}
	}
}
