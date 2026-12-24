package banks

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/configresolver"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// UpdateBank sets the bank's name and config overrides and returns its profile. With
// createIfMissing a missing bank is created once every update has validated; without, a
// missing bank is a 404 and is never created.
func (s *Service) UpdateBank(ctx context.Context, rc *engine.RequestContext, bankID string, name *string, configUpdates *pyjson.OrderedMap, createIfMissing bool) (*Profile, error) {
	return s.update(ctx, rc, bankID, name, nil, configUpdates, createIfMissing)
}

// UpdateProfile sets the bank's name and its mission column (not the reflect_mission override),
// each when given, creating a missing bank first, and returns its profile.
func (s *Service) UpdateProfile(ctx context.Context, rc *engine.RequestContext, bankID string, name, mission *string) (*Profile, error) {
	return s.update(ctx, rc, bankID, name, mission, nil, true)
}

func (s *Service) update(ctx context.Context, rc *engine.RequestContext, bankID string, name, mission *string, configUpdates *pyjson.OrderedMap, createIfMissing bool) (*Profile, error) {
	ctx, _, err := s.e.Scoped(ctx, rc, bankID, engine.OwnHook)
	if err == nil && (mission != nil || configUpdates != nil && configUpdates.Len() > 0) {
		ctx, err = s.e.BankWide(ctx, rc, "change the bank's mission or config", bankID, engine.OwnHook)
	}
	if err != nil {
		return nil, err
	}
	if !createIfMissing {
		if err := s.e.AskBank(ctx, rc, bankID, plugin.GetBankProfile); err != nil {
			return nil, err
		}
		exists, err := s.Exists(ctx, bankID)
		if err != nil {
			return nil, err
		}
		if !exists {
			return nil, engine.BankNotFound(bankID)
		}
	}
	if name != nil || mission != nil {
		if err := s.e.AskBank(ctx, rc, bankID, plugin.UpdateBank); err != nil {
			return nil, err
		}
	}
	if configUpdates != nil && configUpdates.Len() > 0 {
		if err := s.e.AskBank(ctx, rc, bankID, plugin.UpdateBankConfig); err != nil {
			return nil, err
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
		if err := s.e.AskBank(ctx, rc, bankID, plugin.GetBankProfile); err != nil {
			return nil, err
		}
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
	if name != nil || mission != nil {
		c, err := s.acquire(ctx)
		if err != nil {
			return nil, err
		}
		var set []string
		params := []any{bankID}
		if name != nil {
			params = append(params, *name)
			set = append(set, fmt.Sprintf("name = $%d", len(params)))
		}
		if mission != nil {
			params = append(params, *mission)
			set = append(set, fmt.Sprintf("mission = $%d", len(params)))
		}
		set = append(set, "updated_at = NOW()")
		_, err = c.Exec(ctx, "UPDATE "+s.e.Names.Table(ctx, "banks")+" SET "+strings.Join(set, ", ")+" WHERE bank_id = $1", params...)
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
