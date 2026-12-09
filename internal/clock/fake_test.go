package clock

import (
	"slices"
	"testing"
	"time"
)

func TestFakeRunsDueCallsInOrder(t *testing.T) {
	start := time.Unix(100, 0)
	f := NewFake(start)
	var ran []string
	var at []time.Duration
	note := func(name string) func() {
		return func() { ran = append(ran, name); at = append(at, f.Now().Sub(start)) }
	}
	f.AfterFunc(2*time.Second, note("b"))
	f.AfterFunc(time.Second, note("a"))
	stopped := f.AfterFunc(1500*time.Millisecond, note("stopped"))
	f.AfterFunc(2*time.Second, func() {
		note("c")()
		f.AfterFunc(0, note("d"))
	})
	f.AfterFunc(5*time.Second, note("late"))
	if !stopped.Stop() || stopped.Stop() {
		t.Fatal("Stop")
	}
	f.Advance(3 * time.Second)
	if !slices.Equal(ran, []string{"a", "b", "c", "d"}) ||
		!slices.Equal(at, []time.Duration{time.Second, 2 * time.Second, 2 * time.Second, 2 * time.Second}) {
		t.Fatalf("%v %v", ran, at)
	}
	if f.Now() != start.Add(3*time.Second) {
		t.Fatal(f.Now())
	}
	if next, ok := f.Next(); !ok || next != start.Add(5*time.Second) {
		t.Fatal(next, ok)
	}
}
