package operations

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/webhooks/outbox"
)

// Webhooks queues an operation's webhook deliveries, in the caller's transaction or outside one.
type Webhooks interface {
	FireEventWithConn(ctx context.Context, c *tx.Conn, ev outbox.Event) error
	FireEvent(ctx context.Context, c *tx.Conn, ev outbox.Event)
}

// Completion is a finished operation and the webhook it reports: Event when set, otherwise a
// consolidation.completed event built from Status, Result and ErrorMessage.
type Completion struct {
	OperationID  string
	BankID       string
	Status       string
	Result       *pyjson.OrderedMap
	ErrorMessage *string
	Event        *outbox.Event
}

func (cp Completion) event(e *engine.Engine) outbox.Event {
	if cp.Event != nil {
		return *cp.Event
	}
	data := pyjson.NewOrderedMap()
	for _, k := range []string{"observations_created", "observations_updated", "observations_deleted"} {
		if cp.Result == nil {
			continue
		}
		if v, ok := cp.Result.Get(k); ok && v != nil {
			data.Set(k, v)
		}
	}
	if cp.ErrorMessage != nil {
		data.Set("error_message", *cp.ErrorMessage)
	}
	return outbox.NewEvent(outbox.EventConsolidationCompleted, cp.BankID, cp.OperationID, cp.Status, e.Clock.Now().UTC(), data)
}

const markCompletedSQL = `
                        UPDATE %s
                        SET status = 'completed', error_message = NULL, updated_at = NOW(), completed_at = NOW()
                        WHERE operation_id = $1 AND status NOT IN ('completed', 'failed', 'cancelled')
                        RETURNING operation_id
                        `

// completeRow marks a non-terminal row completed and finalizes its parent on c's transaction;
// false when the row is terminal or gone.
func completeRow(ctx context.Context, e *engine.Engine, c *tx.Conn, operationID string) (bool, error) {
	id, err := operationUUID(operationID)
	if err != nil {
		return false, err
	}
	var got string
	err = c.QueryRow(ctx, fmt.Sprintf(markCompletedSQL, e.Names.Table(ctx, "async_operations")), id.String()).Scan(&got)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, MaybeUpdateParent(ctx, e.Names, c, id)
}

// MarkCompletedAndFireWebhook marks a non-terminal operation completed, finalizes its parent and
// queues its webhook in one transaction. When that transaction fails, the completion is committed
// on its own and the webhook queued outside it, so the operation is never left unfinished; that
// webhook fires once the fallback UPDATE matches, even if the rollup or commit then fails. A
// terminal or missing row is left as it is and fires nothing. Errors are logged, never returned.
func MarkCompletedAndFireWebhook(ctx context.Context, e *engine.Engine, wh Webhooks, cp Completion) {
	err := func() error {
		c, err := acquire(ctx, e)
		if err != nil {
			return err
		}
		defer c.Release()
		return c.Transaction(ctx, func(ctx context.Context) error {
			done, err := completeRow(ctx, e, c.Conn, cp.OperationID)
			if err != nil {
				return err
			}
			if !done {
				slog.InfoContext(ctx, fmt.Sprintf("Operation %s already terminal or deleted, skipping mark-completed", cp.OperationID))
				return nil
			}
			slog.InfoContext(ctx, "Marked async operation as completed: "+cp.OperationID)
			if wh == nil {
				return nil
			}
			return wh.FireEventWithConn(ctx, c.Conn, cp.event(e))
		})
	}()
	if err == nil {
		return
	}
	slog.ErrorContext(ctx, fmt.Sprintf("Atomic complete+webhook failed for %s: %v. "+
		"Falling back to a completion-only commit so the operation is not left unfinished.", cp.OperationID, err))

	completed := false
	err = func() error {
		c, err := acquire(ctx, e)
		if err != nil {
			return err
		}
		defer c.Release()
		return c.Transaction(ctx, func(ctx context.Context) error {
			done, err := completeRow(ctx, e, c.Conn, cp.OperationID)
			completed = done
			return err
		})
	}()
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Fallback completion commit failed for %s: %v", cp.OperationID, err))
	}
	if !completed || wh == nil {
		return
	}
	ev := cp.event(e)
	c, err := acquire(ctx, e)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Failed to queue webhook deliveries for event %s: %v", ev.Event, err))
		return
	}
	defer c.Release()
	wh.FireEvent(ctx, c.Conn, ev)
}
