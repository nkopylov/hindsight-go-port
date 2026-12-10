package banks

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
)

// GetProfile is get_bank_profile of an existing bank: the profile with the bank's config
// overlaid, nil when the bank does not exist.
func (s *Service) GetProfile(ctx context.Context, rc *engine.RequestContext, bankID string) (*Profile, error) {
	return s.profileAuthenticated(ctx, rc, bankID, false)
}

// EnsureProfile is ensure_bank_profile: the bank's profile with its config overlaid, the bank
// created with defaults first when it does not exist.
func (s *Service) EnsureProfile(ctx context.Context, rc *engine.RequestContext, bankID string) (*Profile, error) {
	return s.profileAuthenticated(ctx, rc, bankID, true)
}
