package operations

import (
	"log/slog"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

var (
	refreshOutcomes = []string{"content_written", "content_unchanged", "content_preserved_no_new_facts",
		"refresh_failed_empty_candidate", "refresh_failed_delta_not_applied", "refresh_failed_structured_output",
		"refresh_failed_candidate_rejected", "refresh_failed_error"}
	refreshFailureReasons = []string{"empty_candidate", "structured_doc_unreadable", "delta_ops_failed",
		"delta_ops_all_skipped", "delta_not_applied", "structured_output_failed", "candidate_rejected",
		"retrieval_failed", "no_answer", "unexpected_error"}
)

// Details is the typed outcome of a refresh_mental_model operation.
type Details struct {
	Outcome       string
	FailureReason *string
}

// OperationDetails projects a finished refresh's outcome out of its result_metadata; nil for other
// operation types, an unfinished refresh, or values this build has no name for.
func OperationDetails(operationType string, md *pyjson.OrderedMap) *Details {
	if operationType != "refresh_mental_model" {
		return nil
	}
	outcome := get(md, "outcome")
	if outcome == nil {
		return nil
	}
	o, ok := outcome.(string)
	reason := get(md, "failure_reason")
	r, rok := reason.(string)
	if !ok || !slices.Contains(refreshOutcomes, o) || (reason != nil && (!rok || !slices.Contains(refreshFailureReasons, r))) {
		slog.Warn("Unrecognized refresh outcome " + pyval.Repr(outcome) + " on an operation; reporting no details")
		return nil
	}
	d := &Details{Outcome: o}
	if reason != nil {
		d.FailureReason = &r
	}
	return d
}
