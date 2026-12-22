package llm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// chainFake is a member whose replies and failures are named by outcome.
type chainFake struct {
	mu       sync.Mutex
	outcome  string
	calls    int
	verified int
	gate     chan struct{}
	onCall   func()
}

func (f *chainFake) reply() (string, error) {
	f.mu.Lock()
	f.calls++
	outcome := f.outcome
	f.mu.Unlock()
	if f.onCall != nil {
		f.onCall()
	}
	if f.gate != nil {
		<-f.gate
	}
	kind, arg, _ := strings.Cut(outcome, ":")
	switch kind {
	case "fail":
		return "", errors.New(arg)
	case "toolong":
		return "", fmt.Errorf("wrapped: %w", &OutputTooLongError{Msg: "too long"})
	case "reset":
		h, _ := strconv.Atoi(arg)
		return "", &RateLimitResetError{RetryAt: time.Date(2026, 1, 1, h, 0, 0, 0, time.UTC), Msg: "reset in " + arg + "h"}
	}
	return outcome, nil
}

func (f *chainFake) Call(context.Context, CallParams) (Result, error) {
	s, err := f.reply()
	return Result{Content: s}, err
}

func (f *chainFake) CallWithTools(context.Context, ToolCallParams) (*ToolCallResult, error) {
	s, err := f.reply()
	if err != nil {
		return nil, err
	}
	switch s {
	case "empty":
		return &ToolCallResult{FinishReason: "stop"}, nil
	case "blank":
		s = " \n"
	case "call":
		return &ToolCallResult{Content: &s, ToolCalls: []ToolCall{{ID: "c", Name: "recall", Arguments: pyjson.NewOrderedMap()}}}, nil
	}
	return &ToolCallResult{Content: &s, FinishReason: "stop"}, nil
}

func (f *chainFake) VerifyConnection(context.Context) error {
	f.verified++
	_, err := f.reply()
	return err
}
func (f *chainFake) SupportsAttemptScopedConcurrency() bool { return true }
func (f *chainFake) Cleanup() error                         { return nil }

var (
	failover   = config.LLMStrategy{Mode: config.LLMFailover, CooldownSeconds: 60}
	roundRobin = config.LLMStrategy{Mode: config.LLMRoundRobin, CooldownSeconds: 60}
)

type chainRig struct {
	*Provider
	fakes []*chainFake
	at    time.Time
}

func newChainRig(t *testing.T, s config.LLMStrategy, outcomes ...string) *chainRig {
	t.Helper()
	r := &chainRig{at: time.Unix(1000, 0)}
	var members []*Provider
	for i, o := range outcomes {
		f := &chainFake{outcome: o}
		r.fakes = append(r.fakes, f)
		members = append(members, &Provider{Name: fmt.Sprintf("p%d", i), Model: fmt.Sprintf("m%d", i), Impl: f})
	}
	p, err := NewChain(members, s)
	if err != nil {
		t.Fatal(err)
	}
	p.chain.now = func() time.Time { return r.at }
	r.Provider = p
	return r
}

func (r *chainRig) calls() (out []int) {
	for _, f := range r.fakes {
		out = append(out, f.calls)
	}
	return out
}

// ask is one call: the reply text, or the error's.
func (r *chainRig) ask(accept func(Result) bool) string {
	res, err := r.Call(context.Background(), Request{AcceptReply: accept})
	if err != nil {
		return "error " + err.Error()
	}
	return res.Content.(string)
}

func (r *chainRig) askTools(accept func(*ToolCallResult) bool) string {
	res, err := r.CallWithTools(context.Background(), ToolCallParams{AcceptReply: accept})
	switch {
	case err != nil:
		return "error " + err.Error()
	case res.Content == nil:
		return "<nil>"
	}
	return *res.Content
}

func hasFacts(r Result) bool { return strings.HasPrefix(r.Content.(string), "facts") }

