package operations

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// maxErrorMessage bounds a failed operation's error_message, in characters.
const maxErrorMessage = 5000

func acquire(ctx context.Context, e *engine.Engine) (*pool.Conn, error) {
	return e.Pool.AcquireWithRetry(ctx, time.Duration(e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

func operationUUID(operationID string) (uuid.UUID, error) {
	id, ok := ParseUUID(operationID)
	if !ok {
		return uuid.UUID{}, pyval.ValueError("badly formed hexadecimal UUID string")
	}
	return id, nil
}

// CheckOpAlive reports whether the operation still exists and is not cancelled. A failed read
// counts as alive, so a database error never aborts the work.
func CheckOpAlive(ctx context.Context, e *engine.Engine, operationID string) bool {
	alive, err := checkOpAlive(ctx, e, operationID)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Failed to check operation liveness %s: %v", operationID, err))
		return true
	}
	return alive
}

func checkOpAlive(ctx context.Context, e *engine.Engine, operationID string) (bool, error) {
	c, err := acquire(ctx, e)
	if err != nil {
		return false, err
	}
	defer c.Release()
	id, err := operationUUID(operationID)
	if err != nil {
		return false, err
	}
	var status string
	err = c.QueryRow(ctx, "SELECT status FROM "+e.Names.Table(ctx, "async_operations")+" WHERE operation_id = $1", id.String()).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return status != "cancelled", nil
}

// MarkFailed marks a pending or processing operation failed with the message and traceback,
// then finalizes its parent once every sibling is terminal, all in one transaction. A cancelled
// operation stays cancelled. Errors are logged, never returned.
func MarkFailed(ctx context.Context, e *engine.Engine, operationID, errorMessage, errorTraceback string) {
	if err := markFailed(ctx, e, operationID, errorMessage, errorTraceback); err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Failed to mark operation as failed %s: %v", operationID, err))
	}
}

func markFailed(ctx context.Context, e *engine.Engine, operationID, errorMessage, errorTraceback string) error {
	full := errorMessage + "\n\nTraceback:\n" + errorTraceback
	truncated := prefixRunes(full, maxErrorMessage)
	c, err := acquire(ctx, e)
	if err != nil {
		return err
	}
	defer c.Release()
	table := e.Names.Table(ctx, "async_operations")
	return c.Transaction(ctx, func(ctx context.Context) error {
		id, err := operationUUID(operationID)
		if err != nil {
			return err
		}
		var got string
		err = c.QueryRow(ctx, `
                        UPDATE `+table+`
                        SET status = 'failed', error_message = $2, updated_at = NOW(), completed_at = NOW()
                        WHERE operation_id = $1 AND status <> 'cancelled'
                        RETURNING operation_id
                        `, id.String(), truncated).Scan(&got)
		if errors.Is(err, pgx.ErrNoRows) {
			slog.InfoContext(ctx, fmt.Sprintf("Operation %s was cancelled or no longer exists (bank deleted), skipping mark-failed", operationID))
			return nil
		}
		if err != nil {
			return err
		}
		slog.InfoContext(ctx, "Marked async operation as failed: "+operationID)
		return MaybeUpdateParent(ctx, e.Names, c.Conn, id)
	})
}

// MarkCompleted marks a pending or processing operation completed and finalizes its parent once
// every sibling is terminal, in one transaction. With HINDSIGHT_API_FAIL_ON_EXTRACTION_ERRORS on,
// an operation whose result_metadata counts extraction errors is marked failed instead. A
// terminal operation is left as it is. Errors are logged, never returned.
func MarkCompleted(ctx context.Context, e *engine.Engine, operationID string) {
	if err := markCompleted(ctx, e, operationID); err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Failed to mark operation as completed %s: %v", operationID, err))
	}
}

