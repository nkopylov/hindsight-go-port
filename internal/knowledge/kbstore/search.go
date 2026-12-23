package kbstore

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/idfsql"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

const (
	rescorePool       = 50
	candidatePoolCap  = 300
	expandDocuments   = 3
	expandPassagesCap = 3000
)

type armScore struct {
	arm   string
	score float64
}

type candidate struct {
	passage    kb.Passage
	document   kb.Document
	similarity float64
	keyword    float64
	found      []armScore
	roles      map[string][]float64
}

func aliased(alias, columns string) string {
	cols := strings.Split(columns, ", ")
	for i, c := range cols {
		cols[i] = alias + "." + c
	}
	return strings.Join(cols, ", ")
}

// searchSQL is the one statement that finds the candidates and scores their vectors: one row per
// candidate, a single row of NULLs for a knowledge bank without any, none for another bank.
func (s *Store) searchSQL(ctx context.Context, bankID string, q kb.Search, vector string, dimension int) (string, []any, error) {
	args := []any{vector, bankID}
	where := ""
	if len(q.Filters.DocumentIDs) > 0 {
		args = append(args, q.Filters.DocumentIDs)
		where += fmt.Sprintf(" AND x.document_id = ANY($%d::text[])", len(args))
	}
	if len(q.Filters.MediaTypes) > 0 {
		args = append(args, q.Filters.MediaTypes)
		where += fmt.Sprintf(" AND d.media_type = ANY($%d::text[])", len(args))
	}
	plain, err := tags.WhereClause(q.Filters.Tags, len(args)+1, "d.", cmp.Or(q.Filters.TagsMatch, tags.Any))
	if err != nil {
		return "", nil, err
	}
	groups, err := tags.GroupsWhereClause(q.Filters.TagGroups, plain.Next, "d.")
	if err != nil {
		return "", nil, err
	}
	for _, c := range []tags.Clause{plain, groups} {
		if c.SQL != "" {
			args = append(args, c.Params...)
			where += " " + c.SQL
		}
	}
	args = append(args, max(100, min(q.TopK*10, candidatePoolCap), q.TopK))
	limit := fmt.Sprintf("$%d", len(args))
	docs, passages, vectors := s.table(ctx, "kb_documents"), s.table(ctx, "kb_passages"), s.table(ctx, "kb_passage_vectors")
	// Joined only for a filter on it: with the join the planner misjudges the rows and sorts the
	// bank's vectors instead of walking its index.
	joinDocs := ""
	if len(q.Filters.MediaTypes) > 0 || plain.SQL != "" || groups.SQL != "" {
		joinDocs = "JOIN " + docs + " d ON d.bank_id = x.bank_id AND d.document_id = x.document_id"
	}
	ctes := []string{"bank AS (SELECT 1 AS found FROM " + s.table(ctx, "banks") + " WHERE bank_id = $2 AND kind = 'knowledge')"}
	keywords := q.QueryText != nil && *q.QueryText != "" && q.KeywordWeight > 0
	if keywords {
		args = append(args, *q.QueryText)
		ctes = append(ctes, idfsql.TermCTEs(passages, "$2", fmt.Sprintf("$%d", len(args)),
			"SELECT coalesce(sum(passage_count), 0)::float8 FROM "+docs+" WHERE bank_id = $2")...)
	}
	nearest := func(table, arm, roles string) string {
		d := distance(dimension, "$1", "x")
		return `(SELECT x.document_id, x.idx, '` + arm + `' AS arm, 1 - ` + d + ` AS arm_score
                FROM ` + table + ` x
                ` + joinDocs + `
                WHERE x.bank_id = $2` + where + roles + `
                ORDER BY ` + d + ` LIMIT ` + limit + `)`
	}
	arms := []string{nearest(passages, "vector", ""), nearest(vectors, "extra_vectors", " AND x."+candidateRoles)}
	keyword, terms := "0::float8", "NULL::text[] AS term_words, NULL::float8[] AS term_idfs"
	if keywords {
		arms = append(arms, `(SELECT x.document_id, x.idx, 'keyword' AS arm,
                       ts_rank_cd(x.search_vector, (SELECT q FROM tq)) AS arm_score FROM `+passages+` x
                `+joinDocs+`
                WHERE x.bank_id = $2`+where+` AND x.search_vector @@ (SELECT q FROM tq)
                ORDER BY ts_rank_cd(x.search_vector, (SELECT q FROM tq)) DESC LIMIT `+limit+`)`)
		keyword = "(SELECT coalesce(sum(t.idf), 0) FROM terms t " +
			"WHERE p.search_vector @@ to_tsquery('simple', quote_literal(t.w)))"
		terms = "(SELECT array_agg(w ORDER BY w) FROM terms) AS term_words, (SELECT array_agg(idf ORDER BY w) FROM terms) AS term_idfs"
	}
	ctes = append(ctes,
		"found_arms AS ("+strings.Join(arms, " UNION ALL ")+")",
		fmt.Sprintf("top_docs AS (SELECT document_id FROM found_arms WHERE arm <> 'keyword' GROUP BY document_id"+
			" ORDER BY max(arm_score) DESC LIMIT %d)", expandDocuments),
		fmt.Sprintf(`arms AS (SELECT * FROM found_arms UNION ALL (
                SELECT x.document_id, x.idx, 'document' AS arm, NULL::float8 AS arm_score FROM %s x
                WHERE x.bank_id = $2 AND x.modality = 'text' AND x.document_id IN (SELECT document_id FROM top_docs)
                ORDER BY x.document_id, x.idx LIMIT %d))`, passages, expandPassagesCap),
		"c AS (SELECT document_id, idx, array_agg(arm || ':' || coalesce(arm_score, 0)::text) AS found"+
			" FROM arms GROUP BY document_id, idx)",
		`scored AS (
            SELECT `+aliased("d", docColumns)+`, `+aliased("p", passageColumns)+`,
                   1 - `+distance(dimension, "$1", "p")+` AS score, `+keyword+` AS keyword, c.found,
                   (SELECT array_agg(v.role || ':' || (1 - `+distance(dimension, "$1", "v")+`)::text)
                    FROM `+vectors+` v
                    WHERE v.bank_id = p.bank_id AND v.document_id = p.document_id AND v.idx = p.idx
                      AND v.`+candidateRoles+`) AS extra
            FROM c
            JOIN `+passages+` p ON p.bank_id = $2 AND p.document_id = c.document_id AND p.idx = c.idx
            JOIN `+docs+` d ON d.bank_id = p.bank_id AND d.document_id = p.document_id)`)
	return "WITH " + strings.Join(ctes, ", ") + " SELECT " + terms + ", s.* FROM bank LEFT JOIN scored s ON true", args, nil
}

