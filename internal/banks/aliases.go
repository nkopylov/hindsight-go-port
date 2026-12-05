package banks

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
)

// refuseAliasAsBankID is the 409 for creating a bank under a name that is already an alias;
// uncached, on the caller's connection.
func (s *Service) refuseAliasAsBankID(ctx context.Context, c *tx.Conn, bankID string) error {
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
