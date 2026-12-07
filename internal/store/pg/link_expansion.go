package pg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

var memoryUnitColumnList = []string{
	"id", "text", "context", "event_date", "occurred_start", "occurred_end", "mentioned_at",
	"fact_type", "document_id", "chunk_id", "tags", "proof_count",
}

// memoryUnitColumns is the link-expansion projection, alias-qualified when alias is set, four
// columns per line with continuation lines indented by indent spaces.
func memoryUnitColumns(alias string, indent int) string {
	prefix := ""
	if alias != "" {
		prefix = alias + "."
	}
	var lines []string
	for i := 0; i < len(memoryUnitColumnList); i += 4 {
		cols := make([]string, 0, 4)
		for _, c := range memoryUnitColumnList[i:min(i+4, len(memoryUnitColumnList))] {
			cols = append(cols, prefix+c)
		}
		lines = append(lines, strings.Join(cols, ", "))
	}
	return strings.Join(lines, ",\n"+strings.Repeat(" ", indent))
}

// GraphSeedsQuery is the graph arm's own entry-point search, used when the dense arm's rows do
// not cover the graph seed threshold.
type GraphSeedsQuery struct {
	QueryEmbedding string
	BankID         string
	FactType       string
	Threshold      float64
	Limit          int
	RecallFilter
}

// GraphSeedsSQL ranks the fact type's embedded units above the threshold by distance.
func (s *Store) GraphSeedsSQL(ctx context.Context, q GraphSeedsQuery) (Statement, error) {
	tagsClause, groupsClause, window, filterArgs, err := q.filterSQL(6, "")
	if err != nil {
		return Statement{}, err
	}
	sql := `
        SELECT id, text, context, event_date, occurred_start, occurred_end,
               mentioned_at, fact_type, document_id, chunk_id, tags, proof_count,
               1 - (embedding <=> $1::vector) AS similarity
        FROM ` + s.Table(ctx, "memory_units") + `
        WHERE bank_id = $2
          AND embedding IS NOT NULL
          AND fact_type = $3
          AND (1 - (embedding <=> $1::vector)) >= $4
          ` + tagsClause + `
          ` + groupsClause + `
          ` + window + `
        ORDER BY embedding <=> $1::vector
        LIMIT $5
        `
	args := append([]any{q.QueryEmbedding, q.BankID, q.FactType, q.Threshold, q.Limit}, filterArgs...)
	return Statement{SQL: sql, Args: args}, nil
}

// GraphExpansionQuery is one fact type's link expansion from the ordered seed ids.
type GraphExpansionQuery struct {
	SeedIDs        []string
	FactType       string
	Budget         int
	PerEntityLimit int
	CreatedAfter   *time.Time
	CreatedBefore  *time.Time
}

func (q GraphExpansionQuery) window() RecallFilter {
	return RecallFilter{CreatedAfter: q.CreatedAfter, CreatedBefore: q.CreatedBefore}
}

// GraphExpansionSQL is the single entity + semantic + causal query: the fused source traversal
// for observations, the combined CTE chain for every other fact type. Rows carry a source column.
func (s *Store) GraphExpansionSQL(ctx context.Context, q GraphExpansionQuery) Statement {
	if q.FactType == "observation" {
		return s.observationExpansionSQL(ctx, q)
	}
	sql := `
            WITH ` + s.entityExpansionCTE(ctx, q) + `,
            ` + s.semanticCausalCTE(ctx, q) + `
            SELECT * FROM entity_expanded
            UNION ALL
            SELECT * FROM semantic_expanded
            UNION ALL
            SELECT * FROM causal_expanded
            `
	return Statement{SQL: sql, Args: q.combinedArgs()}
}

