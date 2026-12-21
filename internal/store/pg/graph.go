package pg

import (
	"context"
	"fmt"
	"github.com/nkopylov/hindsight-go-port/internal/db/like"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// GraphMaxEdges caps the stored links one graph read returns.
const GraphMaxEdges = 10_000

const graphUnitColumns = "id, text, event_date, context, occurred_start, occurred_end, mentioned_at, " +
	"document_id, chunk_id, fact_type, tags, created_at, proof_count, source_memory_ids"

// SourceInObservationScopeSQL is a predicate on memory_units aliases obs and src: the source's
// tags contain the observation's or are contained by them. Only such a source lends an
// observation its entities.
func SourceInObservationScopeSQL(obs, src string) string {
	return fmt.Sprintf("(%s.tags @> %s.tags OR %s.tags <@ %s.tags)", src, obs, src, obs)
}

// EntityRowsForUnitsSQL selects unit_id, entity_id, canonical_name for the units in the uuid[]
// parameter $p: direct postings, and for an observation without any, the postings of its source
// memories inside its scope.
func (s *Store) EntityRowsForUnitsSQL(ctx context.Context, p int) string {
	ue, ents, mu := s.Table(ctx, "unit_entities"), s.Table(ctx, "entities"), s.Table(ctx, "memory_units")
	direct := fmt.Sprintf("SELECT ue.unit_id, e.id AS entity_id, e.canonical_name "+
		"FROM %s ue "+
		"JOIN %s e ON e.id = ue.entity_id "+
		"WHERE ue.unit_id = ANY($%d::uuid[])", ue, ents, p)
	inherited := fmt.Sprintf("SELECT obs.id AS unit_id, e.id AS entity_id, e.canonical_name "+
		"FROM %s obs "+
		"CROSS JOIN LATERAL unnest(obs.source_memory_ids) AS src_id "+
		"JOIN %s src ON src.id = src_id "+
		"JOIN %s src_ue ON src_ue.unit_id = src_id "+
		"JOIN %s e ON e.id = src_ue.entity_id "+
		"WHERE obs.id = ANY($%d::uuid[]) "+
		"AND obs.fact_type = 'observation' "+
		"AND obs.source_memory_ids IS NOT NULL "+
		"AND %s "+
		"AND NOT EXISTS (SELECT 1 FROM %s d WHERE d.unit_id = obs.id)", mu, mu, ue, ents, p, SourceInObservationScopeSQL("obs", "src"), ue)
	return "(" + direct + ") UNION (" + inherited + ")"
}

// GraphQuery filters the graph view's memories; empty strings filter nothing, Groups are resolved.
type GraphQuery struct {
	BankID, FactType, SearchQuery, DocumentID, ChunkID string
	Tags                                               []string
	TagsMatch                                          tags.Match
	Groups                                             []tags.Group
	Limit                                              int64
}

// GraphView is one graph read: the page of units (newest first), how many match, the stored links
// among the units and their source memories, and those memories' entity rows (an observation's
// inherited within its scope).
type GraphView struct {
	Units      []Record
	Total      int64
	Links      []Record
	EntityRows []Record
}

// GraphView reads the units, then the links and entity rows of the units plus their sources.
func (s *Store) GraphView(ctx context.Context, c *tx.Conn, q GraphQuery) (*GraphView, error) {
	units, total, err := s.graphUnits(ctx, c, q)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(units))
	var sources []string
	seen := map[string]bool{}
	for _, u := range units {
		ids = append(ids, u.Get("id").(uuid.UUID))
		srcs, _ := u.Get("source_memory_ids").([]any)
		for _, sid := range srcs {
			k := sid.(uuid.UUID).String()
			if !seen[k] {
				seen[k] = true
				sources = append(sources, k)
			}
		}
	}
	slices.Sort(sources)
	for _, k := range sources {
		ids = append(ids, uuid.MustParse(k))
	}
	out := &GraphView{Units: units, Total: total}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := c.Query(ctx, fmt.Sprintf(`
        SELECT ml.from_unit_id,
               ml.to_unit_id,
               ml.link_type,
               ml.weight,
               NULL::text AS entity_name
        FROM %s ml
        WHERE ml.from_unit_id = ANY($1::uuid[])
          AND ml.to_unit_id = ANY($1::uuid[])
        ORDER BY ml.weight DESC NULLS LAST
        LIMIT $2
        `, s.Table(ctx, "memory_links")), idTexts(ids), GraphMaxEdges)
	if err != nil {
		return nil, err
	}
	if out.Links, err = CollectRecords(rows); err != nil {
		return nil, err
	}
	rows, err = c.Query(ctx, s.EntityRowsForUnitsSQL(ctx, 1)+" ORDER BY unit_id", idTexts(ids))
	if err != nil {
		return nil, err
	}
	if out.EntityRows, err = CollectRecords(rows); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) graphUnits(ctx context.Context, c *tx.Conn, q GraphQuery) ([]Record, int64, error) {
	var conditions []string
	var params []any
	bankPlaceholder := 0
	if q.BankID != "" {
		params = append(params, q.BankID)
		bankPlaceholder = len(params)
		conditions = append(conditions, fmt.Sprintf("bank_id = $%d", bankPlaceholder))
	}
	if q.FactType != "" {
		params = append(params, q.FactType)
		conditions = append(conditions, fmt.Sprintf("fact_type = $%d", len(params)))
	}
	for _, src := range []struct{ column, value string }{{"document_id", q.DocumentID}, {"chunk_id", q.ChunkID}} {
		if src.value == "" {
			continue
		}
		params = append(params, src.value)
		obs, err := s.observationsViaSourceMatchSQL(ctx, src.column, len(params), bankPlaceholder)
		if err != nil {
			return nil, 0, err
		}
		conditions = append(conditions, fmt.Sprintf("(%s = $%d OR (fact_type = 'observation' AND %s))", src.column, len(params), obs))
	}
	if q.SearchQuery != "" {
		params = append(params, "%"+like.Escape(q.SearchQuery)+"%")
		conditions = append(conditions, fmt.Sprintf("(text ILIKE $%d ESCAPE '!' OR context ILIKE $%d ESCAPE '!')", len(params), len(params)))
	}
	if len(q.Tags) > 0 {
		clause, err := tags.WhereClauseSimple(q.Tags, len(params)+1, "", q.TagsMatch)
		if err != nil {
			return nil, 0, err
		}
		if clause != "" {
			conditions = append(conditions, strings.TrimPrefix(clause, "AND "))
			params = append(params, q.Tags)
		}
	} else if q.TagsMatch == tags.Exact {
		conditions = append(conditions, "(tags IS NULL OR tags = '{}')")
	}
	if len(q.Groups) > 0 {
		built, err := tags.GroupsWhereClause(q.Groups, len(params)+1, "")
		if err != nil {
			return nil, 0, err
		}
		conditions = append(conditions, strings.TrimPrefix(built.SQL, "AND "))
		params = append(params, built.Params...)
	}
	where := ""
	if len(conditions) > 0 {
		where = "WHERE " + strings.Join(conditions, " AND ")
	}
	mu := s.Table(ctx, "memory_units")
	var total int64
	if err := c.QueryRow(ctx, fmt.Sprintf("SELECT COUNT(*) AS total FROM %s %s", mu, where), params...).Scan(&total); err != nil {
		return nil, 0, err
	}
	params = append(params, q.Limit)
	rows, err := c.Query(ctx, fmt.Sprintf(`
        SELECT %s
        FROM %s
        %s
        ORDER BY mentioned_at DESC NULLS LAST, event_date DESC
        LIMIT $%d
        `, graphUnitColumns, mu, where, len(params)), params...)
	if err != nil {
		return nil, 0, err
	}
	units, err := CollectRecords(rows)
	return units, total, err
}