func splitScore(item string) (armScore, error) {
	name, value, _ := strings.Cut(item, ":")
	v, err := strconv.ParseFloat(value, 64)
	return armScore{name, v}, err
}

func candidates(ctx context.Context, c *tx.Conn, sql string, args []any) (found []*candidate, terms []kb.KeywordTerm, err error) {
	rows, err := c.Query(ctx, sql, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var r candidate
	var arms, extra []string
	dest := append([]any{nil, nil}, docDest(&r.document)...)
	dest = append(append(dest, passageDest(&r.passage)...), &r.similarity, &r.keyword, &arms, &extra)
	bank := false
	for rows.Next() {
		if !bank {
			bank = true
			var words []string
			var idfs []float64
			dest := make([]any, len(rows.FieldDescriptions()))
			dest[0], dest[1] = &words, &idfs
			if err := rows.Scan(dest...); err != nil {
				return nil, nil, err
			}
			for i, w := range words {
				terms = append(terms, kb.KeywordTerm{Term: w, IDF: idfs[i]})
			}
		}
		if rows.RawValues()[2] == nil {
			continue
		}
		r = candidate{}
		if err := rows.Scan(dest...); err != nil {
			return nil, nil, err
		}
		normalizeDoc(&r.document)
		r.found = make([]armScore, 0, len(arms))
		for _, a := range arms {
			s, err := splitScore(a)
			if err != nil {
				return nil, nil, err
			}
			r.found = append(r.found, s)
		}
		r.roles = make(map[string][]float64, len(extra))
		for _, e := range extra {
			s, err := splitScore(e)
			if err != nil {
				return nil, nil, err
			}
			r.roles[s.arm] = append(r.roles[s.arm], s.score)
		}
		row := r
		found = append(found, &row)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if !bank {
		return nil, nil, kb.ErrNotKnowledgeBank
	}
	// The statement returns rows in its plan's order; every later sort is stable, so ties go to the
	// earlier passage.
	slices.SortFunc(found, func(a, b *candidate) int {
		return cmp.Or(cmp.Compare(a.document.ID, b.document.ID), cmp.Compare(a.passage.Index, b.passage.Index))
	})
	return found, terms, nil
}

func traceArms(t *kb.SearchTrace, found []*candidate) {
	if t.Arms == nil {
		t.Arms = map[string][]kb.ArmHit{}
	}
	for _, r := range found {
		for _, a := range r.found {
			t.Arms[a.arm] = append(t.Arms[a.arm], kb.ArmHit{DocumentID: r.document.ID, Index: r.passage.Index, Score: a.score})
		}
	}
	for _, hits := range t.Arms {
		slices.SortStableFunc(hits, func(a, b kb.ArmHit) int { return cmp.Compare(b.Score, a.Score) })
	}
}

// rescoreSentences adds the best sentence vector of each page in top to its roles.
func (s *Store) rescoreSentences(ctx context.Context, c *tx.Conn, bankID, vector string, dimension int, found []*candidate, top []int) error {
	ids, idx := make([]string, len(top)), make([]int32, len(top))
	at := make(map[kb.PassageRef]int, len(top))
	for i, t := range top {
		ids[i], idx[i] = found[t].document.ID, int32(found[t].passage.Index)
		at[kb.PassageRef{DocumentID: ids[i], Index: found[t].passage.Index}] = t
	}
	rows, err := c.Query(ctx, `
        SELECT v.document_id, v.idx, max(1 - `+distance(dimension, "$1", "v")+`) AS best
        FROM `+s.table(ctx, "kb_passage_vectors")+` v
        JOIN unnest($3::text[], $4::int[]) AS c(document_id, idx)
          ON v.document_id = c.document_id AND v.idx = c.idx
        WHERE v.bank_id = $2 AND v.role IN ('sentence')
        GROUP BY v.document_id, v.idx`, vector, bankID, ids, idx)
	if err != nil {
		return err
	}
	var ref kb.PassageRef
	var best float64
	_, err = pgx.ForEachRow(rows, []any{&ref.DocumentID, &ref.Index, &best}, func() error {
		found[at[ref]].roles["sentence"] = []float64{best}
		return nil
	})
	return err
}

// Search returns the best passages, each scored from all its vectors with keyword matches fused
// in, and the passages within q.Around of each text hit.
func (s *Store) Search(ctx context.Context, bankID string, q kb.Search) (kb.SearchResult, error) {
	out := kb.SearchResult{Hits: []kb.SearchHit{}, Nearby: map[kb.PassageRef]kb.Passage{}}
	dimension, vector := s.dim(), pyfmt.ReprFloatList(q.Vector)
	sql, args, err := s.searchSQL(ctx, bankID, q, vector, dimension)
	if err != nil {
		return out, err
	}
	mark := clock.MonoNow()
	timed := func(phase string) {
		seconds := clock.Since(mark).Seconds()
		kb.Record(ctx, phase, seconds)
		if q.Trace != nil {
			if q.Trace.Seconds == nil {
				q.Trace.Seconds = map[string]float64{}
			}
			q.Trace.Seconds[phase] += seconds
		}
		mark = clock.MonoNow()
	}
	err = s.with(ctx, func(c *pool.Conn) error {
		mark = clock.MonoNow()
		found, terms, err := candidates(ctx, c.Conn, sql, args)
		timed("store.candidates_sql")
		if err != nil {
			return err
		}
		if q.Trace != nil {
			q.Trace.KeywordTerms, q.Trace.Candidates, q.Trace.KeywordWeight = terms, len(found), q.KeywordWeight
			traceArms(q.Trace, found)
		}
		if len(found) == 0 {
			return nil
		}
		n := len(found)
		first, order := make([]float64, n), make([]int, n)
		for i, r := range found {
			first[i], order[i] = PageScore(r.similarity, r.roles, q.TextWeight), i
		}
		slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(first[b], first[a]) })
		top := slices.DeleteFunc(order[:min(n, max(q.TopK, rescorePool))], func(i int) bool { return found[i].passage.Page == nil })
		if len(top) > 0 {
			timed("store.score")
			err := s.rescoreSentences(ctx, c.Conn, bankID, vector, dimension, found, top)
			timed("store.sentences_sql")
			if err != nil {
				return err
			}
			for _, i := range top {
				first[i] = PageScore(found[i].similarity, found[i].roles, q.TextWeight)
			}
		}
		most := q.TopK
		if q.Trace != nil {
			most = n
		}
		hits := scoreHits(found, first, q.KeywordWeight, most)
		if q.Trace != nil {
			q.Trace.Scored = hits
		}
		k := min(len(hits), q.TopK)
		out.Hits = hits[:k:k]
		var spans []kb.PassageRange
		for _, h := range out.Hits {
			if h.Passage.Modality == kb.Text {
				spans = append(spans, kb.PassageRange{DocumentID: h.Document.ID, First: max(0, h.Passage.Index-q.Around), Last: h.Passage.Index + q.Around})
			}
		}
		timed("store.score")
		if q.Around <= 0 || len(spans) == 0 {
			return nil
		}
		err = s.fetchRanges(ctx, c.Conn, bankID, mergedRanges(spans), func(r kb.PassageRange, p kb.Passage) {
			out.Nearby[kb.PassageRef{DocumentID: r.DocumentID, Index: p.Index}] = p
		})
		timed("store.context_sql")
		return err
	})
	return out, err
}

