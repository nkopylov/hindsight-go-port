package providers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// Default is the operation of the global LLM settings.
const Default = "default"

// member is one model of an operation: cfg holds its settings as the global LLM settings.
type member struct {
	env      string // the variables' prefix, "" for the primary
	cfg      *config.Config
	defaults llm.CallDefaults
}

func (m member) provider(permits *llm.Permits, clk clock.Clock, rec llm.Recorder) (*llm.Provider, error) {
	impl, name, model, err := New(m.cfg, m.defaults.Timeout, clk, rec)
	if err != nil {
		if m.env == "" {
			return nil, err
		}
		if setting, ok := strings.CutPrefix(err.Error(), "HINDSIGHT_API_LLM_"); ok && !strings.HasPrefix(setting, "CLAUDE_CODE_") {
			return nil, errors.New(m.env + setting)
		}
		return nil, fmt.Errorf("%sPROVIDER: %w", m.env, err)
	}
	return &llm.Provider{Name: name, Model: model, Impl: impl, Defaults: m.defaults,
		StrictSchema: m.cfg.Static.LLMStrictSchema, Permits: permits, Recorder: rec, Vision: m.cfg.Static.LLMVision}, nil
}

func primary(c *config.Config, op string) member {
	d := llm.ResolveOperationDefaults(&c.Static)
	switch op {
	case Retain:
		return member{cfg: ForOperation(c, op), defaults: d.Retain}
	case Reflect:
		return member{cfg: ForOperation(c, op), defaults: d.Reflect}
	case Consolidation:
		return member{cfg: ForOperation(c, op), defaults: d.Consolidation}
	case MentalModelRefresh:
		return member{cfg: ForOperation(c, op), defaults: d.MentalModelRefresh}
	}
	return member{cfg: c, defaults: d.Default}
}

// extra is chain member m of an operation with the call defaults d. What m leaves unset is the global
// setting, except the base URL, the extra body and the service tiers of OpenAI, Groq and Bedrock: those
// belong to the global provider.
func extra(c *config.Config, m config.LLMMember, d llm.CallDefaults) member {
	oc := *c
	s := &oc.Static
	s.LLMProvider, s.LLMAPIKey, s.LLMModel, s.LLMBaseURL = m.Provider, m.APIKey, m.Model, m.BaseURL
	s.LLMReasoningEffort = or(m.ReasoningEffort, s.LLMReasoningEffort)
	s.LLMCacheAffinity = or(m.CacheAffinity, s.LLMCacheAffinity)
	s.LLMGeminiServiceTier = or(m.GeminiServiceTier, s.LLMGeminiServiceTier)
	s.LLMExtraBody = m.ExtraBody
	if jsonTruthy(m.DefaultHeaders) {
		s.LLMDefaultHeaders = m.DefaultHeaders
	}
	s.LLMOpenaiServiceTier, s.LLMGroqServiceTier, s.LLMBedrockServiceTier = nil, "", m.BedrockTier
	s.LLMVertexaiProjectID = or(m.VertexaiProject, s.LLMVertexaiProjectID)
	s.LLMVertexaiRegion = deref(or(m.VertexaiRegion, &s.LLMVertexaiRegion))
	s.LLMVertexaiServiceAccountKey = or(m.VertexaiKeyFile, s.LLMVertexaiServiceAccountKey)
	s.LLMCodexHome = or(m.CodexHome, s.LLMCodexHome)
	if m.Timeout != nil {
		d.Timeout = m.Timeout
	}
	if m.MaxRetries != nil {
		d.MaxRetries = m.MaxRetries
	}
	return member{env: m.Env, cfg: &oc, defaults: d}
}

func chainSettings(s *config.StaticConfig, op string) ([]config.LLMMember, *config.LLMStrategy) {
	switch op {
	case Retain:
		return s.RetainLLMMembers, s.RetainLLMStrategy
	case Reflect:
		return s.ReflectLLMMembers, s.ReflectLLMStrategy
	case Consolidation:
		return s.ConsolidationLLMMembers, s.ConsolidationLLMStrategy
	case MentalModelRefresh:
		return s.MentalModelRefreshLLMMembers, s.MentalModelRefreshLLMStrategy
	}
	return s.LLMMembers, s.LLMStrategy
}

