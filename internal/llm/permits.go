package llm

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm/permitwait"
	"github.com/nkopylov/hindsight-go-port/internal/llm/semaphore"
)

var mentalModelRefreshScopes = []string{"refresh_mental_model", "dry_run_refresh_mental_model", "mental_model_delta_ops"}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// ScopeOperation is the per-operation concurrency bucket of a call scope, "" for none. A call
// running under a mental-model refresh operation belongs to the refresh bucket whatever its scope.
func ScopeOperation(scope, operation string) string {
	if operation != "" && hasAnyPrefix(operation, mentalModelRefreshScopes) {
		return "mental_model_refresh"
	}
	switch {
	case hasAnyPrefix(scope, mentalModelRefreshScopes):
		return "mental_model_refresh"
	case strings.HasPrefix(scope, "retain"):
		return "retain"
	case strings.HasPrefix(scope, "reflect"):
		return "reflect"
	case strings.HasPrefix(scope, "consolidation"):
		return "consolidation"
	}
	return ""
}

// CallSite is where a call comes from: the semaphore lane it queues in and the operation it runs
// under.
type CallSite struct {
	Lane      semaphore.Lane
	Operation string
}

type callSiteKey struct{}

func WithCallSite(ctx context.Context, cs CallSite) context.Context {
	return context.WithValue(ctx, callSiteKey{}, cs)
}

func CallSiteFrom(ctx context.Context) CallSite {
	cs, _ := ctx.Value(callSiteKey{}).(CallSite)
	return cs
}

type backgroundKey struct{}

// MarkBackground marks ctx as a background worker task: its LLM calls queue in the background
// lane and yield the next free permit to any waiting live request.
func MarkBackground(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundKey{}, true)
}

// InBackground reports whether ctx runs a background worker task.
func InBackground(ctx context.Context) bool {
	b, _ := ctx.Value(backgroundKey{}).(bool)
	return b
}

// Permits is the global LLM cap plus the optional per-operation caps composed with it.
type Permits struct {
	global *semaphore.Semaphore
	perOp  map[string]*semaphore.Semaphore
}

// NewPermits builds the caps from the static config; a per-operation cap must be positive.
func NewPermits(c *config.StaticConfig) (*Permits, error) {
	p := &Permits{global: semaphore.New(c.LLMMaxConcurrent), perOp: map[string]*semaphore.Semaphore{}}
	for _, op := range []struct {
		name, env string
		value     *int
	}{
		{"retain", "HINDSIGHT_API_RETAIN_LLM_MAX_CONCURRENT", c.RetainLLMMaxConcurrent},
		{"reflect", "HINDSIGHT_API_REFLECT_LLM_MAX_CONCURRENT", c.ReflectLLMMaxConcurrent},
		{"consolidation", "HINDSIGHT_API_CONSOLIDATION_LLM_MAX_CONCURRENT", c.ConsolidationLLMMaxConcurrent},
		{"mental_model_refresh", "HINDSIGHT_API_MENTAL_MODEL_REFRESH_LLM_MAX_CONCURRENT", c.MentalModelRefreshLLMMaxConcurrent},
	} {
		if op.value == nil {
			continue
		}
		if *op.value <= 0 {
			return nil, fmt.Errorf("%s must be a positive integer, got %d", op.env, *op.value)
		}
		p.perOp[op.name] = semaphore.New(*op.value)
	}
	return p, nil
}

var (
	sharedMu sync.Mutex
	shared   = map[*config.StaticConfig]*Permits{}
)

// SharedPermits is the one set of caps of the process for c: LLM_MAX_CONCURRENT bounds the calls of
// all operations together, so every LLM built from c must take its permits here.
func SharedPermits(c *config.StaticConfig) (*Permits, error) {
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if p := shared[c]; p != nil {
		return p, nil
	}
	p, err := NewPermits(c)
	if err == nil {
		shared[c] = p
	}
	return p, err
}

// For is the semaphores a call takes, per-operation first.
func (p *Permits) For(scope, operation string) []*semaphore.Semaphore {
	if s, ok := p.perOp[ScopeOperation(scope, operation)]; ok {
		return []*semaphore.Semaphore{s, p.global}
	}
	return []*semaphore.Semaphore{p.global}
}

// Acquire takes the scope's permits in order for the call site in ctx; release returns them in
// reverse order. The time spent queued is reported to the limits that exclude it.
func (p *Permits) Acquire(ctx context.Context, scope string) (release func(), err error) {
	defer permitwait.Waiting(ctx)()
	cs := CallSiteFrom(ctx)
	cs.Lane.Background = cs.Lane.Background || InBackground(ctx)
	sems := p.For(scope, cs.Operation)
	held := make([]*semaphore.Semaphore, 0, len(sems))
	release = func() {
		for i := len(held) - 1; i >= 0; i-- {
			held[i].Release()
		}
	}
	for _, s := range sems {
		if err := s.Acquire(ctx, cs.Lane); err != nil {
			release()
			return nil, err
		}
		held = append(held, s)
	}
	return release, nil
}
