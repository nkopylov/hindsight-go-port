package banks

import (
	"context"
	"fmt"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// ConfigState is what the bank config routes answer with: the resolved configuration and the
// bank's own stored overrides, both read uncached.
type ConfigState struct {
	Config    *pyjson.OrderedMap
	Overrides *pyjson.OrderedMap
}

func (s *Service) refuseKnowledgeBankConfig(ctx context.Context, bankID string) error {
	k, err := s.Kind(ctx, bankID)
	if err != nil {
		return err
	}
	if k != nil && *k == "knowledge" {
		return &engine.ErrValidation{Status: 400, Reason: fmt.Sprintf("'%s' is a knowledge bank; configure it through /v1/default/knowledge-banks/%s/config", bankID, bankID)}
	}
	return nil
}

func (s *Service) configState(ctx context.Context, bankID string) (*ConfigState, error) {
	cfg, err := s.e.Resolver.BankConfig(ctx, bankID, false)
	if err != nil {
		return nil, asEngineError(err)
	}
	overrides, err := s.e.Resolver.LoadOverrides(ctx, bankID, false)
	if err != nil {
		return nil, asEngineError(err)
	}
	return &ConfigState{Config: s.e.Resolver.Visible(ctx, bankID, cfg), Overrides: overrides}, nil
}

// GetConfig is the bank's resolved configuration; 404 for a bank that does not exist.
func (s *Service) GetConfig(ctx context.Context, rc *engine.RequestContext, bankID string) (*ConfigState, error) {
	ctx, _, err := s.e.Scoped(ctx, rc, bankID, plugin.GetBankConfig)
	if err != nil {
		return nil, err
	}
	if err := s.RequireBankExists(ctx, bankID); err != nil {
		return nil, err
	}
	if err := s.refuseKnowledgeBankConfig(ctx, bankID); err != nil {
		return nil, err
	}
	return s.configState(ctx, bankID)
}

// UpdateConfig validates updates, creates the bank when it is missing, and merges the updates
// into its stored overrides.
func (s *Service) UpdateConfig(ctx context.Context, rc *engine.RequestContext, bankID string, updates *pyjson.OrderedMap) (*ConfigState, error) {
	ctx, err := s.e.BankWide(ctx, rc, "change the bank's config", bankID, plugin.UpdateBankConfig)
	if err != nil {
		return nil, err
	}
	if err := s.refuseKnowledgeBankConfig(ctx, bankID); err != nil {
		return nil, err
	}
	p, err := s.ProfileIfExists(ctx, bankID)
	if err != nil {
		return nil, err
	}
	validated, err := s.e.Resolver.ValidateForBank(ctx, bankID, updates, p != nil)
	if err != nil {
		return nil, asEngineError(err)
	}
	if _, err := s.EnsureBankExists(ctx, rc, bankID, nil); err != nil {
		return nil, err
	}
	if err := s.e.Resolver.Persist(ctx, bankID, validated); err != nil {
		return nil, asEngineError(err)
	}
	return s.configState(ctx, bankID)
}

// ResetConfig removes all of the bank's overrides; a missing bank is not an error.
func (s *Service) ResetConfig(ctx context.Context, rc *engine.RequestContext, bankID string) (*ConfigState, error) {
	ctx, err := s.e.BankWide(ctx, rc, "reset the bank's config", bankID, plugin.ResetBankConfig)
	if err != nil {
		return nil, err
	}
	if err := s.refuseKnowledgeBankConfig(ctx, bankID); err != nil {
		return nil, err
	}
	if err := s.e.Resolver.Reset(ctx, bankID); err != nil {
		return nil, asEngineError(err)
	}
	return s.configState(ctx, bankID)
}
