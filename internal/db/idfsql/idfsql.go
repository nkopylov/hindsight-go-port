// Package idfsql renders the CTEs that weight a query's plain words by their BM25 IDF in one bank
// (idf_term_ctes), shared by the session turns and the knowledge passages.
package idfsql

import "fmt"

const (
	dfCap    = 50_000
	idfShare = "0.5"
	idfFloor = "2.0"
)

// TermCTEs are n, df, idf, terms (the words rare enough to take part, with their IDF) and tq (them
// as one OR tsquery, NULL when none is). table has bank_id and a 'simple' search_vector; nSQL
// counts the bank's rows.
func TermCTEs(table, bankParam, queryParam, nSQL string) []string {
	return []string{
		"n AS (SELECT (" + nSQL + ") AS n)",
		fmt.Sprintf(`df AS (
            SELECT w.w, df.df
            FROM (SELECT DISTINCT unnest(tsvector_to_array(to_tsvector('simple', %s)))) AS w(w),
              LATERAL (SELECT count(*)::float8 AS df FROM (
                       SELECT 1 FROM %s x
                       WHERE x.bank_id = %s AND x.search_vector @@ to_tsquery('simple', quote_literal(w.w))
                       LIMIT %d) m) df
            WHERE df.df > 0)`, queryParam, table, bankParam, dfCap),
		"idf AS (SELECT df.w, ln(1 + greatest(n.n - df.df, 0) / (df.df + 0.5) + 0.5 / (df.df + 0.5)) AS idf FROM df, n)",
		"terms AS (SELECT w, idf FROM idf WHERE idf >= least(" + idfShare + " * (SELECT max(idf) FROM idf), " + idfFloor + "))",
		"tq AS (SELECT to_tsquery('simple', string_agg(quote_literal(w), ' | ')) AS q FROM terms)",
	}
}
