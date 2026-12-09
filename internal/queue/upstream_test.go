package queue

import (
	"strings"
	"testing"
)

// test_claim_bank_serialization.py::test_fixed_type_call_sites_drop_the_candidate_guard
func TestFixedTypeCallSitesDropTheCandidateGuard(t *testing.T) {
	fixed := BankSerializationSQL("async_operations", "o", "consolidation")
	if strings.Contains(fixed, "NOT IN") || !strings.Contains(fixed, "bank_peer.operation_type = 'consolidation'") {
		t.Errorf("fixed form: %s", fixed)
	}
	mixed := BankSerializationSQL("async_operations", "o", "")
	if !strings.Contains(mixed, "o.operation_type NOT IN ('graph_maintenance', 'consolidation')") ||
		!strings.Contains(mixed, "bank_peer.operation_type = o.operation_type") {
		t.Errorf("mixed form: %s", mixed)
	}
}
