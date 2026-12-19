package pages

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	pgstore "github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// MinScores are the score floors of page search; Reranker and Final are refused.
type MinScores struct{ Semantic, Keyword, Reranker, Final *float64 }

// Scores are a hit's PageSearchScores: Final ranks; Semantic and Keyword are the raw scores of
// the arms that surfaced it.
type Scores struct {
	Final             float64
	Semantic, Keyword *float64
}

// Dump is the scores as PageSearchScores.model_dump() gives them.
func (s Scores) Dump() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("final", s.Final)
	m.Set("semantic", optFloat(s.Semantic))
	m.Set("keyword", optFloat(s.Keyword))
	return m
}

func optFloat(f *float64) any {
	if f == nil {
		return nil
	}
	return *f
}

// Hit is one search result.
type Hit struct {
	ID            string
	Name          string
	MentalModelID *string
	SourceQuery   *string
	Snippet       string
	Scores        Scores
	UpdatedAt     *time.Time
}

// CheckMinScores refuses the floors page search cannot apply.
func CheckMinScores(ms *MinScores) error {
	if ms != nil && (ms.Reranker != nil || ms.Final != nil) {
		return &engine.ErrValidation{Status: 400, Reason: "Page search supports only min_scores.semantic and " +
			"min_scores.keyword: it runs no reranker, and its score is a rank, not a relevance."}
	}
	return nil
}

// RankOptions are the ranking's inputs beside the query and its embedding.
type RankOptions struct {
	Limit      int64
	Filter     TagFilter
	PagesOnly  bool
	TextSearch bool
	ExcludeIDs []string
	MinScores  *MinScores
}

// Ranker is the ranking half of page search, for a caller that has already authorized the read
// and scoped the filter: BM25 over the whole page text fused with the page vector.
type Ranker struct {
	Names  fq.Names
	Store  *pgstore.Store
	Static *config.StaticConfig
}

func (r Ranker) table(ctx context.Context, name string) string { return r.Names.Table(ctx, name) }

func (r Ranker) filters(o RankOptions, offset int) (tags.Clause, error) {
	cl, err := o.Filter.Clause(offset)
	if err != nil || len(o.ExcludeIDs) == 0 {
		return cl, err
	}
	return tags.Clause{SQL: fmt.Sprintf("%s AND mm.id != ALL($%d::text[])", cl.SQL, cl.Next),
		Params: append(cl.Params, o.ExcludeIDs), Next: cl.Next + 1}, nil
}

func floorGate(col string, floor *float64) string {
	if floor == nil {
		return ""
	}
	return col + " >= " + pyfmt.FloatRepr(*floor)
}

