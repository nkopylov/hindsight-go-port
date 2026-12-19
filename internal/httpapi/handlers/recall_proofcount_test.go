package handlers

import (
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
)

// Port of tests/test_recall_proof_count.py (24ceb27dc): the stored count on observations only.
func TestRecallResultProofCountOnObservationsOnly(t *testing.T) {
	three, one := int64(3), int64(1)
	obs := recallResult(pipeline.Fact{RetrievalResult: &recall.RetrievalResult{ID: "o", FactType: "observation", ProofCount: &three}})
	if obs.ProofCount == nil || *obs.ProofCount != 3 {
		t.Errorf("observation proof_count %v, want 3", obs.ProofCount)
	}
	fact := recallResult(pipeline.Fact{RetrievalResult: &recall.RetrievalResult{ID: "f", FactType: "world", ProofCount: &one}})
	if fact.ProofCount != nil {
		t.Errorf("world proof_count %v, want null", *fact.ProofCount)
	}
}