// chain is op's models and its strategy, nil when only the primary is called. The members and the
// strategy each fall back to the global ones, the refresh's to reflect's first.
func chain(c *config.Config, op string) ([]member, *config.LLMStrategy, error) {
	members, strategy := chainSettings(&c.Static, op)
	if strategy != nil && strategy.Mode == config.LLMMetadata && op != Default && op != Retain {
		return nil, nil, &config.Error{Msg: fmt.Sprintf("The 'metadata' LLM strategy is only supported for retain, but "+
			"HINDSIGHT_API_%s_LLM_STRATEGY sets it for %s. Routing reads the metadata of the item being retained, which %s does "+
			"not have. Remove the override to let %s use the global strategy, or give it 'failover'/'round-robin'.",
			strings.ToUpper(op), op, op, op)}
	}
	fallbacks := []string{Default}
	if op == MentalModelRefresh {
		fallbacks = []string{Reflect, Default}
	}
	for _, f := range fallbacks {
		m, s := chainSettings(&c.Static, f)
		if len(members) == 0 {
			members = m
		}
		if strategy == nil {
			strategy = s
		}
	}
	first := primary(c, op)
	if strategy == nil || len(members) == 0 {
		return []member{first}, nil, nil
	}
	out := []member{first}
	for _, m := range members {
		out = append(out, extra(c, m, first.defaults))
	}
	return out, strategy, nil
}

// LLM is op's model with its call defaults, timeout, the shared permits and rec (nil: untraced), or
// the chain of its models.
func LLM(c *config.Config, op string, clk clock.Clock, rec llm.Recorder) (*llm.Provider, error) {
	members, strategy, err := chain(c, op)
	if err != nil {
		return nil, err
	}
	permits, err := llm.SharedPermits(&c.Static)
	if err != nil {
		return nil, err
	}
	built := make([]*llm.Provider, len(members))
	for i, m := range members {
		if built[i], err = m.provider(permits, clk, rec); err != nil {
			return nil, err
		}
		built[i].Router = router(c, permits, clk, rec)
	}
	if strategy == nil {
		return built[0], nil
	}
	return llm.NewChain(built, *strategy)
}

// CheckChain refuses what would stop op's chain beyond its primary model.
func CheckChain(c *config.Config, op string) error {
	members, strategy, err := chain(c, op)
	if err != nil || strategy == nil {
		return err
	}
	built := make([]*llm.Provider, len(members))
	built[0] = &llm.Provider{}
	for i, m := range members[1:] {
		if built[i+1], err = m.provider(nil, clock.Real{}, nil); err != nil {
			return err
		}
	}
	_, err = llm.NewChain(built, *strategy)
	return err
}

// OwnRefreshLLM reports whether the mental model refresh calls an LLM of its own instead of reflect's.
func OwnRefreshLLM(s *config.StaticConfig) bool {
	d := llm.ResolveOperationDefaults(s)
	return RefreshOverride(s) || *d.MentalModelRefresh.Timeout != *d.Reflect.Timeout
}

const probeTimeout = 10 * time.Second

// VerifyStartup probes each distinct model of every operation, all at once, unless
// SKIP_LLM_VERIFICATION: a failure is logged and the server starts anyway.
func VerifyStartup(ctx context.Context, c *config.Config, clk clock.Clock, rec llm.Recorder) {
	if c.Static.SkipLLMVerification {
		return
	}
	seen := map[[3]string]bool{}
	var wg sync.WaitGroup
	for _, op := range []string{Default, Retain, Reflect, Consolidation, MentalModelRefresh} {
		members, strategy, err := chain(c, op)
		if err != nil {
			slog.Warn(fmt.Sprintf("LLM connection verification skipped: %v", err))
			continue
		}
		for _, m := range members {
			s := &m.cfg.Static
			key := [3]string{s.LLMProvider, s.LLMModel, deref(s.LLMBaseURL)}
			if seen[key] {
				continue
			}
			seen[key] = true
			name := strings.ReplaceAll(op, "_", " ")
			if strategy != nil {
				name += " (" + s.LLMProvider + "/" + s.LLMModel + ")"
			}
			wg.Go(func() { verify(ctx, name, m, clk, rec) })
		}
	}
	wg.Wait()
}

func verify(ctx context.Context, name string, m member, clk clock.Clock, rec llm.Recorder) {
	p, err := m.provider(nil, clk, rec)
	if err != nil {
		slog.Warn(fmt.Sprintf("LLM connection verification skipped: %v", err))
		return
	}
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	if err := p.VerifyConnection(pctx); err != nil {
		reason := err.Error()
		if errors.Is(err, context.DeadlineExceeded) {
			reason = "no answer within 10s"
		}
		slog.Warn(fmt.Sprintf("LLM connection verification failed for '%s' config: %s. Server will start but "+
			"LLM-dependent operations may fail until the provider is available.", name, reason))
	}
}
