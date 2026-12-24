package banks

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// GetProfile is get_bank_profile of an existing bank: the profile with the bank's config
// overlaid, nil when the bank does not exist.
func (s *Service) GetProfile(ctx context.Context, rc *engine.RequestContext, bankID string) (*Profile, error) {
	if err := s.e.AskBank(ctx, rc, bankID, plugin.GetBankProfile); err != nil {
		return nil, err
	}
	return s.profileAuthenticated(ctx, rc, bankID, false)
}

// EnsureProfile returns the bank's profile with its config overlaid, creating the bank with
// defaults first when it does not exist.
func (s *Service) EnsureProfile(ctx context.Context, rc *engine.RequestContext, bankID string) (*Profile, error) {
	if err := s.e.AskBank(ctx, rc, bankID, plugin.GetBankProfile); err != nil {
		return nil, err
	}
	return s.profileAuthenticated(ctx, rc, bankID, true)
}
