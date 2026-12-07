package pg

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// Statement is one SQL statement with its bind arguments in placeholder order.
type Statement struct {
	SQL  string
	Args []any
}

// GraphSeedLimit caps the dense rows handed to the graph arm as entry points.
const GraphSeedLimit = 20

const recallCols = "id, text, context, event_date, occurred_start, occurred_end, mentioned_at, " +
	"fact_type, document_id, chunk_id, tags, metadata, proof_count"

// RecallFilter is the part of a recall request every arm filters on: tags, tag groups (fuzzy
// leaves already resolved) and the created_after/created_before window on updated_at.
type RecallFilter struct {
	Tags          []string
	TagsMatch     tags.Match
	TagGroups     []tags.Group
	CreatedAfter  *time.Time
	CreatedBefore *time.Time
}

func (f RecallFilter) tagParams() []any {
	if len(f.Tags) == 0 {
		return nil
	}
	return []any{f.Tags}
}

func (f RecallFilter) windowParams() []any {
	var out []any
	if f.CreatedAfter != nil {
		out = append(out, *f.CreatedAfter)
	}
	if f.CreatedBefore != nil {
		out = append(out, *f.CreatedBefore)
	}
	return out
}

// windowClause renders the updated_at bounds from placeholder next on, against alias's column
// ("" for none).
func (f RecallFilter) windowClause(next int, alias string) string {
	col := "updated_at"
	if alias != "" {
		col = alias + ".updated_at"
	}
	var b strings.Builder
	if f.CreatedAfter != nil {
		fmt.Fprintf(&b, " AND %s > $%d", col, next)
		next++
	}
	if f.CreatedBefore != nil {
		fmt.Fprintf(&b, " AND %s < $%d", col, next)
	}
	return b.String()
}

// filterSQL is the tags clause at tagsParam, the groups clause after it and the window after the
// groups, with their bind values in that order.
func (f RecallFilter) filterSQL(tagsParam int, alias string) (tagsClause, groupsClause, window string, args []any, err error) {
	tagsClause, err = tags.WhereClauseSimple(f.Tags, tagsParam, alias, f.TagsMatch)
	if err != nil {
		return "", "", "", nil, err
	}
	groupsStart := tagsParam
	if len(f.Tags) > 0 {
		groupsStart++
	}
	groups, err := tags.GroupsWhereClause(f.TagGroups, groupsStart, alias)
	if err != nil {
		return "", "", "", nil, err
	}
	args = append(append(f.tagParams(), groups.Params...), f.windowParams()...)
	return tagsClause, groups.SQL, f.windowClause(groupsStart+len(groups.Params), strings.TrimSuffix(alias, ".")), args, nil
}

// GraphSeedThreshold is the similarity the dense rows must clear to seed the graph arm, or nil
// when the graph arm is off (graphSeedMin nil) or the semantic floor is above it.
func GraphSeedThreshold(graphSeedMin *float64, semanticMin float64) *float64 {
	if graphSeedMin != nil && semanticMin <= *graphSeedMin {
		return graphSeedMin
	}
	return nil
}

// SemanticFetch is how many rows each semantic arm asks for: the budget, raised to
// GraphSeedLimit when the same rows also seed the graph arm.
func SemanticFetch(limit int, seedThreshold *float64) int {
	if seedThreshold != nil {
		return max(limit, GraphSeedLimit)
	}
	return max(limit, 0)
}

// SemanticBM25Query is the dense + keyword UNION of one recall.
type SemanticBM25Query struct {
	QueryEmbedding string
	BankID         string
	FactTypes      []string
	Limit          int
	RecallFilter
	MinSimilarity float64
	MinKeyword    float64
	SemanticFetch int
	// BM25Text is the tsquery text; the BM25 arms are emitted only when BM25 is set.
	BM25         bool
	BM25Text     string
	BM25Language string
}

// SemanticBM25SQL builds the UNION ALL of one semantic arm per fact type, then one BM25 arm per
// fact type when q.BM25 is set.
func (s *Store) SemanticBM25SQL(ctx context.Context, q SemanticBM25Query) (Statement, error) {
	tagsParam := 3
	if q.BM25 {
		tagsParam = 5
	}
	tagsClause, groupsClause, window, filterArgs, err := q.filterSQL(tagsParam, "")
	if err != nil {
		return Statement{}, err
	}
	table := s.Table(ctx, "memory_units")
	arms := make([]string, 0, 2*len(q.FactTypes))
	for _, ft := range q.FactTypes {
		arms = append(arms, semanticArm(table, ft, q.SemanticFetch, q.MinSimilarity, tagsClause, groupsClause, window))
	}
	args := []any{q.QueryEmbedding, q.BankID}
	if q.BM25 {
		for i, ft := range q.FactTypes {
			arms = append(arms, bm25Arm(table, ft, i, q.BM25Language, q.MinKeyword, tagsClause, groupsClause, window))
		}
		args = append(args, q.Limit, q.BM25Text)
	}
	return Statement{SQL: strings.Join(arms, "\nUNION ALL\n"), Args: append(args, filterArgs...)}, nil
}

func semanticArm(table, factType string, fetch int, minSimilarity float64, tagsClause, groupsClause, extra string) string {
	return "(SELECT " + recallCols + "," +
		"        1 - (embedding <=> $1::vector) AS similarity," +
		"        NULL::float AS bm25_score," +
		"        'semantic' AS source" +
		" FROM " + table +
		" WHERE bank_id = $2" +
		"   AND fact_type = '" + factType + "'" +
		"   AND embedding IS NOT NULL" +
		"   AND (1 - (embedding <=> $1::vector)) >= " + pyfmt.FloatRepr(minSimilarity) +
		"   " + tagsClause +
		"   " + groupsClause +
		"   " + extra +
		" ORDER BY embedding <=> $1::vector" +
		fmt.Sprintf(" LIMIT %d)", fetch)
}

func bm25Arm(table, factType string, index int, language string, minScore float64, tagsClause, groupsClause, extra string) string {
	score := "ts_rank_cd(search_vector, to_tsquery('" + language + "', $4))"
	arm := "(SELECT " + recallCols + "," +
		"        NULL::float AS similarity," +
		"        " + score + " AS bm25_score," +
		"        'bm25' AS source" +
		" FROM " + table +
		" WHERE bank_id = $2" +
		"   AND fact_type = '" + factType + "'" +
		"   AND search_vector @@ to_tsquery('" + language + "', $4)" +
		"   " + tagsClause +
		"   " + groupsClause +
		"   " + extra +
		" ORDER BY " + score + " DESC, id" +
		" LIMIT $3)"
	if minScore <= 0 {
		return arm
	}
	return fmt.Sprintf("(SELECT * FROM %s AS bm25_arm_%d WHERE bm25_score >= %s)", arm, index, pyfmt.FloatRepr(minScore))
}
