// Package pages is the page tree over mental models: folders and pages, created, read, searched,
// moved and deleted as one tree per bank, and exported as a markdown bundle.
package pages

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nkopylov/hindsight-go-port/internal/pages/markdown"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// SnippetChars is how many characters of a page body a search hit shows.
const SnippetChars = 280

// Snippet is the first SnippetChars characters of a page body, stripped, or the empty-page notice.
func Snippet(content *string) string {
	s := ""
	if content != nil {
		s = *content
	}
	if n := 0; len(s) > SnippetChars {
		for i := range s {
			if n == SnippetChars {
				s = s[:i]
				break
			}
			n++
		}
	}
	if s = pyfmt.Strip(s); s == "" {
		return markdown.EmptyPageNotice
	}
	return s
}

// ScoreFloat is a search score as the SQL numeric reads in a float; NULL is 0.
func ScoreFloat(n pgtype.Numeric) (float64, error) {
	if !n.Valid {
		return 0, nil
	}
	f, err := n.Float64Value()
	return f.Float64, err
}

// Row is one knowledge_pages row joined to its backing mental model (MM fields nil for folders).
type Row struct {
	ID                    string
	BankID                string
	ParentID              *string
	Kind                  string
	Name                  *string
	MentalModelID         *string
	SortOrder             *int32
	Managed               *bool
	CreatedAt             *time.Time
	UpdatedAt             *time.Time
	Joined                bool
	MMTags                []string
	MMSourceQuery         *string
	MMTrigger             *string
	MMLastRefreshedAt     *time.Time
	MMLastRefreshFailedAt *time.Time
	MMLastMemorySeenAt    *time.Time
	MMContent             *string
}

// TreeSortKey orders rows by sort_order with NULLs last, then name (NULL as "").
func TreeSortKey(a, b *Row) int {
	if c := cmp.Compare(boolInt(a.SortOrder == nil), boolInt(b.SortOrder == nil)); c != 0 {
		return c
	}
	if c := cmp.Compare(sortOrder(a), sortOrder(b)); c != 0 {
		return c
	}
	return strings.Compare(name(a), name(b))
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func sortOrder(r *Row) int32 {
	if r.SortOrder == nil {
		return 0
	}
	return *r.SortOrder
}

func name(r *Row) string {
	if r.Name == nil {
		return ""
	}
	return *r.Name
}

// SortRows sorts rows stably by TreeSortKey.
func SortRows(rows []*Row) {
	slices.SortStableFunc(rows, TreeSortKey)
}

// TagFilter is which pages a tree or search read returns, by their mental model's tags; the zero
// value with Match "any" filters nothing.
type TagFilter struct {
	Tags   []string
	Match  tags.Match
	Groups []tags.Group
}

// Active is whether the filter can drop a page.
func (f TagFilter) Active() bool {
	return len(f.Tags) > 0 || len(f.Groups) > 0 || f.Match == tags.Exact
}

// Matches is whether a page with these tags passes the filter.
func (f TagFilter) Matches(pageTags []string) (bool, error) {
	probe := [][]string{pageTags}
	id := func(t []string) []string { return t }
	kept, err := tags.FilterByTags(probe, id, f.Tags, f.Match)
	if err != nil {
		return false, err
	}
	return len(kept) > 0 && len(tags.FilterByGroups(probe, id, f.Groups)) > 0, nil
}

// Clause is the filter as SQL over the unqualified tags column, starting with AND or blank.
func (f TagFilter) Clause(offset int) (tags.Clause, error) {
	flat, err := tags.WhereClause(f.Tags, offset, "", f.Match)
	if err != nil {
		return tags.Clause{}, err
	}
	groups, err := tags.GroupsWhereClause(f.Groups, flat.Next, "")
	if err != nil {
		return tags.Clause{}, err
	}
	return tags.Clause{SQL: flat.SQL + " " + groups.SQL, Params: append(flat.Params, groups.Params...), Next: groups.Next}, nil
}

// PruneRows keeps the pages the filter matches and the folders above them, in order.
func PruneRows(rows []*Row, f TagFilter) ([]*Row, error) {
	parent := make(map[string]*string, len(rows))
	for _, r := range rows {
		parent[r.ID] = r.ParentID
	}
	keep := map[string]bool{}
	for _, r := range rows {
		if r.Kind != "page" {
			continue
		}
		ok, err := f.Matches(r.MMTags)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		id := &r.ID
		for id != nil && !keep[*id] {
			keep[*id] = true
			id = parent[*id]
		}
	}
	out := []*Row{}
	for _, r := range rows {
		if keep[r.ID] {
			out = append(out, r)
		}
	}
	return out, nil
}

// RowsInScope is the rows a caller limited to groups may see: the pages that satisfy them, the folders above those,
// and the folders without any page, which are nobody's yet.
func RowsInScope(rows []*Row, groups []tags.Group) []*Row {
	byID := make(map[string]*Row, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	up := func(r *Row, mark map[string]bool) {
		for r != nil && !mark[r.ID] {
			mark[r.ID] = true
			if r.ParentID == nil {
				return
			}
			r = byID[*r.ParentID]
		}
	}
	holds, keep := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		if r.Kind == "page" {
			up(r, holds)
			if tags.SatisfyGroups(r.MMTags, groups) {
				up(r, keep)
			}
		}
	}
	for _, r := range rows {
		if !holds[r.ID] {
			up(r, keep)
		}
	}
	return slices.DeleteFunc(slices.Clone(rows), func(r *Row) bool { return !keep[r.ID] })
}

// subtree is the node with this id and everything under it, itself first; nil when there is no such node.
func subtree(rows []*Row, id string) []*Row {
	var out []*Row
	children := map[string][]*Row{}
	for _, r := range rows {
		if r.ID == id {
			out = append(out, r)
		} else if r.ParentID != nil {
			children[*r.ParentID] = append(children[*r.ParentID], r)
		}
	}
	seen := map[string]bool{id: true}
	for i := 0; i < len(out); i++ {
		for _, r := range children[out[i].ID] {
			if !seen[r.ID] {
				seen[r.ID] = true
				out = append(out, r)
			}
		}
	}
	return out
}
