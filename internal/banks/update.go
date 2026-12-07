package banks

import (
	"context"
	"errors"

	"github.com/nkopylov/hindsight-go-port/internal/configresolver"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// UpdateBank sets the bank's name and config overrides and returns its profile. With
// createIfMissing a missing bank is created once every update has validated; without, a
// missing bank is a 404 and is never created.
func (s *Service) UpdateBank(ctx context.Context, rc *engine.RequestContext, bankID string, name *string, configUpdates *pyjson.OrderedMap, createIfMissing bool) (*Profile, error) {
	ctx, err := s.e.Authenticate(ctx, rc)
	if err != nil {
		return nil, err
	}
	if !createIfMissing {
		exists, err := s.Exists(ctx, bankID)
		if err != nil {
			return nil, err
		}
		if !exists {
			return nil, engine.BankNotFound(bankID)
		}
	}
	var validated *configresolver.Validated
	if configUpdates != nil && configUpdates.Len() > 0 {
		bankExists := true
		if createIfMissing {
			p, err := s.ProfileIfExists(ctx, bankID)
			if err != nil {
				return nil, asEngineError(err)
			}
			bankExists = p != nil
		}
		if validated, err = s.e.Resolver.ValidateForBank(ctx, bankID, configUpdates, bankExists); err != nil {
			return nil, asEngineError(err)
		}
	}
	if createIfMissing {
		if _, err := s.EnsureBankExists(ctx, rc, bankID, nil); err != nil {
			return nil, err
		}
	}
	if validated != nil {
		if err := s.e.Resolver.Persist(ctx, bankID, validated); err != nil {
			if !createIfMissing && isPersistConflict(err, bankID) {
				return nil, engine.BankNotFound(bankID)
			}
			return nil, asEngineError(err)
		}
	}
	if name != nil {
		c, err := s.acquire(ctx)
		if err != nil {
			return nil, err
		}
		_, err = c.Exec(ctx, "UPDATE "+s.e.Names.Table(ctx, "banks")+" SET name = $2, updated_at = NOW() WHERE bank_id = $1", bankID, *name)
		c.Release()
		if err != nil {
			return nil, err
		}
		s.Info.Invalidate(ctx, bankID, InfoProfile)
	}
	p, err := s.profileAuthenticated(ctx, rc, bankID, false)
	if err != nil {
		return nil, err
	}
	if p == nil {
		if !createIfMissing {
			return nil, engine.BankNotFound(bankID)
		}
		return nil, &pyval.Exception{Class: "RuntimeError", Msg: "Bank '" + bankID + "' was not found after updating it"}
	}
	return p, nil
}

func isPersistConflict(err error, bankID string) bool {
	var pe *pyval.Exception
	return errors.As(err, &pe) && pe.Class == "ValueError" &&
		pe.Msg == "Cannot update config for bank '"+bankID+"': the bank does not exist"
}
