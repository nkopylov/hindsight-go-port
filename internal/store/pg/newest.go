package pg

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// RefreshScope is a mental-model refresh's memory scope within the window (Since, Until]; nil Tags
// and TagGroups put no tag constraint on it.
type RefreshScope struct {
	Until     time.Time
	Since     *time.Time
	FactTypes []string
	Tags      []string
	TagsMatch tags.Match
	TagGroups []tags.Group
}

// NewestMemoryUpdatedAt is MAX(updated_at) over the scope, nil when it holds no memory visible to
// this statement.
func (s *Store) NewestMemoryUpdatedAt(ctx context.Context, c *tx.Conn, bankID string, sc RefreshScope) (*time.Time, error) {
	params := []any{bankID, sc.Until}
	where := []string{"bank_id = $1", "updated_at <= $2"}
	if sc.Since != nil {
		params = append(params, *sc.Since)
		where = append(where, fmt.Sprintf("updated_at > $%d", len(params)))
	}
	flat, err := tags.WhereClause(sc.Tags, len(params)+1, "", sc.TagsMatch)
	if err != nil {
		return nil, err
	}
	if flat.SQL != "" {
		where = append(where, stripAnd(flat.SQL))
		params = append(params, flat.Params...)
	}
	groups, err := tags.GroupsWhereClause(sc.TagGroups, len(params)+1, "")
	if err != nil {
		return nil, err
	}
	if groups.SQL != "" {
		where = append(where, stripAnd(groups.SQL))
		params = append(params, groups.Params...)
	}
	if len(sc.FactTypes) > 0 {
		params = append(params, sc.FactTypes)
		where = append(where, fmt.Sprintf("fact_type = ANY($%d::text[])", len(params)))
	}
	var at *time.Time
	err = c.QueryRow(ctx, "SELECT MAX(updated_at) FROM "+s.Table(ctx, "memory_units")+" WHERE "+strings.Join(where, " AND "), params...).Scan(&at)
	return at, err
}
