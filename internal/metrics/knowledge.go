package metrics

import (
	"context"
	"time"
)

// knowledgeStore is the store label of the knowledge-bank phases: the reference's class name for the Postgres store.
const knowledgeStore = "PostgresKnowledgeStore"

// RecordKnowledgeIngestPhase records the total of one phase of a knowledge-bank ingest batch.
func (r *Registry) RecordKnowledgeIngestPhase(ctx context.Context, phase string, d time.Duration, calls int) {
	if r == nil {
		return
	}
	vals := r.values(ctx, phase, knowledgeStore)
	r.knowledgeIngestPhaseDuration.WithLabelValues(vals...).Observe(d.Seconds())
	r.knowledgeIngestPhaseCalls.WithLabelValues(vals...).Add(float64(calls))
}

// RecordKnowledgeSearchPhase records the total of one phase of a knowledge-bank search.
func (r *Registry) RecordKnowledgeSearchPhase(ctx context.Context, phase string, d time.Duration) {
	if r == nil {
		return
	}
	r.knowledgeSearchPhaseDuration.WithLabelValues(r.values(ctx, phase, knowledgeStore)...).Observe(d.Seconds())
}
