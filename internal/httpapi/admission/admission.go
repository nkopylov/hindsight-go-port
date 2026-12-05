// Package admission bounds how many requests of an operation run at once and how long a request
// may queue for a slot: past the deadline it gets 503 with Retry-After, and a request whose client
// disconnected while queued gets 499. Limits are per process.
package admission

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
)

// Lane names, as the routes' admission dependency names them.
const (
	Recall   = "recall"
	Reflect  = "reflect"
	Retain   = "retain"
	KBSearch = "kb_search"
)

// LaneConfig is one lane: MaxInFlight 0 disables it; MaxWaitSeconds <= 0 means never queue.
type LaneConfig struct {
	MaxInFlight    int
	MaxWaitSeconds float64
}

// Controller holds one semaphore per enabled lane.
type Controller struct {
	lanes map[string]LaneConfig
	sems  map[string]chan struct{}
}

// New builds a controller; operations without an enabled lane are never gated.
func New(lanes map[string]LaneConfig) *Controller {
	c := &Controller{lanes: lanes, sems: map[string]chan struct{}{}}
	for name, l := range lanes {
		if l.MaxInFlight > 0 {
			c.sems[name] = make(chan struct{}, l.MaxInFlight)
		}
	}
	return c
}

// FromConfig builds the four lanes from the resolved configuration.
func FromConfig(s *config.StaticConfig) *Controller {
	return New(map[string]LaneConfig{
		Recall:   {s.AdmissionRecallMaxInFlight, s.AdmissionRecallMaxWaitSeconds},
		Reflect:  {s.AdmissionReflectMaxInFlight, s.AdmissionReflectMaxWaitSeconds},
		Retain:   {s.AdmissionRetainMaxInFlight, s.AdmissionRetainMaxWaitSeconds},
		KBSearch: {s.AdmissionKBSearchMaxInFlight, s.AdmissionKBSearchMaxWaitSeconds},
	})
}

// Admit takes a slot of op and returns its release. With abandonable set, cancellation of ctx
// while queued (the client went away) gives up the place with 499; otherwise ctx is not watched.
// A refusal is an *errmap.HTTPError.
func (c *Controller) Admit(ctx context.Context, op string, abandonable bool) (func(), error) {
	sem, ok := c.sems[op]
	if !ok {
		return func() {}, nil
	}
	cfg := c.lanes[op]
	started := clock.MonoNow()
	timeout := 0.001
	if cfg.MaxWaitSeconds > 0 {
		timeout = cfg.MaxWaitSeconds
	}
	var done <-chan struct{}
	if abandonable {
		if ctx.Err() != nil {
			return nil, abandoned(op, started, cfg)
		}
		done = ctx.Done()
	}
	timer := time.NewTimer(time.Duration(timeout * float64(time.Second)))
	defer timer.Stop()
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-done:
		return nil, abandoned(op, started, cfg)
	case <-timer.C:
	}
	waited := clock.Since(started).Seconds()
	slog.Warn(fmt.Sprintf("admission refused: lane=%s waited=%.3fs limit=%d", op, waited, cfg.MaxInFlight))
	return nil, errmap.New(http.StatusServiceUnavailable,
		fmt.Sprintf("Server is at capacity for '%s' (%d concurrent); try again shortly.", op, cfg.MaxInFlight),
		[2]string{"Retry-After", strconv.Itoa(RetryAfter(waited))})
}

func abandoned(op string, started time.Time, cfg LaneConfig) error {
	slog.Info(fmt.Sprintf("admission abandoned: lane=%s waited=%.3fs limit=%d", op, clock.Since(started).Seconds(), cfg.MaxInFlight))
	return errmap.New(499, "client disconnected while queued")
}

// RetryAfter is the Retry-After hint for a refusal after waiting waited seconds.
func RetryAfter(waited float64) int {
	if waited == 0 {
		return 1
	}
	return max(1, int(math.RoundToEven(waited)))
}
