// Package preview renders the prompts an operation would send for a bank, without calling an
// LLM or writing anything. The rendering itself is per operation and comes from the phases that
// port the prompt builders (Register); without a renderer Preview returns ErrNotRendered.
package preview

import (
	"context"
	"errors"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/configresolver"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// Operations are the operations a preview renders.
var Operations = []string{"retain", "consolidation", "reflect"}

// Block is one block of a message: its text and the setting that decides it.
type Block struct {
	Text     string
	Source   string // "config" | "builtin"
	Field    string
	Section  string
	Heading  string
	Active   bool
	Value    *string
	Kind     string // "text" | "boolean" | "choice" | "complex"
	Choices  []string
	Editable bool
}

// Message is one request message as the blocks it is built from.
type Message struct {
	Role   string // "system" | "user"
	Blocks []Block
}

// RunSetting is a setting that shapes the operation without appearing in its prompt.
type RunSetting struct {
	Field    string
	Value    *string
	Kind     string
	Editable bool
}

// Preview is what one call of the operation would send.
type Preview struct {
	Messages       []Message
	ResponseSchema *pyjson.OrderedMap
	SkippedReason  *string
	Strategy       *string
	Strategies     []string
	RunSettings    []RunSetting
}

// Request is what a renderer gets: the bank, its resolved configuration (strategy applied for
// retain) and the caller, so the reflect renderer can read the bank profile and active
// directives itself.
type Request struct {
	BankID    string
	Operation string
	Config    *configresolver.Resolved
	RC        *engine.RequestContext
}

// Renderer renders one operation's prompts. Editable flags and the retain strategy fields are
// filled in by Preview afterwards.
type Renderer func(ctx context.Context, req Request) (*Preview, error)

var renderers = map[string]Renderer{}

// Register installs the renderer of an operation; call it from an init.
func Register(operation string, r Renderer) {
	if !slices.Contains(Operations, operation) {
		panic("preview: unknown operation " + operation)
	}
	renderers[operation] = r
}

// ErrNotRendered is returned for an operation whose renderer is not ported yet.
var ErrNotRendered = errors.New("prompt preview: operation not rendered yet")

// Service renders previews.
type Service struct {
	e     *engine.Engine
	banks *banks.Service
}

func New(e *engine.Engine, b *banks.Service) *Service { return &Service{e: e, banks: b} }

// Preview authenticates, 404s a bank that does not exist, resolves the configuration the
// operation runs under and renders it. strategy is nil or the request's strategy.
func (s *Service) Preview(ctx context.Context, rc *engine.RequestContext, bankID, operation string, strategy *string) (*Preview, error) {
	ctx, _, err := s.e.Scoped(ctx, rc, bankID, plugin.GetBankConfig)
	if err != nil {
		return nil, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return nil, err
	}
	cfg, err := s.e.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return nil, valueError(err)
	}
	if operation == "retain" {
		if name := orDefault(strategy, cfg); name != nil && *name != "" {
			if cfg, err = s.e.Resolver.ApplyStrategy(cfg, *name); err != nil {
				return nil, valueError(err)
			}
		}
	}
	render := renderers[operation]
	if render == nil {
		return nil, ErrNotRendered
	}
	p, err := render(ctx, Request{BankID: bankID, Operation: operation, Config: cfg, RC: rc})
	if err != nil {
		return nil, valueError(err)
	}
	finish(p, operation, strategy, cfg)
	return p, nil
}

type getter interface{ Get(name string) any }

// finish marks the fields a bank may override as editable and, for retain, reports the strategy
// that applied and the bank's strategy names.
func finish(p *Preview, operation string, strategy *string, cfg getter) {
	for i := range p.Messages {
		for j := range p.Messages[i].Blocks {
			b := &p.Messages[i].Blocks[j]
			b.Editable = configresolver.Configurable(b.Field)
		}
	}
	for i := range p.RunSettings {
		p.RunSettings[i].Editable = configresolver.Configurable(p.RunSettings[i].Field)
	}
	p.Strategy, p.Strategies = nil, nil
	if operation != "retain" {
		return
	}
	p.Strategy = orDefault(strategy, cfg)
	p.Strategies = []string{}
	if m, ok := cfg.Get("retain_strategies").(*pyjson.OrderedMap); ok {
		p.Strategies = m.Keys()
		slices.Sort(p.Strategies)
	}
}

// orDefault is `strategy or config.retain_default_strategy`.
func orDefault(strategy *string, cfg getter) *string {
	if strategy != nil && *strategy != "" {
		return strategy
	}
	if d, ok := cfg.Get("retain_default_strategy").(string); ok {
		return &d
	}
	return nil
}

func valueError(err error) error {
	var pe *pyval.Exception
	if errors.As(err, &pe) && pe.Class == "ValueError" {
		return &engine.ErrValue{Msg: pe.Msg}
	}
	return err
}