// The single-request tests of the original's test_multi_llm_provider.py.
func TestChainOneRequest(t *testing.T) {
	for _, c := range []struct {
		name     string
		s        config.LLMStrategy
		outcomes []string
		tools    bool
		accept   func(Result) bool
		want     string
		calls    []int
	}{
		{"primary on success", failover, []string{"RA", "RB"}, false, nil, "RA", []int{1, 0}},
		{"advances after a failure", failover, []string{"fail:down", "RB"}, false, nil, "RB", []int{1, 1}},
		{"last error when all fail", failover, []string{"fail:first", "fail:last"}, false, nil, "error last", []int{1, 1}},
		{"earliest reset", failover, []string{"reset:2", "reset:72"}, false, nil, "error reset in 2h", []int{1, 1}},
		{"earliest reset is second", failover, []string{"reset:72", "reset:2"}, false, nil, "error reset in 2h", []int{1, 1}},
		{"plain failure wins over a reset", failover, []string{"fail:blip", "reset:72"}, false, nil, "error blip", []int{1, 1}},
		{"tools fail over", failover, []string{"fail:down", "call"}, true, nil, "call", []int{1, 1}},
		{"empty tool reply", failover, []string{"empty", "call"}, true, nil, "call", []int{1, 1}},
		{"blank tool reply", failover, []string{"blank", "call"}, true, nil, "call", []int{1, 1}},
		{"text tool reply is kept", failover, []string{"The answer.", "call"}, true, nil, "The answer.", []int{1, 0}},
		{"every tool reply empty", failover, []string{"empty", "empty"}, true, nil, "<nil>", []int{1, 1}},
		{"refused reply", failover, []string{"schema", "facts"}, false, hasFacts, "facts", []int{1, 1}},
		{"every reply refused", failover, []string{"schema", "props"}, false, hasFacts, "props", []int{1, 1}},
		{"refused, then a failure", failover, []string{"schema", "fail:down"}, false, hasFacts, "schema", []int{1, 1}},
		{"no check takes every reply", failover, []string{"schema", "facts"}, false, nil, "schema", []int{1, 0}},
		{"output too long stops", failover, []string{"toolong", "RB"}, false, nil, "error wrapped: too long", []int{1, 0}},
		{"round-robin falls over", roundRobin, []string{"fail:down", "RB"}, false, nil, "RB", []int{1, 1}},
		{"metadata stays on the primary", config.LLMStrategy{Mode: config.LLMMetadata}, []string{"fail:down", "RB"}, false, nil, "error down", []int{1, 0}},
	} {
		r := newChainRig(t, c.s, c.outcomes...)
		got := ""
		if c.tools {
			got = r.askTools(nil)
		} else {
			got = r.ask(c.accept)
		}
		if got != c.want || !slices.Equal(r.calls(), c.calls) {
			t.Errorf("%s: %q after calls %v, want %q after %v", c.name, got, r.calls(), c.want, c.calls)
		}
	}
}

func TestChainCooldown(t *testing.T) {
	r := newChainRig(t, failover, "fail:quota", "RB")
	step := func(seconds int, outcome, want string, calls ...int) {
		t.Helper()
		r.at = r.at.Add(time.Duration(seconds) * time.Second)
		if outcome != "" {
			r.fakes[0].outcome = outcome
		}
		if got := r.ask(nil); got != want || !slices.Equal(r.calls(), calls) {
			t.Fatalf("%q after calls %v, want %q after %v", got, r.calls(), want, calls)
		}
	}
	step(0, "", "RB", 1, 1)
	step(59, "", "RB", 1, 2)
	step(2, "", "RB", 2, 3) // probed again, now cooling for 120 s
	step(119, "", "RB", 2, 4)
	step(2, "RA", "RA", 3, 4)
	step(0, "fail:again", "RB", 4, 5) // the success started the count anew
	step(61, "", "RB", 5, 6)
}

