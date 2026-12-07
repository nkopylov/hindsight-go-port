// Package tags filters memories by their tag arrays: the five match modes, the recursive tag
// group union and the SQL clauses both render to.
package tags

import (
	"fmt"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// Match is a tags_match mode.
type Match string

const (
	Any       Match = "any"
	All       Match = "all"
	AnyStrict Match = "any_strict"
	AllStrict Match = "all_strict"
	Exact     Match = "exact"
)

// Matches lists the modes in declaration order.
var Matches = []Match{Any, All, AnyStrict, AllStrict, Exact}

// ValueError is a Python ValueError; Msg is str(e).
type ValueError struct{ Msg string }

func (e *ValueError) Error() string { return e.Msg }

type semantics struct {
	operator        string
	includeUntagged bool
}

func parseMatch(m Match) (semantics, error) {
	switch m {
	case Any:
		return semantics{"&&", true}, nil
	case All:
		return semantics{"@>", true}, nil
	case AnyStrict:
		return semantics{"&&", false}, nil
	case AllStrict, Exact:
		return semantics{"@>", false}, nil
	}
	r, _ := pyfmt.Repr(string(m))
	return semantics{}, &ValueError{Msg: fmt.Sprintf(
		"Unknown tags_match %s; expected one of ('any', 'all', 'any_strict', 'all_strict', 'exact')", r)}
}

// Clause is a tag filter rendered to SQL: Params bind to its placeholders in order and Next is
// the first unused placeholder number.
type Clause struct {
	SQL    string
	Params []any
	Next   int
}

func column(alias string) string { return alias + "tags" }

// IndexOnly reports whether the clause for tags/match is a bare predicate the tags GIN index can
// answer.
func IndexOnly(tags []string, match Match) (bool, error) {
	if len(tags) == 0 {
		return false, nil
	}
	if match == Exact {
		return true, nil
	}
	s, err := parseMatch(match)
	return !s.includeUntagged, err
}

// FilterActive reports whether tags/match/groups filter anything: empty tags select the
// untagged scope only in exact mode.
func FilterActive(tags []string, match Match, groups []Group) bool {
	return len(tags) > 0 || match == Exact || len(groups) > 0
}

// WhereClause renders tags/match as "AND …" against the alias's tags column, binding tags as
// one parameter at offset.
func WhereClause(tags []string, offset int, alias string, match Match) (Clause, error) {
	return whereClause(tags, offset, alias, match, fmt.Sprintf("$%d", offset), false)
}

// WhereClauseExpr is WhereClause matched against expr, a caller-controlled SQL expression, in
// place of a parameter: nothing is bound.
func WhereClauseExpr(tags []string, offset int, alias string, match Match, expr string) (Clause, error) {
	return whereClause(tags, offset, alias, match, expr, true)
}

func whereClause(tags []string, offset int, alias string, match Match, value string, isExpr bool) (Clause, error) {
	col := column(alias)
	next, bound := offset+1, []any{tags}
	if isExpr {
		next, bound = offset, []any{}
	}
	if match == Exact && len(tags) == 0 {
		return Clause{fmt.Sprintf("AND (%s IS NULL OR %s = '{}')", col, col), []any{}, offset}, nil
	}
	if len(tags) == 0 {
		return Clause{"", []any{}, offset}, nil
	}
	if match == Exact {
		return Clause{fmt.Sprintf("AND (%s @> %s AND %s <@ %s)", col, value, col, value), bound, next}, nil
	}
	s, err := parseMatch(match)
	if err != nil {
		return Clause{}, err
	}
	if s.includeUntagged {
		return Clause{fmt.Sprintf("AND (%s IS NULL OR %s = '{}' OR %s %s %s)", col, col, col, s.operator, value), bound, next}, nil
	}
	return Clause{fmt.Sprintf("AND %s IS NOT NULL AND %s != '{}' AND %s %s %s", col, col, col, s.operator, value), bound, next}, nil
}

// WhereClauseSimple is the clause text alone for a tags parameter the caller binds at paramNum.
func WhereClauseSimple(tags []string, paramNum int, alias string, match Match) (string, error) {
	col := column(alias)
	if match == Exact && len(tags) == 0 {
		return fmt.Sprintf("AND (%s IS NULL OR %s = '{}')", col, col), nil
	}
	if len(tags) == 0 {
		return "", nil
	}
	if match == Exact {
		return fmt.Sprintf("AND (%s @> $%d AND %s <@ $%d)", col, paramNum, col, paramNum), nil
	}
	s, err := parseMatch(match)
	if err != nil {
		return "", err
	}
	if s.includeUntagged {
		return fmt.Sprintf("AND (%s IS NULL OR %s = '{}' OR %s %s $%d)", col, col, col, s.operator, paramNum), nil
	}
	return fmt.Sprintf("AND %s IS NOT NULL AND %s != '{}' AND %s %s $%d", col, col, col, s.operator, paramNum), nil
}

func groupClause(g Group, offset int, alias string) (Clause, error) {
	switch g.Kind {
	case Leaf:
		col := column(alias)
		if g.Match == Exact {
			if len(g.Tags) == 0 {
				return Clause{fmt.Sprintf("(%s IS NULL OR %s = '{}')", col, col), []any{}, offset}, nil
			}
			return Clause{fmt.Sprintf("(%s @> $%d AND %s <@ $%d)", col, offset, col, offset), []any{g.Tags}, offset + 1}, nil
		}
		s, err := parseMatch(g.Match)
		if err != nil {
			return Clause{}, err
		}
		if s.includeUntagged {
			return Clause{fmt.Sprintf("(%s IS NULL OR %s = '{}' OR %s %s $%d)", col, col, col, s.operator, offset), []any{g.Tags}, offset + 1}, nil
		}
		return Clause{fmt.Sprintf("(%s IS NOT NULL AND %s != '{}' AND %s %s $%d)", col, col, col, s.operator, offset), []any{g.Tags}, offset + 1}, nil
	case And, Or:
		parts, params := make([]string, 0, len(g.Filters)), []any{}
		for _, child := range g.Filters {
			c, err := groupClause(child, offset, alias)
			if err != nil {
				return Clause{}, err
			}
			offset = c.Next
			parts = append(parts, c.SQL)
			params = append(params, c.Params...)
		}
		sep := " AND "
		if g.Kind == Or {
			sep = " OR "
		}
		return Clause{"(" + strings.Join(parts, sep) + ")", params, offset}, nil
	case Not:
		c, err := groupClause(*g.Filter, offset, alias)
		if err != nil {
			return Clause{}, err
		}
		return Clause{"NOT " + c.SQL, c.Params, c.Next}, nil
	}
	return Clause{"", []any{}, offset}, nil
}

// GroupsWhereClause renders groups AND-ed together as "AND …", one parameter per leaf in tree
// order; no groups give an empty clause.
func GroupsWhereClause(groups []Group, offset int, alias string) (Clause, error) {
	if len(groups) == 0 {
		return Clause{"", []any{}, offset}, nil
	}
	parts, params := make([]string, 0, len(groups)), []any{}
	for _, g := range groups {
		c, err := groupClause(g, offset, alias)
		if err != nil {
			return Clause{}, err
		}
		offset = c.Next
		parts = append(parts, c.SQL)
		params = append(params, c.Params...)
	}
	return Clause{"AND " + strings.Join(parts, " AND "), params, offset}, nil
}

// FilterClause is the tags/match clause and the groups clause AND-ed, on an unaliased tags
// column. Fuzzy leaves must already be resolved.
func FilterClause(tags []string, match Match, groups []Group, offset int) (Clause, error) {
	plain, err := WhereClause(tags, offset, "", match)
	if err != nil {
		return Clause{}, err
	}
	gc, err := GroupsWhereClause(groups, plain.Next, "")
	if err != nil {
		return Clause{}, err
	}
	var parts []string
	for _, p := range []string{plain.SQL, gc.SQL} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return Clause{strings.Join(parts, " "), append(plain.Params, gc.Params...), gc.Next}, nil
}