// GraphExpansionFallbackSQL drops the entity CTE after the combined query timed out; observations
// have no fallback.
func (s *Store) GraphExpansionFallbackSQL(ctx context.Context, q GraphExpansionQuery) Statement {
	sql := `
                WITH ` + s.semanticCausalCTE(ctx, q) + `
                SELECT * FROM semantic_expanded
                UNION ALL
                SELECT * FROM causal_expanded
                LIMIT $3
                `
	return Statement{SQL: sql, Args: q.combinedArgs()}
}

func (q GraphExpansionQuery) combinedArgs() []any {
	return append([]any{q.SeedIDs, q.FactType, q.Budget}, q.window().windowParams()...)
}

func (s *Store) entityExpansionCTE(ctx context.Context, q GraphExpansionQuery) string {
	mu, ue := s.Table(ctx, "memory_units"), s.Table(ctx, "unit_entities")
	return `
            seed_entities AS (
                SELECT DISTINCT ue.entity_id
                FROM ` + ue + ` ue
                WHERE ue.unit_id = ANY($1::uuid[])
            ),
            entity_expanded AS (
                SELECT ` + memoryUnitColumns("mu", 23) + `,
                       COUNT(DISTINCT se.entity_id)::float AS score,
                       'entity'::text AS source
                FROM seed_entities se
                CROSS JOIN LATERAL (
                    SELECT ue_target.unit_id
                    FROM ` + ue + ` ue_target
                    WHERE ue_target.entity_id = se.entity_id
                      AND ue_target.unit_id != ALL($1::uuid[])
                      -- Filter before applying the cap: candidates from other fact
                      -- types, or outside the recall window, must not consume this
                      -- entity's bounded fan-out.
                      AND EXISTS (
                          SELECT 1
                          FROM ` + mu + ` mu_target
                          WHERE mu_target.id = ue_target.unit_id
                            AND mu_target.fact_type = $2
                            ` + q.window().windowClause(4, "mu_target") + `
                      )
                    ORDER BY ue_target.unit_id DESC
                    LIMIT ` + strconv.Itoa(q.PerEntityLimit) + `
                ) t
                JOIN ` + mu + ` mu ON mu.id = t.unit_id
                GROUP BY mu.id
                ORDER BY score DESC, mu.text COLLATE "C", mu.occurred_start NULLS FIRST, mu.mentioned_at NULLS FIRST, mu.id
                LIMIT $3
            )`
}

func (s *Store) semanticCausalCTE(ctx context.Context, q GraphExpansionQuery) string {
	ml, mu := s.Table(ctx, "memory_links"), s.Table(ctx, "memory_units")
	window := q.window().windowClause(4, "mu")
	return `
            semantic_expanded AS (
                SELECT
                    ` + memoryUnitColumns("", 20) + `,
                    MAX(weight) AS score,
                    'semantic'::text AS source
                FROM (
                    SELECT
                        ` + memoryUnitColumns("mu", 24) + `,
                        ml.weight
                    FROM ` + ml + ` ml
                    JOIN ` + mu + ` mu ON mu.id = ml.to_unit_id
                    WHERE ml.from_unit_id = ANY($1::uuid[])
                      AND ml.link_type = 'semantic'
                      AND mu.fact_type = $2
                      AND mu.id != ALL($1::uuid[])
                      ` + window + `
                    UNION ALL
                    SELECT
                        ` + memoryUnitColumns("mu", 24) + `,
                        ml.weight
                    FROM ` + ml + ` ml
                    JOIN ` + mu + ` mu ON mu.id = ml.from_unit_id
                    WHERE ml.to_unit_id = ANY($1::uuid[])
                      AND ml.link_type = 'semantic'
                      AND mu.fact_type = $2
                      AND mu.id != ALL($1::uuid[])
                      ` + window + `
                ) sem_raw
                GROUP BY ` + memoryUnitColumns("", 25) + `
                ORDER BY score DESC, text COLLATE "C", occurred_start NULLS FIRST, mentioned_at NULLS FIRST, id
                LIMIT $3
            ),
            causal_expanded AS (
                SELECT DISTINCT ON (mu.id)
                    ` + memoryUnitColumns("mu", 20) + `,
                    ml.weight AS score,
                    'causal'::text AS source
                FROM ` + ml + ` ml
                JOIN ` + mu + ` mu ON ml.to_unit_id = mu.id
                WHERE ml.from_unit_id = ANY($1::uuid[])
                  AND ml.link_type IN ('causes', 'caused_by', 'enables', 'prevents')
                  AND mu.fact_type = $2
                  ` + window + `
                ORDER BY mu.id, ml.weight DESC
                LIMIT $3
            )`
}

