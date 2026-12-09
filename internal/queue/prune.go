package queue

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// PruneTerminalOperations deletes up to batchSize terminal operations of table last updated
// before cutoff, oldest first, skipping rows another sweeper holds. A completed or failed child
// stays while its parent exists; a cancelled child goes, cancelling its pending parent first.
// It returns the number of rows deleted; the caller runs it in a transaction.
func PruneTerminalOperations(ctx context.Context, c querier, table string, cutoff time.Time, batchSize int) (int, error) {
	rows, err := c.Query(ctx, `
            SELECT candidate_operation.operation_id
            FROM `+table+` candidate_operation
            WHERE candidate_operation.status IN ('completed', 'failed', 'cancelled')
              AND candidate_operation.updated_at < $1
              AND (
                  candidate_operation.status = 'cancelled'
                  OR NOT EXISTS (
                      SELECT 1
                      FROM `+table+` parent
                      WHERE parent.operation_id = CASE
                          WHEN candidate_operation.result_metadata->>'parent_operation_id'
                              ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                          THEN (candidate_operation.result_metadata->>'parent_operation_id')::uuid
                          ELSE NULL
                      END
                        AND parent.bank_id = candidate_operation.bank_id
                  )
              )
            ORDER BY candidate_operation.updated_at, candidate_operation.operation_id
            LIMIT $2
            FOR UPDATE OF candidate_operation SKIP LOCKED
            `, cutoff, batchSize)
	if err != nil {
		return 0, err
	}
	ids, err := scanIDs(rows)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	if _, err := c.Exec(ctx, `
            UPDATE `+table+` parent
            SET status = 'cancelled',
                updated_at = now(),
                completed_at = COALESCE(parent.completed_at, now()),
                error_message = COALESCE(
                    parent.error_message,
                    'Cancelled because a child operation was cancelled'
                )
            WHERE parent.status = 'pending'
              AND EXISTS (
                  SELECT 1
                  FROM `+table+` candidate_operation
                  WHERE candidate_operation.operation_id = ANY($1)
                    AND candidate_operation.status = 'cancelled'
                    AND candidate_operation.updated_at < $2
                    AND candidate_operation.bank_id = parent.bank_id
                    AND parent.operation_id = CASE
                        WHEN candidate_operation.result_metadata->>'parent_operation_id'
                            ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                        THEN (candidate_operation.result_metadata->>'parent_operation_id')::uuid
                        ELSE NULL
                    END
              )
            `, uuidStrings(ids), cutoff); err != nil {
		return 0, err
	}
	rows, err = c.Query(ctx, `
            DELETE FROM `+table+`
            WHERE operation_id = ANY($1)
              AND status IN ('completed', 'failed', 'cancelled')
              AND updated_at < $2
            RETURNING operation_id
            `, uuidStrings(ids), cutoff)
	if err != nil {
		return 0, err
	}
	deleted, err := scanIDs(rows)
	return len(deleted), err
}

func scanIDs(rows pgx.Rows) ([]uuid.UUID, error) {
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
