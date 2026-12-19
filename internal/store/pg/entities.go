package pg

import (
	"context"
	"fmt"
	"github.com/nkopylov/hindsight-go-port/internal/db/like"
	"math/big"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// FewPostings is how many postings the wanted entities may have before a scoped entity read
// stops narrowing to them.
const FewPostings = 5000

// TagFilter is a tag filter on the memories behind an entity read; Groups are already resolved.
type TagFilter struct {
	Tags   []string
	Match  tags.Match
	Groups []tags.Group
}

func (f TagFilter) active() bool { return tags.FilterActive(f.Tags, f.Match, f.Groups) }

func (f TagFilter) clause() (tags.Clause, error) {
	return tags.FilterClause(f.Tags, f.Match, f.Groups, 2)
}

// EntityListItem is one entity of a list page; Metadata is the decoded jsonb value.
type EntityListItem struct {
	ID, CanonicalName, EntityKind string
	MentionCount                  int64
	FirstSeen, LastSeen           *string
	Metadata                      any
}

// EntityList is one page of a bank's entities.
type EntityList struct {
	Items                []EntityListItem
	Total, Limit, Offset int64
}

// int64Arg is n for a bigint query argument; one outside int64 fails like the driver does.
func int64Arg(n *big.Int, argNum int) (int64, error) {
	if n == nil || !n.IsInt64() {
		return 0, fmt.Errorf("invalid input for query argument $%d: %v (value out of int64 range)", argNum, n)
	}
	return n.Int64(), nil
}

func isoStr(v any) *string {
	if s, ok := Iso(v).(string); ok {
		return &s
	}
	return nil
}

func entityMetadata(v any) any {
	if v == nil {
		return pyjson.NewOrderedMap()
	}
	s, ok := v.(string)
	if !ok {
		return v
	}
	out, err := pyjson.LoadsString(s)
	if err != nil {
		return pyjson.NewOrderedMap()
	}
	return out
}

func entityListItem(r Record) EntityListItem {
	n, _ := r.Get("mention_count").(int64)
	return EntityListItem{
		ID:            r.Get("id").(uuid.UUID).String(),
		CanonicalName: r.Get("canonical_name").(string),
		EntityKind:    r.Get("entity_kind").(string),
		MentionCount:  n,
		FirstSeen:     isoStr(r.Get("first_seen")),
		LastSeen:      isoStr(r.Get("last_seen")),
		Metadata:      entityMetadata(r.Get("metadata")),
	}
}

// VisibleEntityMentionsSQL selects unit_id, entity_id, seen_at: one row per entity a memory
// passing tagClauseSQL mentions, directly or (for an observation without direct postings) through
// its source memories. $1 is the bank id; fewEntitiesSQL, when set, narrows the read to those
// entities while they have at most FewPostings postings.
func (s *Store) VisibleEntityMentionsSQL(ctx context.Context, tagClauseSQL, fewEntitiesSQL string) string {
	ue := s.Table(ctx, "unit_entities")
	visible := fmt.Sprintf(`(
            SELECT id, fact_type, tags, COALESCE(occurred_start, mentioned_at, event_date) AS seen_at, source_memory_ids
            FROM %s
            WHERE bank_id = $1 %s
        )`, s.Table(ctx, "memory_units"), tagClauseSQL)
	sourcesJoin := fmt.Sprintf("FROM %s vu CROSS JOIN LATERAL unnest(vu.source_memory_ids) AS src_id JOIN %s src ON src.id = src_id JOIN %s src_ue ON src_ue.unit_id = src_id",
		visible, s.Table(ctx, "memory_units"), ue)

	mentions := func(gate string, narrow bool) string {
		only := func(col string) string {
			if narrow {
				return fmt.Sprintf("AND %s IN (%s)", col, fewEntitiesSQL)
			}
			return ""
		}
		cites := ""
		if narrow {
			cites = fmt.Sprintf("AND vu.source_memory_ids && ARRAY(SELECT unit_id FROM %s WHERE entity_id IN (%s))", ue, fewEntitiesSQL)
		}
		return fmt.Sprintf(`
        SELECT ue.unit_id, ue.entity_id, vu.seen_at
        FROM %s ue
        JOIN %s vu ON vu.id = ue.unit_id
        WHERE %s %s
        UNION
        SELECT vu.id AS unit_id, src_ue.entity_id, vu.seen_at
        %s
        WHERE %s
          AND vu.fact_type = 'observation'
          AND %s
          AND NOT EXISTS (SELECT 1 FROM %s d WHERE d.unit_id = vu.id)
          %s
          %s
        `, ue, visible, gate, only("ue.entity_id"), sourcesJoin, gate, SourceInObservationScopeSQL("vu", "src"), ue, only("src_ue.entity_id"), cites)
	}

	if fewEntitiesSQL == "" {
		return mentions("1 = 1", false)
	}
	few := fmt.Sprintf(`(SELECT COUNT(*) FROM (
            SELECT 1 FROM %s WHERE entity_id IN (%s) FETCH FIRST %d ROWS ONLY
        ) capped) <= %d`, ue, fewEntitiesSQL, FewPostings+1, FewPostings)
	return fmt.Sprintf(`
        SELECT * FROM (%s) narrowed
        UNION ALL
        SELECT * FROM (%s) everything
    `, mentions(few, true), mentions("NOT ("+few+")", false))
}

// VisibleEntityStatsSQL selects entity_id, mention_count, first_seen, last_seen over the
// memories passing tagClauseSQL; an entity with no visible mention has no row.
func (s *Store) VisibleEntityStatsSQL(ctx context.Context, tagClauseSQL, fewEntitiesSQL string) string {
	return fmt.Sprintf(`
        SELECT vm.entity_id,
               COUNT(*) AS mention_count,
               MIN(vm.seen_at) AS first_seen,
               MAX(vm.seen_at) AS last_seen
        FROM (%s) vm
        GROUP BY vm.entity_id
    `, s.VisibleEntityMentionsSQL(ctx, tagClauseSQL, fewEntitiesSQL))
}

// ListEntities is one page of the bank's entities by mention count; with an active tag filter
// only entities a matching memory mentions, with counts and dates from those memories. search
// (empty: none) is a case-insensitive substring of the canonical name.
func (s *Store) ListEntities(ctx context.Context, c *tx.Conn, bankID, search string, f TagFilter, limit int64, offset *big.Int) (*EntityList, error) {
	if f.active() {
		return s.listEntitiesTagFiltered(ctx, c, bankID, search, f, limit, offset)
	}
	conditions := []string{"bank_id = $1"}
	params := []any{bankID}
	if search != "" {
		params = append(params, "%"+like.Escape(search)+"%")
		conditions = append(conditions, fmt.Sprintf("canonical_name ILIKE $%d ESCAPE '!'", len(params)))
	}
	where := strings.Join(conditions, " AND ")
	table := s.Table(ctx, "entities")
	var total int64
	if err := c.QueryRow(ctx, fmt.Sprintf(`
        SELECT COUNT(*) as total
        FROM %s
        WHERE %s
        `, table, where), params...).Scan(&total); err != nil {
		return nil, err
	}
	off, err := int64Arg(offset, len(params)+2)
	if err != nil {
		return nil, err
	}
	rows, err := c.Query(ctx, fmt.Sprintf(`
        SELECT id, canonical_name, entity_kind, mention_count, first_seen, last_seen, metadata
        FROM %s
        WHERE %s
        ORDER BY mention_count DESC, last_seen DESC, id ASC
        LIMIT $%d OFFSET $%d
        `, table, where, len(params)+1, len(params)+2), append(params, limit, off)...)
	if err != nil {
		return nil, err
	}
	return entityPage(rows, total, limit, off)
}

func entityPage(rows pgx.Rows, total, limit, offset int64) (*EntityList, error) {
	recs, err := CollectRecords(rows)
	if err != nil {
		return nil, err
	}
	out := &EntityList{Items: make([]EntityListItem, len(recs)), Total: total, Limit: limit, Offset: offset}
	for i, r := range recs {
		out.Items[i] = entityListItem(r)
	}
	return out, nil
}

func (s *Store) listEntitiesTagFiltered(ctx context.Context, c *tx.Conn, bankID, search string, f TagFilter, limit int64, offset *big.Int) (*EntityList, error) {
	built, err := f.clause()
	if err != nil {
		return nil, err
	}
	params := append([]any{bankID}, built.Params...)
	searchClause, matchingIDs := "", ""
	if search != "" {
		params = append(params, "%"+like.Escape(search)+"%")
		searchClause = fmt.Sprintf("AND canonical_name ILIKE $%d ESCAPE '!'", len(params))
		matchingIDs = fmt.Sprintf("SELECT id FROM %s WHERE bank_id = $1 %s", s.Table(ctx, "entities"), searchClause)
	}
	from := fmt.Sprintf(`
        FROM %s e
        JOIN (%s) s ON s.entity_id = e.id
        WHERE e.bank_id = $1 %s
    `, s.Table(ctx, "entities"), s.VisibleEntityStatsSQL(ctx, built.SQL, matchingIDs), searchClause)
	var total int64
	if err := c.QueryRow(ctx, "SELECT COUNT(*) AS total "+from, params...).Scan(&total); err != nil {
		return nil, err
	}
	off, err := int64Arg(offset, len(params)+2)
	if err != nil {
		return nil, err
	}
	rows, err := c.Query(ctx, fmt.Sprintf(`
        SELECT e.id, e.canonical_name, e.entity_kind, s.mention_count, s.first_seen, s.last_seen, e.metadata
        %s
        ORDER BY s.mention_count DESC, s.last_seen DESC, e.id ASC
        LIMIT $%d OFFSET $%d
        `, from, len(params)+1, len(params)+2), append(params, limit, off)...)
	if err != nil {
		return nil, err
	}
	return entityPage(rows, total, limit, off)
}

// EntityDetail is one entity's registry row for the detail view.
type EntityDetail struct {
	ID, CanonicalName   string
	MentionCount        int64
	FirstSeen, LastSeen *string
	Metadata            any
}

// GetEntityDetail is the entity, or nil when the bank has no such entity or, under an active tag
// filter, no matching memory mentions it.
func (s *Store) GetEntityDetail(ctx context.Context, c *tx.Conn, bankID string, entityID uuid.UUID, f TagFilter) (*EntityDetail, error) {
	var rows pgx.Rows
	var err error
	table := s.Table(ctx, "entities")
	if f.active() {
		built, cerr := f.clause()
		if cerr != nil {
			return nil, cerr
		}
		idParam := fmt.Sprintf("$%d", len(built.Params)+2)
		rows, err = c.Query(ctx, fmt.Sprintf(`
            SELECT e.id, e.canonical_name, s.mention_count, s.first_seen, s.last_seen, e.metadata
            FROM %s e
            JOIN (%s) s ON s.entity_id = e.id
            WHERE e.bank_id = $1 AND e.id = %s
            `, table, s.VisibleEntityStatsSQL(ctx, built.SQL, idParam), idParam),
			append(append([]any{bankID}, built.Params...), entityID)...)
	} else {
		rows, err = c.Query(ctx, fmt.Sprintf(`
            SELECT id, canonical_name, mention_count, first_seen, last_seen, metadata
            FROM %s
            WHERE bank_id = $1 AND id = $2
            `, table), bankID, entityID)
	}
	if err != nil {
		return nil, err
	}
	recs, err := CollectRecords(rows)
	if err != nil || len(recs) == 0 {
		return nil, err
	}
	r := recs[0]
	n, _ := r.Get("mention_count").(int64)
	return &EntityDetail{
		ID:            r.Get("id").(uuid.UUID).String(),
		CanonicalName: r.Get("canonical_name").(string),
		MentionCount:  n,
		FirstSeen:     isoStr(r.Get("first_seen")),
		LastSeen:      isoStr(r.Get("last_seen")),
		Metadata:      entityMetadata(r.Get("metadata")),
	}, nil
}

// GraphNode is an entity of the co-occurrence graph.
type GraphNode struct {
	ID, Label    string
	MentionCount int64
}

// GraphEdge is a co-occurrence edge; LastCooccurred is nil when the row has none.
type GraphEdge struct {
	Source, Target string
	Count          int64
	LastCooccurred *string
}

// EntityGraph is the co-occurrence graph: nodes in order of first appearance among the edges.
type EntityGraph struct {
	Nodes []GraphNode
	Edges []GraphEdge
	Limit int64
}

// EntityGraph is the bank's strongest co-occurrence edges (at most limit, count at least
// minCount); with an active tag filter recomputed from the matching memories.
func (s *Store) EntityGraph(ctx context.Context, c *tx.Conn, bankID string, limit int64, minCount *big.Int, f TagFilter) (*EntityGraph, error) {
	var rows pgx.Rows
	var err error
	entities := s.Table(ctx, "entities")
	if f.active() {
		built, cerr := f.clause()
		if cerr != nil {
			return nil, cerr
		}
		mc, merr := int64Arg(minCount, len(built.Params)+2)
		if merr != nil {
			return nil, merr
		}
		params := append(append([]any{bankID}, built.Params...), mc, limit)
		rows, err = c.Query(ctx, fmt.Sprintf(`
        WITH ve AS (%s),
        pairs AS (
            -- One row per unordered pair, smaller id first, like the materialized table.
            SELECT a.entity_id AS entity_id_1,
                   b.entity_id AS entity_id_2,
                   COUNT(*) AS cooccurrence_count,
                   MAX(a.seen_at) AS last_cooccurred
            FROM ve a
            JOIN ve b ON b.unit_id = a.unit_id AND a.entity_id < b.entity_id
            GROUP BY a.entity_id, b.entity_id
            HAVING COUNT(*) >= $%d
        ),
        stats AS (
            SELECT entity_id, COUNT(*) AS mention_count FROM ve GROUP BY entity_id
        )
        SELECT p.entity_id_1,
               p.entity_id_2,
               p.cooccurrence_count,
               p.last_cooccurred,
               e1.canonical_name AS name_1,
               s1.mention_count  AS mention_count_1,
               e2.canonical_name AS name_2,
               s2.mention_count  AS mention_count_2
        FROM pairs p
        JOIN %s e1 ON e1.id = p.entity_id_1
        JOIN %s e2 ON e2.id = p.entity_id_2
        JOIN stats s1 ON s1.entity_id = p.entity_id_1
        JOIN stats s2 ON s2.entity_id = p.entity_id_2
        WHERE e1.bank_id = $1
          AND e2.bank_id = $1
        ORDER BY p.cooccurrence_count DESC, p.last_cooccurred DESC
        LIMIT $%d
        `, s.VisibleEntityMentionsSQL(ctx, built.SQL, ""), len(params)-1, entities, entities, len(params)), params...)
	} else {
		mc, merr := int64Arg(minCount, 2)
		if merr != nil {
			return nil, merr
		}
		rows, err = c.Query(ctx, fmt.Sprintf(`
        SELECT ec.entity_id_1,
               ec.entity_id_2,
               ec.cooccurrence_count,
               ec.last_cooccurred,
               e1.canonical_name AS name_1,
               e1.mention_count  AS mention_count_1,
               e2.canonical_name AS name_2,
               e2.mention_count  AS mention_count_2
        FROM %s ec
        JOIN %s e1 ON e1.id = ec.entity_id_1
        JOIN %s e2 ON e2.id = ec.entity_id_2
        WHERE e1.bank_id = $1
          AND e2.bank_id = $1
          AND ec.cooccurrence_count >= $2
        ORDER BY ec.cooccurrence_count DESC, ec.last_cooccurred DESC
        LIMIT $3
        `, s.Table(ctx, "entity_cooccurrences"), entities, entities), bankID, mc, limit)
	}
	if err != nil {
		return nil, err
	}
	recs, err := CollectRecords(rows)
	if err != nil {
		return nil, err
	}
	g := &EntityGraph{Nodes: []GraphNode{}, Edges: make([]GraphEdge, 0, len(recs)), Limit: limit}
	seen := map[string]bool{}
	for _, r := range recs {
		for _, end := range []string{"1", "2"} {
			id := r.Get("entity_id_" + end).(uuid.UUID).String()
			if seen[id] {
				continue
			}
			seen[id] = true
			n, _ := r.Get("mention_count_" + end).(int64)
			g.Nodes = append(g.Nodes, GraphNode{ID: id, Label: r.Get("name_" + end).(string), MentionCount: n})
		}
		count, _ := r.Get("cooccurrence_count").(int64)
		g.Edges = append(g.Edges, GraphEdge{
			Source:         r.Get("entity_id_1").(uuid.UUID).String(),
			Target:         r.Get("entity_id_2").(uuid.UUID).String(),
			Count:          count,
			LastCooccurred: isoStr(r.Get("last_cooccurred")),
		})
	}
	return g, nil
}
