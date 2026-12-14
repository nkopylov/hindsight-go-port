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

func TestExecutableOnlyIsPortedOnly(t *testing.T) {
	if got, want := ExecutableOnly().OperationTypes, PortedOnly().OperationTypes; !slices.Equal(got, want) {
		t.Fatalf("executable %v, ported %v", got, want)
	}
}
