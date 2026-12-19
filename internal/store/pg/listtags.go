package pg

import (
	"context"
	"fmt"
	"github.com/nkopylov/hindsight-go-port/internal/db/like"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// TagCount is one tag of a bank's tag histogram.
type TagCount struct {
	Tag   string
	Count int64
}

// TagPage is one page of a bank's tag histogram, most used first.
type TagPage struct {
	Items                []TagCount
	Total, Limit, Offset int64
}

// ListTagsSQL is the distinct-tag count and the page query of ListTags.
func (s *Store) ListTagsSQL(ctx context.Context, bankID, pattern string, limit, offset int64, groups []tags.Group) (total, page Statement, err error) {
	const tagSourceFmt, nonEmpty, tagCol, bankPrefix = "%s, unnest(tags) AS tag", "AND tags IS NOT NULL AND tags != '{}'", "tag", ""
	tagSource := fmt.Sprintf(tagSourceFmt, s.Table(ctx, "memory_units"))
	params := []any{bankID}
	patternClause := ""
	if pattern != "" {
		params = append(params, strings.ReplaceAll(like.Escape(pattern), "*", "%"))
		patternClause = fmt.Sprintf("AND %s ILIKE $2 ESCAPE '!'", tagCol)
	}
	g, err := tags.GroupsWhereClause(groups, len(params)+1, bankPrefix)
	if err != nil {
		return Statement{}, Statement{}, err
	}
	params = append(params, g.Params...)
	total = Statement{SQL: fmt.Sprintf(`
        SELECT COUNT(DISTINCT %s) as total
        FROM %s
        WHERE %sbank_id = $1 %s
        %s %s
        `, tagCol, tagSource, bankPrefix, nonEmpty, patternClause, g.SQL), Args: params}
	page = Statement{SQL: fmt.Sprintf(`
        SELECT %s as tag, COUNT(*) as count
        FROM %s
        WHERE %sbank_id = $1 %s
        %s %s
        GROUP BY %s
        ORDER BY count DESC, %s ASC
        LIMIT $%d OFFSET $%d
        `, tagCol, tagSource, bankPrefix, nonEmpty, patternClause, g.SQL, tagCol, tagCol, len(params)+1, len(params)+2),
		Args: append(params[:len(params):len(params)], limit, offset)}
	return total, page, nil
}

// ListTags is a page of the bank's tags by usage count, then tag. pattern (empty: none) is an
// ILIKE pattern with '*' as the wildcard; groups confine the memories that contribute.
func (s *Store) ListTags(ctx context.Context, c *tx.Conn, bankID, pattern string, limit, offset int64, groups []tags.Group) (*TagPage, error) {
	totalQ, pageQ, err := s.ListTagsSQL(ctx, bankID, pattern, limit, offset, groups)
	if err != nil {
		return nil, err
	}
	var total int64
	if err := c.QueryRow(ctx, totalQ.SQL, totalQ.Args...).Scan(&total); err != nil {
		return nil, err
	}
	rows, err := c.Query(ctx, pageQ.SQL, pageQ.Args...)
	if err != nil {
		return nil, err
	}
	recs, err := CollectRecords(rows)
	if err != nil {
		return nil, err
	}
	page := &TagPage{Items: make([]TagCount, len(recs)), Total: total, Limit: limit, Offset: offset}
	for i, r := range recs {
		n, _ := r.Get("count").(int64)
		page.Items[i] = TagCount{Tag: r.Get("tag").(string), Count: n}
	}
	return page, nil
}