func markCompleted(ctx context.Context, e *engine.Engine, operationID string) error {
	c, err := acquire(ctx, e)
	if err != nil {
		return err
	}
	defer c.Release()
	table := e.Names.Table(ctx, "async_operations")
	return c.Transaction(ctx, func(ctx context.Context) error {
		id, err := operationUUID(operationID)
		if err != nil {
			return err
		}
		var mdText string
		var errorsCount int64
		err = c.QueryRow(ctx, "SELECT result_metadata FROM "+table+" WHERE operation_id = $1", id.String()).Scan(&mdText)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return err
		default:
			md, err := parseMetadata(mdText)
			if err != nil {
				return err
			}
			if errorsCount, err = pyInt(orZero(get(md, "extraction_errors_count"))); err != nil {
				return err
			}
		}
		var got string
		if e.Config.Static.FailOnExtractionErrors && errorsCount > 0 {
			msg := fmt.Sprintf("Retain completed with %d fact extraction error(s); "+
				"marked failed because HINDSIGHT_API_FAIL_ON_EXTRACTION_ERRORS is enabled. "+
				"See result_metadata.extraction_errors_sample for details.", errorsCount)
			err = c.QueryRow(ctx, `
                            UPDATE `+table+`
                            SET status = 'failed', error_message = $2, updated_at = NOW(), completed_at = NOW()
                            WHERE operation_id = $1 AND status NOT IN ('completed', 'failed', 'cancelled')
                            RETURNING operation_id
                            `, id.String(), msg).Scan(&got)
			if errors.Is(err, pgx.ErrNoRows) {
				slog.InfoContext(ctx, fmt.Sprintf("Operation %s already terminal or deleted, skipping mark-failed", operationID))
				return nil
			}
			if err != nil {
				return err
			}
			slog.WarnContext(ctx, fmt.Sprintf("Marked async operation as failed due to %d extraction error(s): %s", errorsCount, operationID))
			return MaybeUpdateParent(ctx, e.Names, c.Conn, id)
		}
		err = c.QueryRow(ctx, `
                        UPDATE `+table+`
                        SET status = 'completed', error_message = NULL, updated_at = NOW(), completed_at = NOW()
                        WHERE operation_id = $1 AND status NOT IN ('completed', 'failed', 'cancelled')
                        RETURNING operation_id
                        `, id.String()).Scan(&got)
		if errors.Is(err, pgx.ErrNoRows) {
			slog.InfoContext(ctx, fmt.Sprintf("Operation %s already terminal or deleted, skipping mark-completed", operationID))
			return nil
		}
		if err != nil {
			return err
		}
		slog.InfoContext(ctx, "Marked async operation as completed: "+operationID)
		return MaybeUpdateParent(ctx, e.Names, c.Conn, id)
	})
}

// WriteRetainOutcomeMetadata merges a finished retain's outcome (the unit count and the
// extraction errors its result_metadata already records) into the operation's result_metadata.
// An empty operationID is a no-op; errors are logged, never returned.
func WriteRetainOutcomeMetadata(ctx context.Context, e *engine.Engine, operationID string, unitIDs [][]string) {
	if operationID == "" {
		return
	}
	if err := writeRetainOutcomeMetadata(ctx, e, operationID, unitIDs); err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Failed to write retain outcome metadata for %s: %v", operationID, err))
	}
}

func writeRetainOutcomeMetadata(ctx context.Context, e *engine.Engine, operationID string, unitIDs [][]string) error {
	var n int64
	for _, g := range unitIDs {
		n += int64(len(g))
	}
	c, err := acquire(ctx, e)
	if err != nil {
		return err
	}
	defer c.Release()
	table := e.Names.Table(ctx, "async_operations")
	id, err := operationUUID(operationID)
	if err != nil {
		return err
	}
	var mdText string
	err = c.QueryRow(ctx, "SELECT result_metadata FROM "+table+" WHERE operation_id = $1", id.String()).Scan(&mdText)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	md, err := parseMetadata(mdText)
	if err != nil {
		return err
	}
	var ee RetainExtractionErrors
	if err := ee.MergeMetadata(md); err != nil {
		return err
	}
	out := RetainOutcomeMetadata{UnitIDsCount: n, ExtractionErrorsCount: ee.Count, ExtractionErrorsSample: ee.Sample}
	text, err := pyjson.Dumps(out.ToMap(), pyjson.Options{EnsureASCII: true})
	if err != nil {
		return err
	}
	_, err = c.Exec(ctx, `
                    UPDATE `+table+`
                    SET result_metadata = COALESCE(result_metadata, '{}'::jsonb) || $2::jsonb,
                        updated_at = now()
                    WHERE operation_id = $1
                    `, id.String(), text)
	return err
}
