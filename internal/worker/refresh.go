package worker

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels/refresh"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/webhooks/outbox"
)

// RefreshHandler runs a refresh_mental_model task's payload.
type RefreshHandler interface {
	HandleTask(ctx context.Context, payload *pyjson.OrderedMap, opID string) (*refresh.Refreshed, error)
}

// RefreshWith is the refresher that runs tasks on h and completes a task's operation together with
// its mental_model.refreshed event.
func (x *Executor) RefreshWith(h RefreshHandler) MentalModelRefresher {
	return func(ctx context.Context, t *Task, opID string) error {
		done, err := h.HandleTask(ctx, t.Payload, opID)
		if err != nil {
			return err
		}
		if opID == "" {
			return nil
		}
		bankID := payloadString(t, "bank_id")
		ev := outbox.NewEvent(outbox.EventMentalModelRefreshed, bankID, opID, "completed", x.Engine.Clock.Now().UTC(), done.EventData())
		operations.MarkCompletedAndFireWebhook(ctx, x.Engine, outbox.NewManager(x.Engine), operations.Completion{
			OperationID: opID, BankID: bankID, Status: "completed", Event: &ev})
		return nil
	}
}
