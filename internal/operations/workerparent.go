package operations

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

// WorkerUpdateParent is the worker's parent rollup, run in the transaction of a terminal write to
// a child of table: once every sibling is terminal, a failure fails the parent with the summarised
// child error, a cancellation cancels it, else it completes (without the outcome aggregate the
// engine's rollup writes). Errors are logged, never returned.
func WorkerUpdateParent(ctx context.Context, table string, c *tx.Conn, childID string) {
	if err := workerUpdateParent(ctx, table, c, childID); err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Failed to update parent operation for child %s: %v", childID, err))
	}
}

func workerUpdateParent(ctx context.Context, table string, c *tx.Conn, childID string) error {
	child, err := uuid.Parse(childID)
	if err != nil {
		return err
	}
	var mdText *string
	var bankID string
	err = c.QueryRow(ctx, "SELECT result_metadata, bank_id FROM "+table+" WHERE operation_id = $1", child.String()).Scan(&mdText, &bankID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	text := ""
	if mdText != nil {
		text = *mdText
	}
	md, err := parseMetadata(text)
	if err != nil {
		return err
	}
	parentID, parentUUID, ok, err := parentOf(md)
	if err != nil || !ok {
		return err
	}
	var locked uuid.UUID
	err = c.QueryRow(ctx, "SELECT operation_id FROM "+table+" WHERE operation_id = $1 AND bank_id = $2 "+
		"AND status <> 'cancelled' FOR UPDATE", parentUUID.String(), bankID).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	filter, err := childFilter(parentID)
	if err != nil {
		return err
	}
	rows, err := c.Query(ctx, `
                SELECT status, error_message FROM `+table+`
                WHERE bank_id = $1
                  AND result_metadata::jsonb @> $2::jsonb
                `, bankID, filter)
	if err != nil {
		return err
	}
	var siblings []Sibling
	for rows.Next() {
		var s Sibling
		if err := rows.Scan(&s.Status, &s.ErrorMessage); err != nil {
			rows.Close()
			return err
		}
		siblings = append(siblings, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(siblings) == 0 {
		return nil
	}
	anyFailed, anyCancelled := false, false
	for _, s := range siblings {
		switch s.Status {
		case "failed":
			anyFailed = true
		case "cancelled":
			anyCancelled = true
		case "completed":
		default:
			return nil
		}
	}
	status := "completed"
	switch {
	case anyFailed:
		status = "failed"
		_, err = c.Exec(ctx, `
                    UPDATE `+table+`
                    SET status = 'failed', error_message = $2, updated_at = now(), completed_at = now()
                    WHERE operation_id = $1
                    `, parentUUID.String(), SummariseChildErrorMessages(siblings))
	case anyCancelled:
		status = "cancelled"
		_, err = c.Exec(ctx, `
                    UPDATE `+table+`
                    SET status = 'cancelled', updated_at = now()
                    WHERE operation_id = $1
                    `, parentUUID.String())
	default:
		_, err = c.Exec(ctx, `
                    UPDATE `+table+`
                    SET status = 'completed', error_message = NULL, updated_at = now(), completed_at = now()
                    WHERE operation_id = $1
                    `, parentUUID.String())
	}
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, fmt.Sprintf("Poller updated parent operation %s to %s (all siblings done)", parentID, status))
	return nil
}
