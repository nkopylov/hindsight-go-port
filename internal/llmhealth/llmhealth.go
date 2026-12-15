// Package llmhealth is the per-bank LLM connectivity probe: one minimal call to each LLM that
// retain, consolidation and reflect would use, reporting a status only.
package llmhealth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// Statuses of LlmOperationHealth.
const (
	Connected     = "connected"
	NotConfigured = "not_configured"
	AuthFailed    = "auth_failed"
	Unreachable   = "unreachable"
	Timeout       = "timeout"
)

// ProbeTimeout bounds one probe.
var ProbeTimeout = 10 * time.Second

var authMarkers = []string{
	"401", "403", "unauthorized", "invalid api key", "invalid_api_key", "incorrect api key",
	"api key not valid", "api_key_invalid", "authentication", "permission denied", "permissiondenied",
}

// LLM is one operation's LLM: its identity (the probe's dedup key) and its connection check.
type LLM struct {
	Provider, Model, BaseURL, APIKey string
	Verify                           func(ctx context.Context) error
}

func (l LLM) key() [4]string { return [4]string{l.Provider, l.Model, l.BaseURL, l.APIKey} }

// Operation is an operation name with its LLM.
type Operation struct {
	Name string
	LLM  LLM
}

// Result is one operation's status; LatencyMs is nil when nothing was called.
type Result struct {
	Operation string
	OK        bool
	Status    string
	LatencyMs *float64
}

// Check probes each distinct LLM once, in order, and fans the outcome out to its operations.
func Check(ctx context.Context, ops []Operation) []Result {
	probed := map[[4]string]Result{}
	out := make([]Result, 0, len(ops))
	for _, op := range ops {
		r, ok := probed[op.LLM.key()]
		if !ok {
			r = probe(ctx, op.LLM)
			probed[op.LLM.key()] = r
		}
		r.Operation = op.Name
		out = append(out, r)
	}
	return out
}

func probe(ctx context.Context, l LLM) Result {
	if l.Provider == "none" {
		return Result{Status: NotConfigured}
	}
	start := clock.MonoNow()
	pctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
	defer cancel()
	err := l.Verify(pctx)
	ms := float64(clock.Since(start)) / float64(time.Millisecond)
	switch {
	case err == nil:
		return Result{OK: true, Status: Connected, LatencyMs: &ms}
	case errors.Is(pctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil:
		return Result{Status: Timeout, LatencyMs: &ms}
	}
	slog.WarnContext(ctx, fmt.Sprintf("LLM connectivity probe failed (provider=%s): %s", l.Provider, err))
	status := Unreachable
	if IsAuthError(err) {
		status = AuthFailed
	}
	return Result{Status: status, LatencyMs: &ms}
}

// IsAuthError reports whether a probe failure looks like a rejected credential: a 401/403 status
// on one of the first six links of the chain, else an auth marker in their joined messages.
func IsAuthError(err error) bool {
	var texts []string
	for link, n := err, 0; link != nil && n < 6; link, n = errors.Unwrap(link), n+1 {
		if s, ok := link.(interface{ StatusCode() int }); ok && (s.StatusCode() == 401 || s.StatusCode() == 403) {
			return true
		}
		texts = append(texts, link.Error())
	}
	text := strings.ToLower(strings.Join(texts, " "))
	for _, m := range authMarkers {
		if strings.Contains(text, m) {
			return true
		}
	}
	return false
}

// Builder builds the implementation for a config whose global LLM settings are the operation's;
// timeout is the operation's call timeout.
type Builder func(c *config.Config, timeout *float64) (llm.Interface, error)

type overrides struct {
	provider, apiKey, model, baseURL, effort, affinity *string
	extraBody                                          config.JSON
	timeout                                            *float64
}

// Operations resolves the LLM of retain, consolidation and reflect: each setting is the
// operation's own when set and non-empty, else the global one.
func Operations(c *config.Config, build Builder) []Operation {
	s := &c.Static
	d := llm.ResolveOperationDefaults(s)
	groups := []struct {
		name string
		o    overrides
	}{
		{"retain", overrides{s.RetainLLMProvider, s.RetainLLMAPIKey, s.RetainLLMModel, s.RetainLLMBaseURL,
			s.RetainLLMReasoningEffort, s.RetainLLMCacheAffinity, s.RetainLLMExtraBody, d.Retain.Timeout}},
		{"consolidation", overrides{s.ConsolidationLLMProvider, s.ConsolidationLLMAPIKey, s.ConsolidationLLMModel,
			s.ConsolidationLLMBaseURL, s.ConsolidationLLMReasoningEffort, s.ConsolidationLLMCacheAffinity,
			s.ConsolidationLLMExtraBody, d.Consolidation.Timeout}},
		{"reflect", overrides{s.ReflectLLMProvider, s.ReflectLLMAPIKey, s.ReflectLLMModel, s.ReflectLLMBaseURL,
			s.ReflectLLMReasoningEffort, s.ReflectLLMCacheAffinity, s.ReflectLLMExtraBody, d.Reflect.Timeout}},
	}
	ops := make([]Operation, 0, len(groups))
	for _, g := range groups {
		oc := *c
		st := &oc.Static
		st.LLMProvider = deref(or(g.o.provider, &s.LLMProvider))
		st.LLMAPIKey = or(g.o.apiKey, s.LLMAPIKey)
		st.LLMModel = deref(or(g.o.model, &s.LLMModel))
		st.LLMBaseURL = or(g.o.baseURL, s.LLMBaseURL)
		st.LLMReasoningEffort = or(g.o.effort, s.LLMReasoningEffort)
		st.LLMCacheAffinity = or(g.o.affinity, s.LLMCacheAffinity)
		if jsonTruthy(g.o.extraBody) {
			st.LLMExtraBody = g.o.extraBody
		}
		timeout := g.o.timeout
		ops = append(ops, Operation{Name: g.name, LLM: LLM{
			Provider: strings.ToLower(st.LLMProvider), Model: st.LLMModel,
			BaseURL: deref(st.LLMBaseURL), APIKey: deref(st.LLMAPIKey),
			Verify: func(ctx context.Context) error {
				impl, err := build(&oc, timeout)
				if err != nil {
					return err
				}
				defer func() { _ = impl.Cleanup() }()
				return impl.VerifyConnection(ctx)
			},
		}})
	}
	return ops
}

func or(v, fallback *string) *string {
	if v != nil && *v != "" {
		return v
	}
	return fallback
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func jsonTruthy(raw config.JSON) bool {
	switch string(bytes.TrimSpace(raw)) {
	case "", "null", "{}", "[]", "false", "0", `""`:
		return false
	}
	return true
}
