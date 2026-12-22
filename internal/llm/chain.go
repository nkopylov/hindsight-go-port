package llm

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

const maxCooldown = time.Hour

// chain routes the calls of a Provider across its members by the strategy. A member that failed is
// tried last until its cooldown is over.
type chain struct {
	members  []*Provider
	strategy config.LLMStrategy
	now      func() time.Time

	mu       sync.Mutex
	weights  []int
	current  []int // the running totals of the smooth weighted round-robin
	failures []int
	until    []time.Time
}

// NewChain is a provider that calls members by the strategy. It carries the name, model and
// implementation of the primary, member 0.
func NewChain(members []*Provider, strategy config.LLMStrategy) (*Provider, error) {
	n := len(members)
	weights := strategy.Weights
	if weights == nil {
		weights = make([]int, n)
		for i := range weights {
			weights[i] = 1
		}
	}
	if len(weights) != n {
		return nil, &config.Error{Msg: fmt.Sprintf("LLM strategy 'weights' has %d entries but the chain has %d members "+
			"(primary + indexed); they must match.", len(weights), n)}
	}
	for _, r := range strategy.Routes {
		if r.Member >= n {
			return nil, &config.Error{Msg: fmt.Sprintf("LLM metadata route %s=%s selects member %d, but the chain has members 0..%d.",
				r.Key, pyval.Repr(r.Value), r.Member, n-1)}
		}
	}
	p := *members[0]
	p.chain = &chain{members: members, strategy: strategy, now: clock.MonoNow,
		weights: weights, current: make([]int, n), failures: make([]int, n), until: make([]time.Time, n)}
	return &p, nil
}

// order is the members one request tries. Metadata routing picks a member before the call
// (RouteFor), so what reaches the chain itself stays on the primary.
func (c *chain) order() []int {
	if c.strategy.Mode == config.LLMMetadata {
		return []int{0}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	start := 0
	if c.strategy.Mode == config.LLMRoundRobin {
		start = c.next()
	}
	order := make([]int, len(c.members))
	for i := range order {
		order[i] = (start + i) % len(order)
	}
	now := c.now()
	sort.SliceStable(order, func(a, b int) bool {
		return !c.until[order[a]].After(now) && c.until[order[b]].After(now)
	})
	return order
}

func (c *chain) next() int {
	best, total := 0, 0
	for i, w := range c.weights {
		total += w
		c.current[i] += w
		if c.current[i] > c.current[best] {
			best = i
		}
	}
	c.current[best] -= total
	return best
}

// coolDown records a failure of member i and returns how long it is tried last. A member that is
// already cooling keeps its time: calls failing together are one outage.
func (c *chain) coolDown(i int) time.Duration {
	if c.strategy.CooldownSeconds == 0 || len(c.members) == 1 {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.until[i].After(now) {
		return c.until[i].Sub(now)
	}
	c.failures[i]++
	s := math.Min(math.Ldexp(float64(c.strategy.CooldownSeconds), c.failures[i]-1), maxCooldown.Seconds())
	d := time.Duration(s * float64(time.Second))
	c.until[i] = now.Add(d)
	return d
}

func (c *chain) recovered(i int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	was := c.failures[i] > 0
	c.failures[i], c.until[i] = 0, time.Time{}
	return was
}

// dispatch calls the members in order until one gives a reply accept takes (nil: any). A refused
// reply is returned when no other member does better, so the caller's own handling of it applies.
func dispatch[T any](ctx context.Context, c *chain, method string, call func(*Provider) (T, error), accept func(T) bool) (T, error) {
	var zero, rejected T
	var anyRejected bool
	var last error
	var reset *RateLimitResetError
	order := c.order()
	for pos, i := range order {
		m := c.members[i]
		next := "; no members left"
		if left := len(order) - pos - 1; left > 0 {
			next = fmt.Sprintf("; trying next member (%d left)", left)
		}
		who := fmt.Sprintf("LLM member %d (%s/%s)", i, m.Name, m.Model)
		res, err := call(m)
		if err == nil {
			if accept != nil && !accept(res) {
				slog.WarnContext(ctx, who+" gave an unusable reply on "+method+next)
				rejected, anyRejected = res, true
				continue
			}
			if c.recovered(i) {
				slog.InfoContext(ctx, who+" recovered")
			}
			return res, nil
		}
		outer := pyOuter(err)
		if _, tooLong := outer.(*OutputTooLongError); tooLong || ctx.Err() != nil {
			return zero, err
		}
		if e, ok := outer.(*RateLimitResetError); !ok {
			last = err
		} else if reset == nil || e.RetryAt.Before(reset.RetryAt) {
			reset = e
		}
		cooling := ""
		if d := c.coolDown(i); d > 0 {
			cooling = fmt.Sprintf("; trying it last for %.0fs", d.Seconds())
		}
		slog.WarnContext(ctx, who+" failed on "+method+": "+err.Error()+cooling+next)
	}
	switch {
	case anyRejected:
		return rejected, nil
	case last != nil:
		return zero, last
	}
	return zero, reset
}

func (c *chain) call(ctx context.Context, r Request) (Result, error) {
	return dispatch(ctx, c, "call", func(m *Provider) (Result, error) { return m.Call(ctx, r) }, r.AcceptReply)
}

func (c *chain) callWithTools(ctx context.Context, tp ToolCallParams) (*ToolCallResult, error) {
	usable := func(r *ToolCallResult) bool {
		if len(r.ToolCalls) == 0 && (r.Content == nil || pyfmt.Strip(*r.Content) == "") {
			return false
		}
		return tp.AcceptReply == nil || tp.AcceptReply(r)
	}
	return dispatch(ctx, c, "call_with_tools", func(m *Provider) (*ToolCallResult, error) { return m.CallWithTools(ctx, tp) }, usable)
}

// verify probes the primary strictly; another member that fails is only logged.
func (c *chain) verify(ctx context.Context) error {
	if err := c.members[0].VerifyConnection(ctx); err != nil {
		return err
	}
	for _, m := range c.members[1:] {
		if err := m.VerifyConnection(ctx); err != nil {
			if ctx.Err() != nil {
				return err
			}
			slog.WarnContext(ctx, fmt.Sprintf("Failover LLM member %s/%s failed connection verification: %s. "+
				"It will be tried at request time if the primary fails.", m.Name, m.Model, err))
		}
	}
	return nil
}

// RouteFor is the member the metadata of a retained item selects under the metadata strategy, p
// itself when no route matches.
func (p *Provider) RouteFor(metadata *pyjson.OrderedMap) *Provider {
	if p.chain == nil || metadata == nil {
		return p
	}
	for _, r := range p.chain.strategy.Routes {
		if v, _ := metadata.Get(r.Key); routeMatches(v, r.Value) {
			return p.chain.members[r.Member]
		}
	}
	return p
}

func routeMatches(actual any, want string) bool {
	switch v := actual.(type) {
	case nil, *pyjson.OrderedMap:
		return false
	case []any:
		for _, x := range v {
			if routeMatches(x, want) {
				return true
			}
		}
		return false
	case string:
		return v == want
	case bool:
		return pyfmt.Lower(pyval.Repr(v)) == pyfmt.Lower(want)
	}
	return pyval.Repr(actual) == want
}