func (s *Store) observationExpansionSQL(ctx context.Context, q GraphExpansionQuery) Statement {
	mu, ue, ml := s.Table(ctx, "memory_units"), s.Table(ctx, "unit_entities"), s.Table(ctx, "memory_links")
	window := q.window().windowClause(3, "mu")
	sql := `
            WITH seed_sources AS (
                SELECT DISTINCT unnest(source_memory_ids) AS source_id
                FROM ` + mu + `
                WHERE id = ANY($1::uuid[])
                  AND source_memory_ids IS NOT NULL
            ),
            source_entities AS (
                SELECT DISTINCT ue_seed.entity_id
                FROM seed_sources ss
                JOIN ` + ue + ` ue_seed ON ue_seed.unit_id = ss.source_id
            ),
            connected_sources AS (
                SELECT DISTINCT t.unit_id AS source_id
                FROM (
                    SELECT
                        ue_target.unit_id,
                        row_number() OVER (
                            PARTITION BY ue_target.entity_id
                            ORDER BY ue_target.unit_id DESC
                        ) AS rn
                    FROM ` + ue + ` ue_target
                    JOIN source_entities se ON se.entity_id = ue_target.entity_id
                ) t
                WHERE t.rn <= ` + strconv.Itoa(q.PerEntityLimit) + `
                  AND NOT EXISTS (
                      SELECT 1 FROM seed_sources ss WHERE ss.source_id = t.unit_id
                  )
            ),
            candidate_ids AS (
                SELECT DISTINCT o.id
                FROM connected_sources cs
                CROSS JOIN LATERAL (
                    SELECT m.id
                    FROM ` + mu + ` m
                    WHERE m.source_memory_ids @> ARRAY[cs.source_id]
                    OFFSET 0
                ) o
            ),
            candidates AS (
                SELECT
                    ` + memoryUnitColumns("mu", 20) + `,
                    mu.source_memory_ids
                FROM ` + mu + ` mu
                JOIN candidate_ids ci ON ci.id = mu.id
                WHERE mu.fact_type = 'observation'
                  AND mu.id != ALL($1::uuid[])
                  ` + window + `
            ),
            scored AS (
                SELECT c.id, COUNT(DISTINCT cs.source_id)::float AS score
                FROM candidates c
                CROSS JOIN LATERAL unnest(c.source_memory_ids) AS s(source_id)
                JOIN connected_sources cs ON cs.source_id = s.source_id
                GROUP BY c.id
            ),
            observation_entity_expanded AS (
                SELECT
                    ` + memoryUnitColumns("c", 20) + `,
                    sc.score,
                    'entity'::text AS source
                FROM candidates c
                JOIN scored sc ON sc.id = c.id
                ORDER BY sc.score DESC, c.text COLLATE "C", c.occurred_start NULLS FIRST, c.mentioned_at NULLS FIRST, c.id
                LIMIT $2
            ),
            -- Exact v0.5.6 query shape: GROUP BY + MAX(weight) for semantic,
            -- DISTINCT ON for causal, hardcoded to fact_type='observation'.
            semantic_expanded AS (
                SELECT
                    ` + memoryUnitColumns("", 20) + `,
                    MAX(weight) AS score,
                    'semantic'::text AS source
                FROM (
                    SELECT ` + memoryUnitColumns("mu", 27) + `,
                           ml.weight
                    FROM ` + ml + ` ml JOIN ` + mu + ` mu ON mu.id = ml.to_unit_id
                    WHERE ml.from_unit_id = ANY($1::uuid[])
                      AND ml.link_type = 'semantic' AND mu.fact_type = 'observation'
                      AND mu.id != ALL($1::uuid[])
                      ` + window + `
                    UNION ALL
                    SELECT ` + memoryUnitColumns("mu", 27) + `,
                           ml.weight
                    FROM ` + ml + ` ml JOIN ` + mu + ` mu ON mu.id = ml.from_unit_id
                    WHERE ml.to_unit_id = ANY($1::uuid[])
                      AND ml.link_type = 'semantic' AND mu.fact_type = 'observation'
                      AND mu.id != ALL($1::uuid[])
                      ` + window + `
                ) sem_raw
                GROUP BY ` + memoryUnitColumns("", 25) + `
                ORDER BY score DESC, text COLLATE "C", occurred_start NULLS FIRST, mentioned_at NULLS FIRST, id LIMIT $2
            ),
            causal_expanded AS (
                SELECT DISTINCT ON (mu.id)
                    ` + memoryUnitColumns("mu", 20) + `,
                    ml.weight AS score, 'causal'::text AS source
                FROM ` + ml + ` ml JOIN ` + mu + ` mu ON ml.to_unit_id = mu.id
                WHERE ml.from_unit_id = ANY($1::uuid[])
                  AND ml.link_type IN ('causes', 'caused_by', 'enables', 'prevents')
                  AND mu.fact_type = 'observation'
                  ` + window + `
                ORDER BY mu.id, ml.weight DESC LIMIT $2
            )
            SELECT * FROM observation_entity_expanded
            UNION ALL
            SELECT * FROM semantic_expanded
            UNION ALL
            SELECT * FROM causal_expanded
            `
	return Statement{SQL: sql, Args: append([]any{q.SeedIDs, q.Budget}, q.window().windowParams()...)}
}

