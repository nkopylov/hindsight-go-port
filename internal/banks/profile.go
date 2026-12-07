package banks

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// Disposition are the bank's traits, each 1–5.
type Disposition struct {
	Skepticism, Literalism, Empathy int
}

// DefaultDisposition is what a new bank row stores.
var DefaultDisposition = Disposition{Skepticism: 3, Literalism: 3, Empathy: 3}

// Profile is a bank's display name, disposition and mission.
type Profile struct {
	BankID      string
	Name        *string
	Disposition Disposition
	Mission     string
}

func traitValue(m *pyjson.OrderedMap, key string) (int, error) {
	raw, ok := m.Get(key)
	if !ok {
		return 0, fmt.Errorf("1 validation error for DispositionTraits\n%s\n  Field required", key)
	}
	var n int64
	switch x := raw.(type) {
	case int64:
		n = x
	case float64:
		if x != math.Trunc(x) || math.IsInf(x, 0) {
			return 0, fmt.Errorf("1 validation error for DispositionTraits\n%s\n  Input should be a valid integer", key)
		}
		n = int64(x)
	default:
		return 0, fmt.Errorf("1 validation error for DispositionTraits\n%s\n  Input should be a valid integer", key)
	}
	if n < 1 || n > 5 {
		return 0, fmt.Errorf("1 validation error for DispositionTraits\n%s\n  Input should be between 1 and 5", key)
	}
	return int(n), nil
}

// parseDisposition validates a stored disposition document (jsonb text) as the traits model.
func parseDisposition(text string) (Disposition, error) {
	v, err := pyjson.LoadsString(text)
	if err != nil {
		return Disposition{}, err
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return Disposition{}, fmt.Errorf("argument after ** must be a mapping, not %T", v)
	}
	var d Disposition
	for _, f := range []struct {
		key string
		dst *int
	}{{"skepticism", &d.Skepticism}, {"literalism", &d.Literalism}, {"empathy", &d.Empathy}} {
		if *f.dst, err = traitValue(m, f.key); err != nil {
			return Disposition{}, &engine.ErrValue{Msg: err.Error()}
		}
	}
	return d, nil
}

func (s *Service) profileOnConn(ctx context.Context, c *tx.Conn, bankID string) (*Profile, error) {
	var name, mission *string
	var disposition string
	err := c.QueryRow(ctx, `
        SELECT name, disposition, mission
        FROM `+s.e.Names.Table(ctx, "banks")+` WHERE bank_id = $1
        `, bankID).Scan(&name, &disposition, &mission)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d, err := parseDisposition(disposition)
	if err != nil {
		return nil, err
	}
	p := &Profile{BankID: bankID, Name: name, Disposition: d}
	if mission != nil {
		p.Mission = *mission
	}
	return p, nil
}

// ProfileIfExists is the bank's stored profile through the info cache, or nil when there is no
// such bank.
func (s *Service) ProfileIfExists(ctx context.Context, bankID string) (*Profile, error) {
	v, err := s.Info.GetOrLoad(ctx, bankID, InfoProfile, func(ctx context.Context) (any, error) {
		c, err := s.acquire(ctx)
		if err != nil {
			return nil, err
		}
		defer c.Release()
		p, err := s.profileOnConn(ctx, c.Conn, bankID)
		if p == nil || err != nil {
			return nil, err
		}
		return p, nil
	}, func(v any) bool { return v == nil })
	if err != nil || v == nil {
		return nil, err
	}
	p := *v.(*Profile)
	return &p, nil
}

func (s *Service) kindOnConn(ctx context.Context, c *tx.Conn, bankID string) (*string, error) {
	var kind string
	err := c.QueryRow(ctx, "SELECT kind FROM "+s.e.Names.Table(ctx, "banks")+" WHERE bank_id = $1", bankID).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &kind, nil
}

// Kind is the bank's kind ("memory" or "knowledge"), nil when there is no such bank; uncached.
func (s *Service) Kind(ctx context.Context, bankID string) (*string, error) {
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return s.kindOnConn(ctx, c.Conn, bankID)
}

// Exists is an uncached probe of the bank row.
func (s *Service) Exists(ctx context.Context, bankID string) (bool, error) {
	c, err := s.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer c.Release()
	var one int
	err = c.QueryRow(ctx, "SELECT 1 FROM "+s.e.Names.Table(ctx, "banks")+" WHERE bank_id = $1", bankID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// RequireBankExists is the 404 for a bank-scoped read of a bank that was never created; it
// reads through the info cache.
func (s *Service) RequireBankExists(ctx context.Context, bankID string) error {
	p, err := s.ProfileIfExists(ctx, bankID)
	if err != nil {
		return err
	}
	if p == nil {
		return engine.BankNotFound(bankID)
	}
	return nil
}

// RaiseIfBankDeleted is the uncached 404 after a bank-scoped read failed or came back empty: a
// bank that is gone is evicted from the info cache. A failed probe returns nil, so the caller
// reports its own error.
func (s *Service) RaiseIfBankDeleted(ctx context.Context, bankID string) error {
	exists, err := s.Exists(ctx, bankID)
	if err != nil || exists {
		return nil
	}
	s.Info.Invalidate(ctx, bankID)
	return engine.BankNotFound(bankID)
}

// overlay applies the resolved config's reflect_mission and disposition_* over the stored
// columns; a config value takes precedence unless it is unset (and, for the mission, empty).
func overlay(d Disposition, mission string, cfg *pyjson.OrderedMap) (Disposition, string) {
	if cfg == nil {
		return d, mission
	}
	if m, ok := cfg.Get("reflect_mission"); ok && truthy(m) {
		if ms, isStr := m.(string); isStr {
			mission = ms
		}
	}
	for _, f := range []struct {
		key string
		dst *int
	}{{"disposition_skepticism", &d.Skepticism}, {"disposition_literalism", &d.Literalism}, {"disposition_empathy", &d.Empathy}} {
		v, ok := cfg.Get(f.key)
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case int64:
			*f.dst = int(x)
		case float64:
			*f.dst = int(x)
		case bool:
			*f.dst = map[bool]int{true: 1, false: 0}[x]
		}
	}
	return d, mission
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != ""
	case bool:
		return x
	case int64:
		return x != 0
	case float64:
		return x != 0
	}
	return true
}

// profileAuthenticated reads the profile (creating the bank first when createIfMissing) and
// overlays the bank's resolved config. Without createIfMissing a missing bank is nil.
func (s *Service) profileAuthenticated(ctx context.Context, rc *engine.RequestContext, bankID string, createIfMissing bool) (*Profile, error) {
	var p *Profile
	var err error
	if !createIfMissing {
		if p, err = s.ProfileIfExists(ctx, bankID); err != nil || p == nil {
			return nil, err
		}
	} else {
		if _, err := s.EnsureBankExists(ctx, rc, bankID, nil); err != nil {
			return nil, err
		}
		if p, err = s.ProfileIfExists(ctx, bankID); err != nil {
			return nil, err
		}
		if p == nil {
			return nil, &pyval.Exception{Class: "RuntimeError", Msg: "Bank '" + bankID + "' was not found after ensuring it exists"}
		}
	}
	cfg, err := s.e.Resolver.BankConfig(ctx, bankID, true)
	if err != nil {
		return nil, asEngineError(err)
	}
	p.Disposition, p.Mission = overlay(p.Disposition, p.Mission, cfg)
	return p, nil
}
