package consolidation

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/configresolver"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	cprompts "github.com/nkopylov/hindsight-go-port/internal/prompts/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// Config is the resolved configuration a consolidation batch reads.
type Config struct {
	Scope           core.ScopeConfig
	OutputLanguage  string
	DefaultTimezone string
	RecallBudget    string
	RecallMaxTokens int

	Temperature         *float64
	StrictSchema        bool
	MaxCompletionTokens *int
	LLMMaxRetries       *int
	MaxAttempts         int
	// MaxOutageRetries is how many runs a provider outage may stop on one fact before it fails.
	MaxOutageRetries int

	DedupThreshold  float64
	DatabaseBackend string

	// HistoryEnabled and HistoryMaxEntries are the server-wide observation history settings.
	HistoryEnabled    bool
	HistoryMaxEntries int
	TextSearch        pg.TextSearch
	// SafetySettings is the bank's llm_gemini_safety_settings.
	SafetySettings any
	// UseDecisionModel lets the server's decision model settle easy facts.
	UseDecisionModel bool
}

// ConfigFromResolved reads a bank's resolved configuration.
func ConfigFromResolved(r *configresolver.Resolved) (*Config, error) {
	s := r.Static
	c := &Config{
		RecallBudget:        s.ConsolidationRecallBudget,
		RecallMaxTokens:     s.ConsolidationMaxTokens,
		Temperature:         s.LLMTemperatureConsolidation,
		StrictSchema:        s.LLMStrictSchemaConsolidation,
		MaxCompletionTokens: s.ConsolidationMaxCompletionTokens,
		LLMMaxRetries:       s.ConsolidationLLMMaxRetries,
		MaxAttempts:         s.ConsolidationMaxAttempts,
		MaxOutageRetries:    s.ConsolidationMaxOutageRetries,
		DedupThreshold:      s.ConsolidationDedupThreshold,
		DatabaseBackend:     s.DatabaseBackend,
		HistoryEnabled:      s.EnableObservationHistory,
		HistoryMaxEntries:   s.ObservationHistoryMaxEntries,
		TextSearch:          pg.TextSearch{Extension: s.TextSearchExtension, NativeLanguage: s.TextSearchExtensionNativeLanguage},
		SafetySettings:      r.Get(llm.SafetySettingsField),
	}
	c.UseDecisionModel, _ = r.Get("consolidation_use_decision_model").(bool)
	str := func(name string) (string, error) {
		switch v := r.Get(name).(type) {
		case nil:
			return "", nil
		case string:
			return v, nil
		default:
			return "", fmt.Errorf("consolidation: config %s is a %T", name, v)
		}
	}
	num := func(name string) (int64, error) {
		switch v := r.Get(name).(type) {
		case int64:
			return v, nil
		case int:
			return int64(v), nil
		case *big.Int:
			return v.Int64(), nil
		case bool:
			if v {
				return 1, nil
			}
			return 0, nil
		default:
			return 0, fmt.Errorf("consolidation: config %s is a %T", name, v)
		}
	}
	var err error
	if c.OutputLanguage, err = str("llm_output_language"); err != nil {
		return nil, err
	}
	if c.DefaultTimezone, err = str("default_timezone"); err != nil {
		return nil, err
	}
	if m, ok := r.Get("observations_mission").(string); ok {
		c.Scope.ObservationsMission = &m
	}
	c.Scope.ConsolidationStrategies = r.Get("consolidation_strategies")
	c.Scope.ObservationScopeLimits = r.Get("observation_scope_limits")
	if c.Scope.MaxObservationsPerScope, err = num("max_observations_per_scope"); err != nil {
		return nil, err
	}
	if c.Scope.ConsolidationSourceFactsMaxTokens, err = num("consolidation_source_facts_max_tokens"); err != nil {
		return nil, err
	}
	if c.Scope.ConsolidationSourceFactsMaxTokensPerObservation, err = num("consolidation_source_facts_max_tokens_per_observation"); err != nil {
		return nil, err
	}
	return c, nil
}

// ForScope is the configuration as one scope sees it: its winning strategy over the bank values.
func (c *Config) ForScope(factTags []string) (*Config, error) {
	sc, err := core.ConfigForScope(&c.Scope, factTags)
	if err != nil {
		return nil, err
	}
	out := *c
	out.Scope = *sc
	return &out, nil
}

func (c *Config) batchConfig() cprompts.BatchConfig {
	bc := cprompts.BatchConfig{OutputLanguage: c.OutputLanguage, DefaultTimezone: c.DefaultTimezone}
	if c.Scope.ObservationsMission != nil {
		bc.ObservationsMission = *c.Scope.ObservationsMission
	}
	return bc
}

// LLM is a consolidation LLM.
type LLM interface {
	Call(ctx context.Context, r llm.Request) (llm.Result, error)
}

// Embedder embeds texts in one call.
type Embedder interface {
	Embed(ctx context.Context, texts []string, inputType embeddings.InputType) ([][]float64, error)
}

// Configured is a provider bound to one operation run of a bank: its calls are traced to that run.
type Configured struct {
	P  *llm.Provider
	TC *llm.TraceContext
}

// WithConfig binds p to the run of operation on bankID, joining the bound run when it is the
// same one.
func WithConfig(ctx context.Context, p *llm.Provider, bankID, operation string) *Configured {
	return &Configured{P: p, TC: llm.OperationTraceContext(ctx, &bankID, &operation, nil)}
}

// Call runs one request under the bound run.
func (c *Configured) Call(ctx context.Context, r llm.Request) (llm.Result, error) {
	if c.TC != nil {
		ctx = llm.WithTraceContext(ctx, c.TC)
	}
	return c.P.Call(ctx, r)
}

func dtTime(d *pyiso.DateTime) *time.Time {
	if d == nil {
		return nil
	}
	t := d.Time()
	return &t
}
