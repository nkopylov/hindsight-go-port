package pg

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

const termDFSQL = `
WITH toks AS (
    SELECT ord, tok
    FROM unnest($1::text[]) WITH ORDINALITY AS u(tok, ord)
),
lex AS (
    SELECT t.ord, l.lexeme
    FROM toks t
    LEFT JOIN LATERAL unnest(tsvector_to_array(to_tsvector($4::regconfig, t.tok))) AS l(lexeme) ON true
),
stats AS (
    SELECT unnest(most_common_elems::text::text[]) AS lexeme,
           unnest((most_common_elem_freqs)[1:array_length(most_common_elems::text::text[], 1)]) AS freq
    FROM pg_stats
    WHERE schemaname = $2 AND tablename = $3 AND attname = 'search_vector'
)
SELECT lex.ord AS ord,
       bool_or(lex.lexeme IS NOT NULL) AS has_lexeme,
       COALESCE(MAX(s.freq), 0)::float8 AS df
FROM lex
LEFT JOIN stats s ON s.lexeme = lex.lexeme
GROUP BY lex.ord
ORDER BY lex.ord
`

// BM25Tokens are the query's keyword tokens, none when text search is off.
func BM25Tokens(query string, textSearch bool) []string {
	if !textSearch {
		return nil
	}
	return pyre.TokenizeQuery(query)
}

// NeedsTermSelection reports whether tokens are cut down by document frequency before they reach
// the tsquery: more tokens than maxTerms with selection on.
func NeedsTermSelection(tokens []string, maxTerms int, selective bool) bool {
	return maxTerms > 0 && len(tokens) > maxTerms && selective
}

// TermDFSQL reads, per token, whether it yields a lexeme in language and the highest document
// frequency ANALYZE recorded for its lexemes in schema.table.search_vector.
func (s *Store) TermDFSQL(ctx context.Context, tokens []string, table, language string) Statement {
	return Statement{SQL: termDFSQL, Args: []any{tokens, s.Names.Schema(ctx), table, language}}
}

// TermDF is one row of TermDFSQL; Ord is 1-based into the tokens.
type TermDF struct {
	Ord       int
	HasLexeme bool
	DF        float64
}

func termDFRows(recs []Record) []TermDF {
	out := make([]TermDF, len(recs))
	for i, r := range recs {
		ord, _ := recallField(r, "ord").(int64)
		has, _ := recallField(r, "has_lexeme").(bool)
		df, _ := recallField(r, "df").(float64)
		out[i] = TermDF{Ord: int(ord), HasLexeme: has, DF: df}
	}
	return out
}

// SelectSelectiveTokens keeps the maxTerms lexeme-bearing tokens with the lowest document
// frequency (ties by position), in query order. It falls back to the first maxTerms tokens when
// rows is empty or has no lexeme-bearing token.
func SelectSelectiveTokens(tokens []string, rows []TermDF, maxTerms int) []string {
	if maxTerms <= 0 || len(tokens) <= maxTerms {
		return tokens
	}
	var scored []TermDF
	for _, r := range rows {
		if r.HasLexeme {
			scored = append(scored, r)
		}
	}
	if len(scored) == 0 {
		return tokens[:maxTerms]
	}
	slices.SortStableFunc(scored, func(a, b TermDF) int {
		return cmp.Or(cmp.Compare(a.DF, b.DF), cmp.Compare(a.Ord, b.Ord))
	})
	scored = scored[:min(maxTerms, len(scored))]
	ords := make([]int, len(scored))
	for i, r := range scored {
		ords[i] = r.Ord
	}
	slices.Sort(ords)
	out := make([]string, len(ords))
	for i, o := range ords {
		out[i] = tokens[o-1]
	}
	return out
}

// BM25QueryText is the native tsquery text: the first maxTerms tokens (all when maxTerms <= 0)
// OR-ed together.
func BM25QueryText(tokens []string, maxTerms int) string {
	if maxTerms > 0 && len(tokens) > maxTerms {
		tokens = tokens[:maxTerms]
	}
	return strings.Join(tokens, " | ")
}