const sqlstateQueryCanceled = "57014"

// LinkExpansion is the graph arm: seeds, one expansion query over entity, semantic and causal
// links, and the additive merge.
type LinkExpansion struct {
	store *Store
	st    *config.StaticConfig
	// forceTimeout, when set and true, makes the expansion query time out without running.
	forceTimeout func() bool
}

func NewLinkExpansion(s *Store, st *config.StaticConfig) *LinkExpansion {
	return &LinkExpansion{store: s, st: st}
}

// Retrieve returns at most q.Budget expanded units of q.FactType with their activation.
func (g *LinkExpansion) Retrieve(ctx context.Context, conns recall.Conns, q recall.GraphQuery) ([]*recall.RetrievalResult, error) {
	exp, seeded, err := g.expand(ctx, conns, q)
	if err != nil {
		return nil, err
	}
	if !seeded {
		return []*recall.RetrievalResult{}, nil
	}
	return recall.MergeGraph(exp, q.Budget, q.Filter)
}

func (g *LinkExpansion) expand(ctx context.Context, conns recall.Conns, q recall.GraphQuery) (recall.Expansion, bool, error) {
	c, release, err := conns.Acquire(ctx)
	if err != nil {
		return recall.Expansion{}, false, err
	}
	defer release()
	seeds := q.Seeds
	if !q.SeedsPreselected {
		if seeds, err = g.findSeeds(ctx, c, q); err != nil {
			return recall.Expansion{}, false, err
		}
	}
	if len(seeds) == 0 {
		return recall.Expansion{}, false, nil
	}
	eq := GraphExpansionQuery{
		SeedIDs:        recall.OrderSeedIDs(seeds),
		FactType:       q.FactType,
		Budget:         q.Budget,
		PerEntityLimit: g.st.LinkExpansionPerEntityLimit,
		CreatedAfter:   q.CreatedAfter,
		CreatedBefore:  q.CreatedBefore,
	}
	recs, timedOut, err := g.fetchExpansion(ctx, c, g.store.GraphExpansionSQL(ctx, eq))
	if err != nil {
		return recall.Expansion{}, false, err
	}
	if timedOut {
		timeout := pyfmt.FloatRepr(g.st.LinkExpansionTimeout)
		if q.FactType == "observation" {
			slog.Warn(fmt.Sprintf("[LinkExpansion] Observation expansion timed out after %ss, skipping graph results for fact_type=observation", timeout))
			return recall.Expansion{}, true, nil
		}
		slog.Warn(fmt.Sprintf("[LinkExpansion] Entity expansion timed out after %ss for fact_type=%s, falling back to semantic+causal only", timeout, q.FactType))
		if recs, err = fetchRecall(ctx, c, g.store.GraphExpansionFallbackSQL(ctx, eq)); err != nil {
			return recall.Expansion{}, false, err
		}
	}
	exp, err := splitExpansion(recs)
	return exp, true, err
}