func TestChainCooldownIsCapped(t *testing.T) {
	r := newChainRig(t, config.LLMStrategy{Mode: config.LLMFailover, CooldownSeconds: 60}, "fail:down", "RB")
	for range 2000 {
		if d := r.chain.coolDown(0); d <= 0 || d > time.Hour {
			t.Fatalf("cooldown %v", d)
		}
		r.at = r.at.Add(2 * time.Hour)
	}
}

func TestChainCoolingMembersAreStillTried(t *testing.T) {
	r := newChainRig(t, failover, "fail:a", "fail:b")
	r.ask(nil)
	r.fakes[0].outcome = "RA"
	if got := r.ask(nil); got != "RA" || !slices.Equal(r.calls(), []int{2, 1}) {
		t.Errorf("%q after calls %v", got, r.calls())
	}
}

func TestChainConcurrentFailuresCoolOnce(t *testing.T) {
	r := newChainRig(t, failover, "fail:down", "RB")
	r.fakes[0].gate = make(chan struct{})
	var started, done sync.WaitGroup
	started.Add(10)
	r.fakes[0].onCall = started.Done
	for range 10 {
		done.Go(func() { r.ask(nil) })
	}
	started.Wait()
	close(r.fakes[0].gate)
	done.Wait()
	r.fakes[0].onCall = nil
	r.at = r.at.Add(61 * time.Second)
	if r.ask(nil); r.fakes[0].calls != 11 {
		t.Errorf("%d calls of the primary, want 11", r.fakes[0].calls)
	}
}

func TestChainCooldownZero(t *testing.T) {
	r := newChainRig(t, config.LLMStrategy{Mode: config.LLMFailover}, "fail:down", "RB")
	for range 3 {
		r.ask(nil)
	}
	if !slices.Equal(r.calls(), []int{3, 3}) {
		t.Errorf("calls %v", r.calls())
	}
}

// A refused reply is this input's failure, not the member's: it stays first.
func TestChainRefusalDoesNotCool(t *testing.T) {
	r := newChainRig(t, failover, "schema", "facts")
	r.ask(hasFacts)
	r.fakes[0].outcome = "facts 0"
	if got := r.ask(hasFacts); got != "facts 0" || !slices.Equal(r.calls(), []int{2, 1}) {
		t.Errorf("%q after calls %v", got, r.calls())
	}
	r = newChainRig(t, failover, "empty", "call")
	r.askTools(nil)
	r.fakes[0].outcome = "call"
	if r.askTools(nil); !slices.Equal(r.calls(), []int{2, 1}) {
		t.Errorf("tools: calls %v", r.calls())
	}
}

func TestChainStopsWhenTheCallerIsGone(t *testing.T) {
	r := newChainRig(t, failover, "fail:down", "RB")
	ctx, cancel := context.WithCancel(context.Background())
	r.fakes[0].onCall = cancel
	if _, err := r.Call(ctx, Request{}); err == nil || !slices.Equal(r.calls(), []int{1, 0}) {
		t.Errorf("error %v after calls %v", err, r.calls())
	}
}

func TestChainRoundRobin(t *testing.T) {
	r := newChainRig(t, roundRobin, "RA", "RB", "RC")
	for range 3 {
		r.ask(nil)
	}
	if !slices.Equal(r.calls(), []int{1, 1, 1}) {
		t.Errorf("calls %v", r.calls())
	}
	for _, c := range []struct {
		weights []int
		n       int
		want    []int
	}{{[]int{3, 1}, 8, []int{6, 2}}, {[]int{5, 1}, 6, []int{5, 1}}} {
		r = newChainRig(t, config.LLMStrategy{Mode: config.LLMRoundRobin, Weights: c.weights}, "RA", "RB")
		for range c.n {
			r.ask(nil)
		}
		if !slices.Equal(r.calls(), c.want) {
			t.Errorf("weights %v: calls %v, want %v", c.weights, r.calls(), c.want)
		}
	}
}