// Rank ranks the bank's pages (PagesOnly) or mental models for query on c.
func (r Ranker) Rank(ctx context.Context, c *tx.Conn, bankID, query string, embedding []float64, o RankOptions) ([]Hit, error) {
	var semFloor, kwFloor *float64
	if o.MinScores != nil {
		semFloor, kwFloor = o.MinScores.Semantic, o.MinScores.Keyword
	}
	limit := o.Limit
	fetch := min(max(limit*4, 40), 200)
	var emb *string
	if len(embedding) > 0 {
		lit := pyfmt.ReprFloatList(embedding)
		emb = &lit
	}
	src, key, cols := r.table(ctx, "knowledge_pages")+" kp LEFT JOIN "+r.table(ctx, "mental_models")+
		" mm ON mm.id = kp.mental_model_id AND mm.bank_id = kp.bank_id", "kp.id", "kp.id, kp.name, kp.mental_model_id"
	scope := func(n int) string { return fmt.Sprintf("kp.bank_id = $%d AND kp.kind = 'page'", n) }
	hydrate := fmt.Sprintf("JOIN %s kp ON kp.id = f.page_id AND kp.bank_id = $2 "+
		"LEFT JOIN %s mm ON mm.id = kp.mental_model_id AND mm.bank_id = kp.bank_id",
		r.table(ctx, "knowledge_pages"), r.table(ctx, "mental_models"))
	if !o.PagesOnly {
		src, key, cols = r.table(ctx, "mental_models")+" mm", "mm.id", "mm.id, mm.name, mm.id AS mental_model_id"
		scope = func(n int) string { return fmt.Sprintf("mm.bank_id = $%d", n) }
		hydrate = fmt.Sprintf("JOIN %s mm ON mm.id = f.page_id AND mm.bank_id = $2", r.table(ctx, "mental_models"))
	}
	tokens := pgstore.BM25Tokens(query, o.TextSearch)
	withBM25 := len(tokens) > 0
	if !withBM25 && emb == nil {
		return []Hit{}, nil
	}
	const semScore = "(1 - (mm.embedding <=> $1::vector))"
	semGate, kwGate := floorGate("semantic", semFloor), floorGate("keyword", kwFloor)
	vecSrc, bmSrc := "vec", "bm"
	if semGate != "" {
		vecSrc = "(SELECT * FROM vec WHERE " + semGate + ") vec"
	}
	if kwGate != "" {
		bmSrc = "(SELECT * FROM bm WHERE " + kwGate + ") bm"
	}
	offset := 3
	if emb != nil && withBM25 {
		offset = 4
	}
	tc, err := r.filters(o, offset)
	if err != nil {
		return nil, err
	}
	var sql string
	var args []any
	switch {
	case emb != nil && !withBM25:
		sql = fmt.Sprintf(`
                    SELECT %s,
                           mm.content, mm.source_query, mm.last_refreshed_at AS updated_at,
                           %s / (%s + ROW_NUMBER() OVER (ORDER BY mm.embedding <=> $1::vector)) AS score,
                           %s AS semantic, NULL AS keyword
                    FROM %s
                    WHERE %s AND mm.embedding IS NOT NULL
                          %s
                    ORDER BY mm.embedding <=> $1::vector
                    LIMIT %d
                `, cols, rrfNorm, rrfK, semScore, src, scope(2), tc.SQL, limit)
		if semGate != "" {
			sql = fmt.Sprintf("SELECT * FROM (%s) r WHERE r.%s ORDER BY r.score DESC", sql, semGate)
		}
		args = append([]any{*emb, bankID}, tc.Params...)
	case emb != nil:
		text := r.Store.BM25Text(ctx, c, r.Static, tokens, "mental_models", "english")
		score, orderBy, match := bm25Arm("$3")
		sql = fmt.Sprintf(`
                        WITH vec AS (
                            SELECT %[11]s AS page_id,
                                   ROW_NUMBER() OVER (ORDER BY mm.embedding <=> $1::vector) AS rnk,
                                   %[14]s AS semantic
                            FROM %[1]s
                            WHERE %[12]s AND mm.embedding IS NOT NULL
                                  %[2]s
                            ORDER BY mm.embedding <=> $1::vector
                            LIMIT %[3]d
                        ),
                        bm AS (
                            SELECT %[11]s AS page_id,
                                   ROW_NUMBER() OVER (ORDER BY %[4]s) AS rnk,
                                   %[15]s AS keyword
                            FROM %[1]s
                            WHERE %[12]s
                                  %[5]s
                                  %[2]s
                            ORDER BY %[4]s
                            LIMIT %[3]d
                        ),
                        fused AS (
                            SELECT COALESCE(vec.page_id, bm.page_id) AS page_id,
                                   (%[6]s / 2) * (COALESCE(1.0 / (%[7]s + vec.rnk), 0)
                                                                + COALESCE(1.0 / (%[7]s + bm.rnk), 0)) AS score,
                                   vec.semantic, bm.keyword
                            FROM %[16]s FULL OUTER JOIN %[17]s ON vec.page_id = bm.page_id
                        )
                        SELECT %[13]s,
                               mm.content, mm.source_query, mm.last_refreshed_at AS updated_at, f.score,
                               f.semantic, f.keyword
                        FROM fused f
                        %[8]s
                        ORDER BY f.score DESC
                        LIMIT %[10]d
                    `, src, tc.SQL, fetch, orderBy, match, rrfNorm, rrfK, hydrate, "", limit, key, scope(2), cols,
			semScore, score, vecSrc, bmSrc)
		args = append([]any{*emb, bankID, text}, tc.Params...)
	default:
		text := r.Store.BM25Text(ctx, c, r.Static, tokens, "mental_models", "english")
		score, orderBy, match := bm25Arm("$2")
		sql = fmt.Sprintf(`
                        SELECT %s,
                               mm.content, mm.source_query, mm.last_refreshed_at AS updated_at,
                               %s / (%s + ROW_NUMBER() OVER (ORDER BY %s)) AS score,
                               NULL AS semantic, %s AS keyword
                        FROM %s
                        WHERE %s
                              %s
                              %s
                        ORDER BY %s
                        LIMIT %d
                    `, cols, rrfNorm, rrfK, orderBy, score, src, scope(1), match, tc.SQL, orderBy, limit)
		if kwGate != "" {
			sql = fmt.Sprintf("SELECT * FROM (%s) r WHERE r.%s ORDER BY r.score DESC", sql, kwGate)
		}
		args = append([]any{bankID, text}, tc.Params...)
	}
	q, err := c.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer q.Close()
	out := []Hit{}
	for q.Next() {
		var h Hit
		var content *string
		var score pgtype.Numeric
		var keyword *float32
		if err := q.Scan(&h.ID, &h.Name, &h.MentalModelID, &content, &h.SourceQuery, &h.UpdatedAt, &score,
			&h.Scores.Semantic, &keyword); err != nil {
			return nil, err
		}
		if keyword != nil {
			k := float64(*keyword)
			h.Scores.Keyword = &k
		}
		h.Snippet = Snippet(content)
		if h.Scores.Final, err = ScoreFloat(score); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, q.Err()
}

func bm25Arm(param string) (score, orderBy, match string) {
	score = "ts_rank_cd(mm.search_vector, to_tsquery('english', " + param + "))"
	return score, score + " DESC", "AND mm.search_vector @@ to_tsquery('english', " + param + ")"
}
