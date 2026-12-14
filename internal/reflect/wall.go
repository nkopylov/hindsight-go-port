package reflect

import (
	"context"
	"errors"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm/permitwait"
)

// runWithin runs f under the wall-clock limit; timedOut tells the limit's expiry from the end of
// ctx. The limit of a refresh does not count the time its calls queue for an LLM permit.
func runWithin[T any](ctx context.Context, limit time.Duration, refresh bool, timers clock.Timers,
	f func(context.Context) (T, error)) (res T, timedOut bool, err error) {
	if !refresh {
		run, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		res, err = f(run)
		return res, err != nil && ctx.Err() == nil && errors.Is(run.Err(), context.DeadlineExceeded), err
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	d := clock.NewDeadline(timers, limit, cancel)
	res, err = f(permitwait.Excluding(run, d, limit, timers.Now))
	return res, d.Exit() && err != nil && ctx.Err() == nil, err
}
