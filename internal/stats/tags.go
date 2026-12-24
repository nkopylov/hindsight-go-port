package stats

import (
	"context"
	"fmt"
	"github.com/nkopylov/hindsight-go-port/internal/db/like"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"math/big"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// OffsetError is the driver's refusal of an offset outside int64; n is its parameter number.
type OffsetError struct {
	N      int
	Offset *big.Int
}

func (e *OffsetError) Error() string {
	return fmt.Sprintf("invalid input for query argument $%d: %v (value out of int64 range)", e.N, e.Offset)
}

// ListTags is one page of the bank's tag histogram, count DESC then tag ASC, read from the
// memories or, with source "mental_models", from the mental models. A non-empty pattern filters
// with '*' as the case-insensitive wildcard.
func (s *Service) ListTags(ctx context.Context, rc *engine.RequestContext, bankID, source, pattern string, limit int64, offset *big.Int) (*pg.TagPage, error) {
	op := plugin.ListTags
	if source == "mental_models" {
		op = plugin.ListMentalModelTags
	}
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, op)
	if err != nil {
		return nil, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return nil, err
	}
	n := 3
	if pattern != "" {
		n = 4
	}
	if !offset.IsInt64() {
		return nil, &OffsetError{N: n, Offset: offset}
	}
	var page *pg.TagPage
	err = s.withConn(ctx, func(c *tx.Conn) error {
		if source == "mental_models" {
			page, err = s.listMentalModelTags(ctx, c, bankID, pattern, limit, offset.Int64(), scope.Read)
		} else {
			page, err = s.store.ListTags(ctx, c, bankID, pattern, limit, offset.Int64(), scope.Read)
		}
		return err
	})
	return page, err
}

func (s *Service) listMentalModelTags(ctx context.Context, c *tx.Conn, bankID, pattern string, limit, offset int64, scope []tags.Group) (*pg.TagPage, error) {
	const nonEmptyCheck, tagCol, bankPrefix = "AND tags IS NOT NULL AND tags != '{}'", "tag", ""
	tagSource := s.e.Names.Table(ctx, "mental_models") + ", unnest(tags) AS tag"
	patternClause := ""
	params := []any{bankID}
	if pattern != "" {
		params = append(params, strings.ReplaceAll(like.Escape(pattern), "*", "%"))
		patternClause = "AND tag ILIKE $2 ESCAPE '!'"
	}
	groups, err := tags.GroupsWhereClause(scope, len(params)+1, bankPrefix)
	if err != nil {
		return nil, err
	}
	params = append(params, groups.Params...)
	page := &pg.TagPage{Items: []pg.TagCount{}, Limit: limit, Offset: offset}
	if err := c.QueryRow(ctx, fmt.Sprintf(`
                SELECT COUNT(DISTINCT %s) as total
                FROM %s
                WHERE %sbank_id = $1 %s
                %s %s
                `, tagCol, tagSource, bankPrefix, nonEmptyCheck, patternClause, groups.SQL), params...).Scan(&page.Total); err != nil {
		return nil, err
	}
	rows, err := c.Query(ctx, fmt.Sprintf(`
                SELECT %[1]s as tag, COUNT(*) as count
                FROM %[2]s
                WHERE %[3]sbank_id = $1 %[4]s
                %[5]s %[6]s
                GROUP BY %[1]s
                ORDER BY count DESC, %[1]s ASC
                LIMIT $%[7]d OFFSET $%[8]d
                `, tagCol, tagSource, bankPrefix, nonEmptyCheck, patternClause, groups.SQL, len(params)+1, len(params)+2),
		append(params, limit, offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t pg.TagCount
		if err := rows.Scan(&t.Tag, &t.Count); err != nil {
			return nil, err
		}
		page.Items = append(page.Items, t)
	}
	return page, rows.Err()
}
