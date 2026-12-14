package worker

import (
	"slices"
	"testing"
)

func TestGoldenSQLWebhookDelivery(t *testing.T) {
	if got, want := deliveryMetadataSQL("public.async_operations"), classifyGoldenAll(t, "update_webhook_delivery_metadata")[0]; got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestExecutableOnlyKeepsWebhookDeliveryOutOfPortedOnly(t *testing.T) {
	if slices.Contains(PortedOnly().OperationTypes, "webhook_delivery") {
		t.Fatal("webhook_delivery is in PortedOnly before its mixed-fleet check")
	}
	if !slices.Contains(ExecutableOnly().OperationTypes, "webhook_delivery") {
		t.Fatal("ExecutableOnly lacks webhook_delivery")
	}
	if slices.Contains(notPorted, "webhook_delivery") {
		t.Fatal("webhook_delivery still listed as not ported")
	}
}
