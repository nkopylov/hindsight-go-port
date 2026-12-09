package permitwait

import (
	"context"
	"slices"
	"testing"
	"time"
)

type shifts struct{ got []time.Duration }

func (s *shifts) Shift(d time.Duration) { s.got = append(s.got, d) }

func TestWaitsHoldTheLimitOnce(t *testing.T) {
	now := time.Unix(0, 0)
	clock := func() time.Time { return now }
	s := &shifts{}
	ctx := Excluding(context.Background(), s, 10*time.Second, clock)

	first := Waiting(ctx)
	now = now.Add(2 * time.Second)
	second := Waiting(ctx)
	now = now.Add(time.Second)
	first()
	second()
	long := Waiting(ctx)
	now = now.Add(15 * time.Second)
	long()

	want := []time.Duration{10 * time.Second, -7 * time.Second, 10 * time.Second, 0}
	if !slices.Equal(s.got, want) {
		t.Fatalf("%v, want %v", s.got, want)
	}
}

func TestNoLimitIsANoOp(t *testing.T) {
	Waiting(context.Background())()
}

func TestNestedLimitsAreAllHeld(t *testing.T) {
	now := time.Unix(0, 0)
	clock := func() time.Time { return now }
	outer, inner := &shifts{}, &shifts{}
	ctx := Excluding(Excluding(context.Background(), outer, time.Second, clock), inner, 2*time.Second, clock)
	Waiting(ctx)()
	if !slices.Equal(outer.got, []time.Duration{time.Second, -time.Second}) ||
		!slices.Equal(inner.got, []time.Duration{2 * time.Second, -2 * time.Second}) {
		t.Fatalf("%v %v", outer.got, inner.got)
	}
}
