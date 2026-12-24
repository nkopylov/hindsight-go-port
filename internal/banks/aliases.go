package banks

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// RefuseAliasAsBankID is the 409 for creating a bank under a name that is already an alias;
// uncached, on the caller's connection.
func (s *Service) RefuseAliasAsBankID(ctx context.Context, c *tx.Conn, bankID string) error {
	var one int
	err := c.QueryRow(ctx, "SELECT 1 FROM "+s.e.Names.Table(ctx, "bank_aliases")+" WHERE alias = $1", bankID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &engine.ErrValidation{Status: 409, Reason: fmt.Sprintf("'%s' is an alias of another bank", bankID)}
}

// primaryAliases maps each of bankIDs that has a primary alias to it.
func (s *Service) primaryAliases(ctx context.Context, bankIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if len(bankIDs) == 0 {
		return out, nil
	}
	wanted := map[string]bool{}
	for _, id := range bankIDs {
		wanted[id] = true
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	rows, err := c.Query(ctx, "SELECT bank_id, alias FROM "+s.e.Names.Table(ctx, "bank_aliases")+" WHERE is_primary = TRUE")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var bankID, alias string
		if err := rows.Scan(&bankID, &alias); err != nil {
			return nil, err
		}
		if wanted[bankID] {
			out[bankID] = alias
		}
	}
	return out, rows.Err()
}

// InvalidateAlias drops a cached alias resolution.
func (s *Service) InvalidateAlias(ctx context.Context, alias string) {
	s.Aliases.Invalidate(s.e.Names.Schema(ctx), "alias:"+alias)
}

// Alias is one extra id a bank answers to, and whether it is shown in place of the bank id.
type Alias struct {
	Alias   string
	Primary bool
}

// ResolveAlias is the canonical bank id for bankID: a real bank's own id always wins, an alias
// maps to its bank (misses are cached too), anything else comes back unchanged.
func (s *Service) ResolveAlias(ctx context.Context, rc *engine.RequestContext, bankID string) (string, error) {
	ctx, _, err := s.e.Scoped(ctx, rc, "", engine.NoBank)
	if err != nil {
		return "", err
	}
	p, err := s.ProfileIfExists(ctx, bankID)
	if err != nil {
		return "", err
	}
	if p != nil {
		return bankID, nil
	}
	v, err := s.Aliases.GetOrLoad(ctx, s.e.Names.Schema(ctx), "alias:"+bankID, func(ctx context.Context) (any, error) {
		c, err := s.acquire(ctx)
		if err != nil {
			return nil, err
		}
		defer c.Release()
		var target string
		err = c.QueryRow(ctx, pg.BankAliasTargetSQL(s.e.Names.Table(ctx, "bank_aliases")), bankID).Scan(&target)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return target, err
	})
	if err != nil {
		return "", err
	}
	if target, _ := v.(string); target != "" {
		return target, nil
	}
	return bankID, nil
}

// KindCached is the bank's kind through the info cache; misses are not kept.
func (s *Service) KindCached(ctx context.Context, bankID string) (*string, error) {
	v, err := s.Info.GetOrLoad(ctx, bankID, InfoKind, func(ctx context.Context) (any, error) {
		k, err := s.Kind(ctx, bankID)
		if k == nil || err != nil {
			return nil, err
		}
		return *k, nil
	}, func(v any) bool { return v == nil })
	if err != nil || v == nil {
		return nil, err
	}
	k := v.(string)
	return &k, nil
}

// RefuseKnowledgeBank is the 400 for a knowledge bank reached through a memory-bank route.
func (s *Service) RefuseKnowledgeBank(ctx context.Context, rc *engine.RequestContext, bankID string) error {
	ctx, _, err := s.e.Scoped(ctx, rc, "", engine.NoBank)
	if err != nil {
		return err
	}
	k, err := s.KindCached(ctx, bankID)
	if err != nil || k == nil || *k != "knowledge" {
		return err
	}
	if err := s.e.Ask(ctx, "knowledge_bank_read", func(v plugin.OperationValidator) error {
		return v.ValidateKnowledgeBankRead(ctx, &plugin.KnowledgeBankReadRequest{By: engine.Actor(ctx, rc), Bank: bankID, Operation: plugin.GetKnowledgeBank})
	}); err != nil {
		return err
	}
	return &engine.ErrValidation{Status: 400, Reason: fmt.Sprintf("'%s' is a knowledge bank; use /v1/default/knowledge-banks/%s", bankID, bankID)}
}

// ListAliases is every alias of the bank, the primary one first, then oldest first.
func (s *Service) ListAliases(ctx context.Context, rc *engine.RequestContext, bankID string) ([]Alias, error) {
	ctx, _, err := s.e.Scoped(ctx, rc, bankID, plugin.ListBankAliases)
	if err != nil {
		return nil, err
	}
	if err := s.RequireBankExists(ctx, bankID); err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	rows, err := c.Query(ctx, "SELECT alias, is_primary FROM "+s.e.Names.Table(ctx, "bank_aliases")+" WHERE bank_id = $1 "+
		"ORDER BY is_primary DESC, created_at, alias", bankID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Alias{}
	for rows.Next() {
		var a Alias
		if err := rows.Scan(&a.Alias, &a.Primary); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CreateAlias points alias at the bank: 400 for an id that cannot be created or for the bank's
// own id, 409 when a bank or another alias already holds the name.
func (s *Service) CreateAlias(ctx context.Context, rc *engine.RequestContext, bankID, alias string, primary bool) error {
	ctx, err := s.e.BankWide(ctx, rc, "change the bank's aliases", bankID, plugin.CreateBankAlias)
	if err != nil {
		return err
	}
	if err := s.RequireBankExists(ctx, bankID); err != nil {
		return err
	}
	if err := ValidateNewBankID(alias); err != nil {
		return err
	}
	if alias == bankID {
		return &engine.ErrValidation{Status: 400, Reason: "A bank cannot be an alias of itself"}
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	var inserted string
	err = c.QueryRow(ctx, `
            INSERT INTO `+s.e.Names.Table(ctx, "bank_aliases")+` (alias, bank_id)
            SELECT $1, $2
            WHERE NOT EXISTS (SELECT 1 FROM `+s.e.Names.Table(ctx, "banks")+` WHERE bank_id = $1)
            ON CONFLICT (alias) DO NOTHING
            RETURNING alias
            `, alias, bankID).Scan(&inserted)
	c.Release()
	if errors.Is(err, pgx.ErrNoRows) {
		return &engine.ErrValidation{Status: 409, Reason: fmt.Sprintf("'%s' is already taken by another bank or alias", alias)}
	}
	if err != nil {
		return err
	}
	s.InvalidateAlias(ctx, alias)
	if primary {
		_, err = s.setPrimary(ctx, bankID, alias, true)
	}
	return err
}

// SetAliasPrimary shows alias in place of the bank id, or stops showing it; false when the bank
// has no such alias.
func (s *Service) SetAliasPrimary(ctx context.Context, rc *engine.RequestContext, bankID, alias string, primary bool) (bool, error) {
	ctx, err := s.e.BankWide(ctx, rc, "change the bank's aliases", bankID, plugin.CreateBankAlias)
	if err != nil {
		return false, err
	}
	if err := s.RequireBankExists(ctx, bankID); err != nil {
		return false, err
	}
	return s.setPrimary(ctx, bankID, alias, primary)
}

func (s *Service) setPrimary(ctx context.Context, bankID, alias string, primary bool) (bool, error) {
	aliases := s.e.Names.Table(ctx, "bank_aliases")
	c, err := s.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer c.Release()
	owned := true
	err = c.Transaction(ctx, func(ctx context.Context) error {
		var one int
		err := c.QueryRow(ctx, "SELECT 1 FROM "+aliases+" WHERE alias = $1 AND bank_id = $2", alias, bankID).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			owned = false
			return nil
		}
		if err != nil {
			return err
		}
		if primary {
			if _, err := c.Exec(ctx, "UPDATE "+aliases+" SET is_primary = FALSE WHERE bank_id = $1 AND is_primary = TRUE AND alias <> $2", bankID, alias); err != nil {
				return err
			}
		}
		_, err = c.Exec(ctx, "UPDATE "+aliases+" SET is_primary = $1 WHERE alias = $2 AND bank_id = $3", primary, alias, bankID)
		return err
	})
	return owned && err == nil, err
}

// DeleteAlias detaches alias from the bank; false when it was not one of the bank's aliases.
func (s *Service) DeleteAlias(ctx context.Context, rc *engine.RequestContext, bankID, alias string) (bool, error) {
	ctx, err := s.e.BankWide(ctx, rc, "change the bank's aliases", bankID, plugin.DeleteBankAlias)
	if err != nil {
		return false, err
	}
	if err := s.RequireBankExists(ctx, bankID); err != nil {
		return false, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return false, err
	}
	var deleted string
	err = c.QueryRow(ctx, "DELETE FROM "+s.e.Names.Table(ctx, "bank_aliases")+" WHERE alias = $1 AND bank_id = $2 RETURNING alias", alias, bankID).Scan(&deleted)
	c.Release()
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	s.InvalidateAlias(ctx, alias)
	return err == nil, nil
}
