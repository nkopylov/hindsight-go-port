package semaphore

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// op is one step of a deterministic run, in the shape of the oracle's llm.cross_loop_semaphore.
type op struct {
	Op         string  `json:"op"`
	ID         int     `json:"id"`
	Background bool    `json:"background,omitempty"`
	Tenant     *string `json:"tenant"`
	Bank       *string `json:"bank"`
	Document   *string `json:"document"`
}

type step struct {
	Queued  *bool `json:"queued,omitempty"`
	Granted *int  `json:"granted,omitempty"`
}

type outcome struct {
	Steps  []step
	Free   int
	Locked bool
}

func (o outcome) String() string {
	s := ""
	for _, st := range o.Steps {
		switch {
		case st.Queued != nil:
			s += fmt.Sprintf("q%v ", *st.Queued)
		case st.Granted != nil:
			s += fmt.Sprintf("g%d ", *st.Granted)
		default:
			s += "g- "
		}
	}
	return fmt.Sprintf("%sfree=%d locked=%v", s, o.Free, o.Locked)
}

// run drives the semaphore without goroutines: an acquire either takes a free permit or leaves a
// queued ticket; a grant is read off the ticket.
func run(capacity int, ops []op) outcome {
	s := New(capacity)
	tickets := map[int]*ticket{}
	var order []int
	seen, cancelled := map[int]bool{}, map[int]bool{}
	granted := func() step {
		for _, id := range order {
			if t := tickets[id]; t.granted && !seen[id] {
				seen[id] = true
				return step{Granted: &id}
			}
		}
		return step{}
	}
	var out outcome
	for _, o := range ops {
		switch o.Op {
		case "acquire":
			t := s.enqueue(Lane{Background: o.Background, Tenant: o.Tenant, Bank: o.Bank, Document: o.Document})
			q := t != nil
			if q {
				tickets[o.ID] = t
				order = append(order, o.ID)
			}
			out.Steps = append(out.Steps, step{Queued: &q})
		case "release":
			s.Release()
			out.Steps = append(out.Steps, granted())
		case "cancel":
			if t, ok := tickets[o.ID]; ok && !cancelled[o.ID] {
				s.cancel(t)
				cancelled[o.ID] = true
			}
			out.Steps = append(out.Steps, granted())
		}
	}
	out.Free = s.free
	out.Locked = s.Locked()
	return out
}

func sp(s string) *string { return &s }

type arrival struct {
	tag                    string
	tenant, bank, document *string
}

// serveOrder queues the arrivals behind a held permit and releases once per holder.
func serveOrder(arrivals []arrival) []string {
	ops := []op{{Op: "acquire", ID: 0}}
	for i, a := range arrivals {
		ops = append(ops, op{Op: "acquire", ID: i + 1, Tenant: a.tenant, Bank: a.bank, Document: a.document})
	}
	for range len(arrivals) + 1 {
		ops = append(ops, op{Op: "release"})
	}
	var served []string
	for _, st := range run(1, ops).Steps {
		if st.Granted != nil {
			served = append(served, arrivals[*st.Granted-1].tag)
		}
	}
	return served
}

func many(prefix string, n int, tenant, bank, doc func(i int) *string) []arrival {
	out := make([]arrival, n)
	for i := range n {
		out[i] = arrival{fmt.Sprintf("%s%d", prefix, i), tenant(i), bank(i), doc(i)}
	}
	return out
}

func fixed(s string) func(int) *string { return func(int) *string { return sp(s) } }
func none(int) *string                 { return nil }
func indexed(p string) func(int) *string {
	return func(i int) *string { return sp(fmt.Sprintf("%s%d", p, i)) }
}

