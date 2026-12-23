package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// DBNowUTC is the database clock, read when a worker starts.
func DBNowUTC(ctx context.Context, p *pool.Pool) (time.Time, error) {
	c, err := p.Acquire(ctx)
	if err != nil {
		return time.Time{}, err
	}
	defer c.Release()
	var t time.Time
	if err := c.QueryRow(ctx, "SELECT now() AT TIME ZONE 'UTC'").Scan(&t); err != nil {
		return time.Time{}, err
	}
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC), nil
}

// RecoverBatchOperations puts the batch-API operations of table still processing since before
// claimedBefore back to pending and returns how many.
func RecoverBatchOperations(ctx context.Context, p *pool.Pool, table string, claimedBefore time.Time) (int, error) {
	c, err := p.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	rows, err := c.Query(ctx, `
                    SELECT operation_id, task_payload, result_metadata
                    FROM `+table+`
                    WHERE status = 'processing'
                      AND result_metadata ? 'batch_id'
                      AND task_payload IS NOT NULL
                      AND (claimed_at IS NULL OR claimed_at < $1)
                    `, claimedBefore)
	if err != nil {
		c.Release()
		return 0, err
	}
	type batchRow struct {
		id uuid.UUID
		md string
	}
	var found []batchRow
	for rows.Next() {
		var r batchRow
		var payload *string
		if err := rows.Scan(&r.id, &payload, &r.md); err != nil {
			rows.Close()
			c.Release()
			return 0, err
		}
		found = append(found, r)
	}
	rows.Close()
	c.Release()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	recovered := 0
	for _, r := range found {
		id := r.id
		md, err := pyjson.LoadsString(r.md)
		if err != nil {
			return 0, err
		}
		m, ok := md.(*pyjson.OrderedMap)
		if !ok {
			typ := "str"
			if _, ok := md.([]any); ok {
				typ = "list"
			}
			return 0, fmt.Errorf("'%s' object has no attribute 'get'", typ)
		}
		batchID, _ := m.Get("batch_id")
		provider := any("openai")
		if v, ok := m.Get("batch_provider"); ok {
			provider = v
		}
		slog.InfoContext(ctx, fmt.Sprintf("Recovering batch operation: operation_id=%s, batch_id=%s, provider=%s",
			id, pyStr(batchID), pyStr(provider)))
		c, err := p.Acquire(ctx)
		if err != nil {
			return recovered, err
		}
		tag, err := c.Exec(ctx, `
                        UPDATE `+table+`
                        SET status = 'pending', worker_id = NULL, claimed_at = NULL, updated_at = now()
                        WHERE operation_id = $1 AND status = 'processing'
                          AND (claimed_at IS NULL OR claimed_at < $2)
                        `, id.String(), claimedBefore)
		c.Release()
		if err != nil {
			return recovered, err
		}
		if tag.RowsAffected() == 0 {
			continue
		}
		recovered++
		slog.InfoContext(ctx, fmt.Sprintf("Batch operation %s reset to pending for re-processing", id))
	}
	return recovered, nil
}

func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	r, _ := pyfmt.Repr(pyValue(v))
	return r
}

func pyValue(v any) any {
	switch x := v.(type) {
	case *pyjson.OrderedMap:
		d := make(pyfmt.Dict, 0, x.Len())
		for k, e := range x.All() {
			d = append(d, pyfmt.Item{Key: k, Value: pyValue(e)})
		}
		return d
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = pyValue(e)
		}
		return out
	}
	return v
}

// schemaDisplay is the schema of a table name from fq.TableExplicit as the worker logs it:
// quoted, or None for the default schema.
func schemaDisplay(table string) string {
	i := strings.LastIndex(table, `".`)
	if i < 0 {
		return "None"
	}
	return `"` + strings.ReplaceAll(table[1:i], `""`, `"`) + `"`
}

// ReleaseOwnProcessingTasks hands every row of table workerID still holds back to pending without
// touching retry_count, and fails none: a signalled stop is not a task failure. It returns how many.
func ReleaseOwnProcessingTasks(ctx context.Context, p *pool.Pool, table, workerID string) (int, error) {
	c, err := p.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer c.Release()
	tag, err := c.Exec(ctx, `
                    UPDATE `+table+`
                    SET status = 'pending', worker_id = NULL, claimed_at = NULL, updated_at = now()
                    WHERE status = 'processing' AND worker_id = $1
                      AND result_metadata->>'batch_id' IS NULL
                    `, workerID)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// ReclaimOwnProcessingTasks hands the rows of table workerID still holds back to pending, or fails
// them once their retry_count reached maxRetries; a non-nil claimedBefore leaves rows claimed at
// or after it alone. It returns how many went back to pending.
func ReclaimOwnProcessingTasks(ctx context.Context, p *pool.Pool, table, workerID string, maxRetries int, claimedBefore *time.Time) (int, error) {
	cutoff := ""
	args := []any{workerID, maxRetries}
	if claimedBefore != nil {
		cutoff = "AND (claimed_at IS NULL OR claimed_at < $3)"
		args = append(args, *claimedBefore)
	}
	c, err := p.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	tag, err := c.Exec(ctx, `
                UPDATE `+table+`
                SET status = 'pending', worker_id = NULL, claimed_at = NULL,
                    retry_count = COALESCE(retry_count, 0) + 1, updated_at = now()
                WHERE status = 'processing' AND worker_id = $1
                  AND result_metadata->>'batch_id' IS NULL
                  AND COALESCE(retry_count, 0) < $2
                  `+cutoff+`
                `, args...)
	if err != nil {
		c.Release()
		return 0, err
	}
	rows, err := c.Query(ctx, `
                UPDATE `+table+`
                SET status = 'failed', worker_id = NULL, claimed_at = NULL,
                    error_message = 'exceeded max recovery attempts (retry_count >= `+strconv.Itoa(maxRetries)+`)',
                    completed_at = now(), updated_at = now()
                WHERE status = 'processing' AND worker_id = $1
                  AND result_metadata->>'batch_id' IS NULL
                  AND COALESCE(retry_count, 0) >= $2
                  `+cutoff+`
                RETURNING operation_id
                `, args...)
	if err != nil {
		c.Release()
		return 0, err
	}
	var failed []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			c.Release()
			return 0, err
		}
		failed = append(failed, id)
	}
	rows.Close()
	c.Release()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, id := range failed {
		c, err := p.Acquire(ctx)
		if err != nil {
			return 0, err
		}
		err = c.Transaction(ctx, func(ctx context.Context) error {
			operations.WorkerUpdateParent(ctx, table, c.Conn, id.String())
			return nil
		})
		c.Release()
		if err != nil {
			return 0, err
		}
	}
	if len(failed) > 0 {
		slog.WarnContext(ctx, fmt.Sprintf("Worker %s moved %d tasks to 'failed' (exceeded %d recovery attempts in schema %s)",
			workerID, len(failed), maxRetries, schemaDisplay(table)))
	}
	return int(tag.RowsAffected()), nil
}

