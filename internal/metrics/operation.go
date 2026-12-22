package metrics

import (
	"context"
	"strconv"
	"time"
)

// Outcome is how an operation ended; only Failure counts as a failure.
type Outcome string

const (
	Success   Outcome = "true"
	Failure   Outcome = "false"
	Cancelled Outcome = "cancelled"
	Rejected  Outcome = "rejected"
)

// Operation is one recall, reflect, retain or background task. Budget and MaxTokens are left out when zero.
type Operation struct {
	Name, Source, BankID, Budget string
	MaxTokens                    int
	Duration                     time.Duration
	Outcome                      Outcome
}

// RecordOperation counts one operation and its duration.
func (r *Registry) RecordOperation(ctx context.Context, op Operation) {
	if r == nil {
		return
	}
	maxTokens := ""
	if op.MaxTokens != 0 {
		maxTokens = strconv.Itoa(op.MaxTokens)
	}
	vals := r.bankValues(ctx, op.BankID, op.Name, op.Source, string(op.Outcome), op.Budget, maxTokens)
	r.operationDuration.WithLabelValues(vals...).Observe(op.Duration.Seconds())
	r.operationTotal.WithLabelValues(vals...).Inc()
}
