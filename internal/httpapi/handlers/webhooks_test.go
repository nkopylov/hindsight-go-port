package handlers

import (
	"testing"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/webhooks/crud"
)

func deliveryRowWithBody() *crud.Delivery {
	payload := `{"url": "https://example.com/hook", "event_type": "retain.completed", "webhook_id": "w1"}`
	meta := `{"last_status_code": 200, "last_response_body": "INTERNAL_SECRET_BODY"}`
	return &crud.Delivery{OperationID: uuid.MustParse("11111111-1111-1111-1111-111111111111"), Status: "completed",
		CreatedAt: "2026-08-07T00:00:00+00:00", UpdatedAt: "2026-08-07T00:00:00+00:00", TaskPayload: &payload, ResultMetadata: &meta}
}

// TestDeliveryResponseBodyGating ports TestDeliveryResponseBodyGating: the upstream body is
// withheld unless the operator opts in; the status is always shown.
func TestDeliveryResponseBodyGating(t *testing.T) {
	t.Run("test_body_withheld_by_default", func(t *testing.T) {
		resp, err := webhookRoutes{}.deliveryResponse(deliveryRowWithBody())
		if err != nil {
			t.Fatal(err)
		}
		if resp.LastResponseBody != nil || resp.LastResponseStatus == nil || *resp.LastResponseStatus != 200 {
			t.Fatalf("%+v", resp)
		}
	})
	t.Run("test_body_returned_when_opted_in", func(t *testing.T) {
		resp, err := webhookRoutes{exposeBodies: true}.deliveryResponse(deliveryRowWithBody())
		if err != nil {
			t.Fatal(err)
		}
		if resp.LastResponseBody == nil || *resp.LastResponseBody != "INTERNAL_SECRET_BODY" || *resp.LastResponseStatus != 200 {
			t.Fatalf("%+v", resp)
		}
		if resp.URL != "https://example.com/hook" || resp.EventType != "retain.completed" || *resp.WebhookID != "w1" || resp.Attempts != 1 {
			t.Fatalf("%+v", resp)
		}
	})
}
