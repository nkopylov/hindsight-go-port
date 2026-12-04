package replay

import (
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ReplyOrder perturbs the order in which concurrent chat answers leave the proxy,
// to prove reference patches (D5, P0.21). The zero value answers as soon as ready.
type ReplyOrder struct {
	Kind   string        // "", "reverse" or "perm"
	Seed   uint64        // perm only
	Window time.Duration // a window of simultaneous requests closes after this long without a new one
	Gap    time.Duration // pause between two releases, so the client sees them in release order
}

// ParseReplyOrder reads "", "reverse" or "perm:<seed>".
func ParseReplyOrder(s string) (ReplyOrder, error) {
	o := ReplyOrder{Window: 200 * time.Millisecond, Gap: 50 * time.Millisecond}
	switch {
	case s == "":
	case s == "reverse":
		o.Kind = "reverse"
	case strings.HasPrefix(s, "perm:"):
		seed, err := strconv.ParseUint(strings.TrimPrefix(s, "perm:"), 10, 64)
		if err != nil {
			return o, fmt.Errorf("reply order %q: %w", s, err)
		}
		o.Kind, o.Seed = "perm", seed
	default:
		return o, fmt.Errorf("unknown reply order %q (reverse, perm:<seed>)", s)
	}
	return o, nil
}

// permutation is the release order of a window of n requests, by arrival index.
func (o ReplyOrder) permutation(n int) []int {
	out := make([]int, n)
	switch o.Kind {
	case "reverse":
		for i := range out {
			out[i] = n - 1 - i
		}
	case "perm":
		return rand.New(rand.NewPCG(o.Seed, uint64(n))).Perm(n)
	default:
		for i := range out {
			out[i] = i
		}
	}
	return out
}

type gateItem struct {
	release chan struct{}
	done    chan struct{}
	once    sync.Once
}

func (it *gateItem) finish() { it.once.Do(func() { close(it.done) }) }

// replyGate collects chat requests into windows by arrival and releases each
// window's answers in the configured order, one at a time; windows run in sequence.
type replyGate struct {
	order ReplyOrder
	mu    sync.Mutex
	cur   []*gateItem
	timer *time.Timer
	prev  chan struct{} // closed when the previous window is fully released
}

func (g *replyGate) enter() *gateItem {
	it := &gateItem{release: make(chan struct{}), done: make(chan struct{})}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cur = append(g.cur, it)
	if g.timer != nil {
		g.timer.Stop()
	}
	g.timer = time.AfterFunc(g.order.Window, g.closeWindow)
	return it
}

func (g *replyGate) closeWindow() {
	g.mu.Lock()
	items := g.cur
	if len(items) == 0 {
		g.mu.Unlock()
		return
	}
	g.cur = nil
	prev, done := g.prev, make(chan struct{})
	g.prev = done
	g.mu.Unlock()
	go func() {
		if prev != nil {
			<-prev
		}
		for i, idx := range g.order.permutation(len(items)) {
			if i > 0 {
				time.Sleep(g.order.Gap)
			}
			close(items[idx].release)
			<-items[idx].done
		}
		close(done)
	}()
}