const orphanedParentMessage = "orphaned batch_retain parent: no child sub-batches were " +
	"persisted (worker crashed mid-submission); resubmit the " +
	"source documents"

// ReconcileOrphanedParents drives the pending batch_retain parents of table with no unfinished
// child to a terminal state: failed without children or with a failed one, else completed.
func ReconcileOrphanedParents(ctx context.Context, p *pool.Pool, table string) (int, error) {
	_, n, err := ReconcileOrphanedParentsCounted(ctx, p, table)
	return n, err
}

// ReconcileOrphanedParentsCounted is ReconcileOrphanedParents that also returns how many
// parents the discovery query found.
func ReconcileOrphanedParentsCounted(ctx context.Context, p *pool.Pool, table string) (int, int, error) {
	c, err := p.Acquire(ctx)
	if err != nil {
		return 0, 0, err
	}
	type parent struct {
		id     uuid.UUID
		bankID string
	}
	rows, err := c.Query(ctx, `
            SELECT parent.operation_id, parent.bank_id
            FROM `+table+` parent
            WHERE parent.operation_type = 'batch_retain'
              AND parent.status = 'pending'
              AND parent.task_payload IS NULL
              AND NOT EXISTS (
                  SELECT 1
                  FROM `+table+` child
                  WHERE child.bank_id = parent.bank_id
                    AND child.result_metadata->>'parent_operation_id' = parent.operation_id::text
                    AND child.status NOT IN ('completed', 'failed')
              )
            `)
	if err != nil {
		c.Release()
		return 0, 0, err
	}
	var parents []parent
	for rows.Next() {
		var pr parent
		if err := rows.Scan(&pr.id, &pr.bankID); err != nil {
			rows.Close()
			c.Release()
			return 0, 0, err
		}
		parents = append(parents, pr)
	}
	rows.Close()
	c.Release()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	reconciled := 0
	for _, pr := range parents {
		c, err := p.Acquire(ctx)
		if err != nil {
			return len(parents), reconciled, err
		}
		done := false
		err = c.Transaction(ctx, func(ctx context.Context) error {
			var status string
			if err := c.QueryRow(ctx, "SELECT status FROM "+table+" WHERE operation_id = $1 FOR UPDATE", pr.id.String()).Scan(&status); err != nil {
				return ignoreNoRows(err)
			}
			if status != "pending" {
				return nil
			}
			m := pyjson.NewOrderedMap()
			m.Set("parent_operation_id", pr.id.String())
			filter, err := metadataJSON(m)
			if err != nil {
				return err
			}
			rs, err := c.Query(ctx, `
                            SELECT status, error_message FROM `+table+`
                            WHERE bank_id = $1
                              AND result_metadata::jsonb @> $2::jsonb
                            `, pr.bankID, filter)
			if err != nil {
				return err
			}
			var siblings []operations.Sibling
			for rs.Next() {
				var s operations.Sibling
				if err := rs.Scan(&s.Status, &s.ErrorMessage); err != nil {
					rs.Close()
					return err
				}
				siblings = append(siblings, s)
			}
			rs.Close()
			if err := rs.Err(); err != nil {
				return err
			}
			anyFailed := false
			for _, s := range siblings {
				if s.Status != "completed" && s.Status != "failed" {
					return nil
				}
				anyFailed = anyFailed || s.Status == "failed"
			}
			switch {
			case len(siblings) == 0:
				_, err = c.Exec(ctx, `
                                UPDATE `+table+`
                                SET status = 'failed', error_message = $2,
                                    completed_at = now(), updated_at = now()
                                WHERE operation_id = $1
                                `, pr.id.String(), orphanedParentMessage)
			case anyFailed:
				_, err = c.Exec(ctx, `
                                UPDATE `+table+`
                                SET status = 'failed', error_message = $2, updated_at = now(), completed_at = now()
                                WHERE operation_id = $1
                                `, pr.id.String(), operations.SummariseChildErrorMessages(siblings))
			default:
				_, err = c.Exec(ctx, `
                                UPDATE `+table+`
                                SET status = 'completed', error_message = NULL, completed_at = now(), updated_at = now()
                                WHERE operation_id = $1
                                `, pr.id.String())
			}
			done = err == nil
			return err
		})
		c.Release()
		if err != nil {
			return len(parents), reconciled, err
		}
		if done {
			reconciled++
		}
	}
	return len(parents), reconciled, nil
}

func ignoreNoRows(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}
