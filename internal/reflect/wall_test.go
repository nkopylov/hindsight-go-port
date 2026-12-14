package reflect

import (
	"context"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// A refresh whose call queues behind another operation's: the queue does not count, up to one limit.
func TestRefreshLimitExcludesPermitWait(t *testing.T) {
	const limit = 10 * time.Second
	for _, c := range []struct {
		name     string
		queued   time.Duration
		running  time.Duration
		timedOut bool
	}{
		{"queued past the limit, then quick", 15 * time.Second, 0, false},
		{"queue plus a long run", 5 * time.Second, limit, true},
		{"a permit that never frees", 2 * limit, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			permits, err := llm.NewPermits(&config.StaticConfig{LLMMaxConcurrent: 1})
			if err != nil {
				t.Fatal(err)
			}
			release, err := permits.Acquire(context.Background(), "retain")
			if err != nil {
				t.Fatal(err)
			}
			clk := clock.NewFake(time.Unix(0, 0))
			_, timedOut, err := runWithin(context.Background(), limit, true, clk, func(ctx context.Context) (int, error) {
				queueing := make(chan error, 1)
				go func() {
					_, err := permits.Acquire(ctx, "reflect_tool_call")
					queueing <- err
				}()
				for next, ok := clk.Next(); !ok || !next.Equal(time.Unix(0, 0).Add(2*limit)); next, ok = clk.Next() {
					time.Sleep(time.Millisecond)
				}
				clk.Advance(c.queued)
				if ctx.Err() == nil {
					release()
				}
				if err := <-queueing; err != nil {
					return 0, err
				}
				clk.Advance(c.running)
				return 0, ctx.Err()
			})
			if timedOut != c.timedOut || (err != nil) != c.timedOut {
				t.Fatalf("timed out %t, err %v", timedOut, err)
			}
		})
	}
}