func TestNewChainRefusals(t *testing.T) {
	members := []*Provider{{}, {}}
	for want, s := range map[string]config.LLMStrategy{
		"LLM strategy 'weights' has 3 entries but the chain has 2 members (primary + indexed); they must match.": {Mode: config.LLMRoundRobin, Weights: []int{1, 1, 1}},
		"LLM metadata route tier='gold' selects member 2, but the chain has members 0..1.": {Mode: config.LLMMetadata,
			Routes: []config.LLMRoute{{Key: "tier", Value: "gold", Member: 2}}},
	} {
		if _, err := NewChain(members, s); err == nil || err.Error() != want {
			t.Errorf("got %v, want %s", err, want)
		}
	}
}

func TestChainIsItsPrimaryElsewhere(t *testing.T) {
	r := newChainRig(t, failover, "RA", "RB")
	if r.Name != "p0" || r.Model != "m0" || r.Impl != Interface(r.fakes[0]) {
		t.Errorf("%s/%s", r.Name, r.Model)
	}
}

func TestChainVerifyConnection(t *testing.T) {
	r := newChainRig(t, failover, "fail:down", "RB")
	if err := r.VerifyConnection(context.Background()); err == nil {
		t.Error("a failed primary is not reported")
	}
	r = newChainRig(t, failover, "RA", "fail:down")
	if err := r.VerifyConnection(context.Background()); err != nil || r.fakes[0].verified != 1 || r.fakes[1].verified != 1 {
		t.Errorf("%v, verified %d and %d", err, r.fakes[0].verified, r.fakes[1].verified)
	}
}

func TestRouteFor(t *testing.T) {
	s := config.LLMStrategy{Mode: config.LLMMetadata, Routes: []config.LLMRoute{{Key: "tier", Value: "gold", Member: 1}, {Key: "pii", Value: "true", Member: 2}}}
	r := newChainRig(t, s, "RA", "RB", "RC")
	for text, want := range map[string]int{
		`{"tier": "gold", "pii": true}`: 1, `{"pii": true}`: 2, `{"pii": "TRUE"}`: 0, `{"tier": ["x", "gold"]}`: 1,
		`{"tier": "silver"}`: 0, `{}`: 0, `{"tier": null}`: 0, `{"tier": {"gold": 1}}`: 0,
	} {
		v, err := pyjson.LoadsString(text)
		if err != nil {
			t.Fatal(err)
		}
		got := r.RouteFor(v.(*pyjson.OrderedMap))
		if want == 0 && got != r.Provider || want > 0 && got != r.chain.members[want] {
			t.Errorf("%s: %s, want member %d", text, got.Name, want)
		}
	}
	if r.RouteFor(nil) != r.Provider {
		t.Error("no metadata: not the chain itself")
	}
}

type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) Enabled(context.Context, slog.Level) bool { return true }
func (l *logLines) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, r.Message)
	return nil
}
func (l *logLines) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *logLines) WithGroup(string) slog.Handler      { return l }

func captureLogs(t *testing.T) *logLines {
	t.Helper()
	old := slog.Default()
	l := &logLines{}
	slog.SetDefault(slog.New(l))
	t.Cleanup(func() { slog.SetDefault(old) })
	return l
}

func TestChainLogs(t *testing.T) {
	l := captureLogs(t)
	r := newChainRig(t, failover, "fail:down", "schema", "facts")
	r.ask(hasFacts)
	r.at = r.at.Add(time.Hour)
	r.fakes[0].outcome = "facts"
	r.ask(hasFacts)
	want := []string{
		"LLM member 0 (p0/m0) failed on call: down; trying it last for 60s; trying next member (2 left)",
		"LLM member 1 (p1/m1) gave an unusable reply on call; trying next member (1 left)",
		"LLM member 0 (p0/m0) recovered",
	}
	if !slices.Equal(l.lines, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(l.lines, "\n"), strings.Join(want, "\n"))
	}
}