// scoreHits is the most best hits.
func scoreHits(found []*candidate, first []float64, keywordWeight float64, most int) []kb.SearchHit {
	n := len(found)
	ids, keyword, hasText := make([]string, n), make([]float64, n), make([]bool, n)
	for i, r := range found {
		ids[i], keyword[i] = r.document.ID, r.keyword
		hasText[i] = r.passage.Text != nil && pyfmt.Strip(*r.passage.Text) != ""
	}
	dense := WithDocumentPrior(ids, first)
	scores := FuseKeyword(dense, keyword, keywordWeight, hasText)
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(scores[b], scores[a]) })
	hits := make([]kb.SearchHit, max(0, min(n, most)))
	for at, i := range order[:len(hits)] {
		r := found[i]
		foundBy := map[string]bool{}
		for _, a := range r.found {
			foundBy[a.arm] = true
		}
		roles := make(map[string]float64, len(r.roles))
		for role, v := range r.roles {
			roles[role] = maxOf(v[0], v[1:]...)
		}
		hits[at] = kb.SearchHit{Passage: r.passage, Document: r.document, Score: scores[i], Explain: &kb.ScoreExplain{
			FoundBy: slices.Sorted(maps.Keys(foundBy)), Similarity: r.similarity, Roles: roles,
			PassageScore: first[i], WithDocument: dense[i], Keyword: r.keyword,
		}}
	}
	return hits
}