// TestPythonTable replays the serve-order scenarios of the reference semaphore tests; the
// expected orders are the ones those tests assert.
func TestPythonTable(t *testing.T) {
	cases := []struct {
		name     string
		arrivals []arrival
		want     []string
		prefix   int
	}{
		{
			name:     "a bank that queued later takes turns with a big one",
			arrivals: append(many("big", 4, fixed("t1"), fixed("a"), fixed("doc")), arrival{"other", sp("t1"), sp("b"), sp("doc")}),
			want:     []string{"big0", "other", "big1", "big2", "big3"},
		},
		{
			name:     "tenants take turns before banks",
			arrivals: append(many("c", 4, fixed("t1"), indexed("bank"), none), many("d", 2, fixed("t2"), fixed("only"), none)...),
			want:     []string{"c0", "d0", "c1", "d1", "c2", "c3"},
		},
		{
			name:     "inside a bank a small document goes ahead of a big one",
			arrivals: append(many("big", 4, fixed("t1"), fixed("a"), fixed("big")), arrival{"small", sp("t1"), sp("a"), sp("small")}),
			want:     []string{"small", "big0", "big1", "big2", "big3"},
		},
		{
			name:     "a big document still moves while small ones keep arriving",
			arrivals: append(many("big", 4, fixed("t1"), fixed("a"), fixed("big")), many("s", 6, fixed("t1"), fixed("a"), indexed("s"))...),
			want:     []string{"s0", "s1", "s2", "big0", "s3", "s4", "s5", "big1"},
			prefix:   8,
		},
		{
			name: "equal documents in a bank finish one after another",
			arrivals: append(many("x", 3, fixed("t1"), fixed("a"), fixed("x")),
				many("y", 3, fixed("t1"), fixed("a"), fixed("y"))...),
			want: []string{"x0", "x1", "x2", "y0", "y1", "y2"},
		},
		{
			name:     "waiters are served in arrival order",
			arrivals: many("", 5, none, none, none),
			want:     []string{"0", "1", "2", "3", "4"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := serveOrder(c.arrivals)
			if c.prefix > 0 {
				got = got[:c.prefix]
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("served %v, want %v", got, c.want)
			}
		})
	}
}

func TestForegroundJumpsAheadOfBackground(t *testing.T) {
	o := run(1, []op{
		{Op: "acquire", ID: 0},
		{Op: "acquire", ID: 1, Background: true},
		{Op: "acquire", ID: 2, Background: true},
		{Op: "acquire", ID: 3},
		{Op: "release"}, {Op: "release"}, {Op: "release"}, {Op: "release"},
	})
	if got := o.String(); got != "qfalse qtrue qtrue qtrue g3 g1 g2 g- free=1 locked=false" {
		t.Error(got)
	}
}

func TestCancelledWaitersNeitherStrandNorBlock(t *testing.T) {
	o := run(1, []op{
		{Op: "acquire", ID: 0},
		{Op: "acquire", ID: 1},
		{Op: "acquire", ID: 2},
		{Op: "acquire", ID: 3},
		{Op: "cancel", ID: 3},
		{Op: "release"},
		{Op: "cancel", ID: 1},
		{Op: "release"},
	})
	if got := o.String(); got != "qfalse qtrue qtrue qtrue g- g1 g2 g- free=1 locked=false" {
		t.Error(got)
	}
}

func TestAcquireCapsConcurrency(t *testing.T) {
	s := New(3)
	var active, peak atomic.Int32
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lane := Lane{Bank: sp(fmt.Sprint(i % 3)), Background: i%5 == 0}
			if err := s.Acquire(context.Background(), lane); err != nil {
				t.Error(err)
				return
			}
			n := active.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			time.Sleep(2 * time.Millisecond)
			active.Add(-1)
			s.Release()
		}()
	}
	wg.Wait()
	if p := peak.Load(); p > 3 || p < 2 {
		t.Errorf("peak %d holders, cap 3", p)
	}
	if s.Locked() || s.free != 3 {
		t.Errorf("after all released: free=%d locked=%v", s.free, s.Locked())
	}
}

func TestAcquireCancelPassesOnPermit(t *testing.T) {
	s := New(1)
	ctx := context.Background()
	if err := s.Acquire(ctx, Lane{}); err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- s.Acquire(cctx, Lane{}) }()
	for {
		s.mu.Lock()
		queued := !s.waiters.empty()
		s.mu.Unlock()
		if queued {
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("cancelled acquire: %v", err)
	}
	s.Release()
	tctx, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	if err := s.Acquire(tctx, Lane{}); err != nil {
		t.Fatalf("permit stranded: %v", err)
	}
}

func TestLoneBankGetsEveryPermit(t *testing.T) {
	s := New(4)
	o := run(4, []op{
		{Op: "acquire", ID: 0, Tenant: sp("t1"), Bank: sp("a"), Document: sp("doc")},
		{Op: "acquire", ID: 1, Tenant: sp("t1"), Bank: sp("a"), Document: sp("doc")},
		{Op: "acquire", ID: 2, Tenant: sp("t1"), Bank: sp("a"), Document: sp("doc")},
		{Op: "acquire", ID: 3, Tenant: sp("t1"), Bank: sp("a"), Document: sp("doc")},
		{Op: "acquire", ID: 4, Tenant: sp("t1"), Bank: sp("a"), Document: sp("doc")},
	})
	if got := o.String(); got != "qfalse qfalse qfalse qfalse qtrue free=0 locked=true" {
		t.Error(got)
	}
	if s.Capacity() != 4 {
		t.Error(s.Capacity())
	}
}
