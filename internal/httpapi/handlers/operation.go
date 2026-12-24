package handlers

import (
	"context"
	"errors"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
)

// operationOutcome is how an operation under the request context ctx ended: neither a client that
// left nor a refused request counts as a failure.
func operationOutcome(ctx context.Context, err error) metrics.Outcome {
	var refused *engine.ErrValidation
	switch {
	case err == nil:
		return metrics.Success
	case errors.Is(ctx.Err(), context.Canceled):
		return metrics.Cancelled
	case errors.As(err, &refused):
		return metrics.Rejected
	}
	return metrics.Failure
}
