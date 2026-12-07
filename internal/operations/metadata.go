package operations

import (
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// MaxExtractionErrorSamples bounds the extraction error messages an operation keeps.
const MaxExtractionErrorSamples = 5

// The result_metadata shapes of async operations. Each ToMap gives the JSON object in the key
// order the operation row carries.

// BatchRetainParentMetadata is a batch_retain parent's metadata.
type BatchRetainParentMetadata struct {
	ItemsCount, TotalTokens, NumSubBatches int64
	// DocumentID is set only when the whole batch targets one document.
	DocumentID *string
}

func (m BatchRetainParentMetadata) ToMap() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("items_count", m.ItemsCount)
	o.Set("total_tokens", m.TotalTokens)
	o.Set("num_sub_batches", m.NumSubBatches)
	o.Set("is_parent", true)
	if m.DocumentID != nil {
		o.Set("document_id", *m.DocumentID)
	}
	return o
}

// BatchRetainChildMetadata is one sub-batch of a batch retain; SubBatchIndex is 1-based.
type BatchRetainChildMetadata struct {
	ItemsCount        int64
	ParentOperationID string
	SubBatchIndex     int64
	TotalSubBatches   int64
	DocumentID        *string
}

func (m BatchRetainChildMetadata) ToMap() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("items_count", m.ItemsCount)
	o.Set("parent_operation_id", m.ParentOperationID)
	o.Set("sub_batch_index", m.SubBatchIndex)
	o.Set("total_sub_batches", m.TotalSubBatches)
	if m.DocumentID != nil {
		o.Set("document_id", *m.DocumentID)
	}
	return o
}

// RetainMetadata is a non-batched retain's metadata.
type RetainMetadata struct{ ItemsCount int64 }

func (m RetainMetadata) ToMap() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("items_count", m.ItemsCount)
	return o
}

// RetainExtractionErrors counts non-fatal fact extraction failures and keeps a bounded sample.
type RetainExtractionErrors struct {
	Count  int64
	Sample []string
}

// Add records one error, its first 500 characters sampled while the sample has room.
func (e *RetainExtractionErrors) Add(message string) {
	e.Count++
	if len(e.Sample) < MaxExtractionErrorSamples {
		e.Sample = append(e.Sample, prefixRunes(message, 500))
	}
}

// MergeMetadata folds in the errors an operation's result_metadata already records.
func (e *RetainExtractionErrors) MergeMetadata(md *pyjson.OrderedMap) error {
	n, err := pyInt(orZero(get(md, "extraction_errors_count")))
	if err != nil {
		return err
	}
	e.Count += n
	sample := get(md, "extraction_errors_sample")
	if !pyval.Truthy(sample) {
		return nil
	}
	if s, ok := sample.(string); ok {
		sample = []any{s}
	}
	if l, ok := sample.([]any); ok {
		for _, entry := range l {
			if s, ok := entry.(string); ok && len(e.Sample) < MaxExtractionErrorSamples {
				e.Sample = append(e.Sample, prefixRunes(s, 500))
			}
		}
	}
	return nil
}

func (e RetainExtractionErrors) ToMap() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("extraction_errors_count", e.Count)
	if len(e.Sample) > 0 {
		o.Set("extraction_errors_sample", stringsAny(e.Sample))
	}
	return o
}

// RetainOutcomeMetadata is what a completed retain records about its outcome.
type RetainOutcomeMetadata struct {
	UnitIDsCount           int64
	ExtractionErrorsCount  int64
	ExtractionErrorsSample []string
}

func (m RetainOutcomeMetadata) ToMap() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("unit_ids_count", m.UnitIDsCount)
	o.Set("extraction_errors_count", m.ExtractionErrorsCount)
	if len(m.ExtractionErrorsSample) > 0 {
		o.Set("extraction_errors_sample", stringsAny(m.ExtractionErrorsSample[:min(len(m.ExtractionErrorsSample), MaxExtractionErrorSamples)]))
	}
	return o
}

// RetainOutcomeAggregate sums the outcome metadata of a batch's children.
type RetainOutcomeAggregate struct {
	UnitIDsCount     int64
	ExtractionErrors RetainExtractionErrors
}

// AddMetadata folds in one child's result_metadata.
func (a *RetainOutcomeAggregate) AddMetadata(md *pyjson.OrderedMap) error {
	n, err := pyInt(orZero(get(md, "unit_ids_count")))
	if err != nil {
		return err
	}
	a.UnitIDsCount += n
	return a.ExtractionErrors.MergeMetadata(md)
}

func (a RetainOutcomeAggregate) ToOutcomeMetadata() RetainOutcomeMetadata {
	return RetainOutcomeMetadata{
		UnitIDsCount:           a.UnitIDsCount,
		ExtractionErrorsCount:  a.ExtractionErrors.Count,
		ExtractionErrorsSample: a.ExtractionErrors.Sample,
	}
}

// ConsolidationMetadata is a consolidation's (empty) metadata.
type ConsolidationMetadata struct{}

func (ConsolidationMetadata) ToMap() *pyjson.OrderedMap { return pyjson.NewOrderedMap() }

// RefreshMentalModelMetadata is a refresh_mental_model operation's metadata at submit.
type RefreshMentalModelMetadata struct{ MentalModelID string }

func (m RefreshMentalModelMetadata) ToMap() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("mental_model_id", m.MentalModelID)
	return o
}

// RefreshMentalModelOutcomeMetadata is what a finished refresh records. Outcome is left out when
// nil; FailureReason is written as null when nil, clearing an earlier attempt's reason.
type RefreshMentalModelOutcomeMetadata struct {
	ContentLen       int64
	PopulatedContent bool
	// BasedOnCounts maps a source kind to its count, in insertion order.
	BasedOnCounts   *pyjson.OrderedMap
	DeltaOpsApplied int64
	DeltaOpsSkipped int64
	Outcome         *string
	FailureReason   *string
}

func (m RefreshMentalModelOutcomeMetadata) ToMap() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("content_len", m.ContentLen)
	o.Set("populated_content", m.PopulatedContent)
	counts := m.BasedOnCounts
	if counts == nil {
		counts = pyjson.NewOrderedMap()
	}
	o.Set("based_on_counts", counts)
	o.Set("delta_ops_applied", m.DeltaOpsApplied)
	o.Set("delta_ops_skipped", m.DeltaOpsSkipped)
	if m.Outcome != nil {
		o.Set("outcome", *m.Outcome)
	}
	if m.FailureReason != nil {
		o.Set("failure_reason", *m.FailureReason)
	} else {
		o.Set("failure_reason", nil)
	}
	return o
}

// RefreshMentalModelFailureMetadata is what a refresh that failed without writing records.
type RefreshMentalModelFailureMetadata struct{ Outcome, FailureReason string }

func (m RefreshMentalModelFailureMetadata) ToMap() *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	o.Set("outcome", m.Outcome)
	o.Set("failure_reason", m.FailureReason)
	return o
}

// get is m.get(key) for a parsed JSON object.
func get(m *pyjson.OrderedMap, key string) any {
	v, _ := m.Get(key)
	return v
}

func orZero(v any) any {
	if !pyval.Truthy(v) {
		return int64(0)
	}
	return v
}

func prefixRunes(s string, n int) string {
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

func stringsAny(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}
