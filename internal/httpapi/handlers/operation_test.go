package handlers

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
)

func TestOperationOutcome(t *testing.T) {
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	late, stop := context.WithTimeout(t.Context(), 0)
	defer stop()
	for _, c := range []struct {
		ctx  context.Context
		err  error
		want metrics.Outcome
	}{
		{t.Context(), nil, metrics.Success},
		{gone, nil, metrics.Success},
		{gone, context.Canceled, metrics.Cancelled},
		{late, context.DeadlineExceeded, metrics.Failure},
		{t.Context(), fmt.Errorf("recall: %w", &engine.ErrValidation{Status: 422}), metrics.Rejected},
		{t.Context(), errors.New("boom"), metrics.Failure},
	} {
		if got := operationOutcome(c.ctx, c.err); got != c.want {
			t.Errorf("%v: %s, want %s", c.err, got, c.want)
		}
	}
}