func (g *LinkExpansion) findSeeds(ctx context.Context, c *tx.Conn, q recall.GraphQuery) ([]*recall.RetrievalResult, error) {
	stmt, err := g.store.GraphSeedsSQL(ctx, GraphSeedsQuery{
		QueryEmbedding: q.QueryEmbedding,
		BankID:         q.BankID,
		FactType:       q.FactType,
		Threshold:      g.st.GraphSeedMinSimilarity,
		Limit:          GraphSeedLimit,
		RecallFilter:   RecallFilter(q.Filter),
	})
	if err != nil {
		return nil, err
	}
	recs, err := fetchRecall(ctx, c, stmt)
	if err != nil {
		return nil, err
	}
	seeds := make([]*recall.RetrievalResult, len(recs))
	for i, r := range recs {
		if seeds[i], err = retrievalFromRecord(r); err != nil {
			return nil, err
		}
	}
	return seeds, nil
}

// fetchExpansion runs the expansion query and has the server cancel it once the configured
// timeout passes, which keeps the connection usable for the fallback; timedOut reports a query
// that the deadline cancelled or a timeout of zero or less.
func (g *LinkExpansion) fetchExpansion(ctx context.Context, c *tx.Conn, st Statement) (recs []Record, timedOut bool, err error) {
	if g.forceTimeout != nil && g.forceTimeout() {
		return nil, true, nil
	}
	timeout := time.Duration(g.st.LinkExpansionTimeout * float64(time.Second))
	if timeout <= 0 {
		return nil, true, nil
	}
	var fired atomic.Bool
	done := make(chan struct{})
	timer := time.AfterFunc(timeout, func() {
		defer close(done)
		fired.Store(true)
		_ = c.Raw().PgConn().CancelRequest(context.WithoutCancel(ctx))
	})
	recs, err = fetchRecall(ctx, c, st)
	if !timer.Stop() {
		<-done
	}
	var pgErr *pgconn.PgError
	if fired.Load() && errors.As(err, &pgErr) && pgErr.Code == sqlstateQueryCanceled {
		return nil, true, nil
	}
	return recs, false, err
}

func splitExpansion(recs []Record) (recall.Expansion, error) {
	var exp recall.Expansion
	for _, r := range recs {
		res, err := retrievalFromRecord(r)
		if err != nil {
			return recall.Expansion{}, err
		}
		score, ok := recallField(r, "score").(float64)
		if !ok {
			return recall.Expansion{}, fmt.Errorf("store/pg: link expansion score is %T", recallField(r, "score"))
		}
		row := recall.ExpansionRow{Result: res, Score: score}
		switch recallField(r, "source") {
		case "entity":
			exp.Entity = append(exp.Entity, row)
		case "semantic":
			exp.Semantic = append(exp.Semantic, row)
		case "causal":
			exp.Causal = append(exp.Causal, row)
		}
	}
	return exp, nil
}
