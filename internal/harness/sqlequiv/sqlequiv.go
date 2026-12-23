// Package sqlequiv writes the statements the port sends in another form than Hindsight (DV-62) in
// Hindsight's words, for the comparisons of their SQL.
package sqlequiv

import (
	"regexp"
	"slices"
	"strings"
)

var (
	nearest = regexp.MustCompile(`(?s)SELECT ([a-z_,\s]+),(\s*)1 - distance AS similarity((?:,\s*NULL::float AS bm25_score,\s*'semantic' AS source)?)` +
		`\s+FROM \(\s*SELECT ([a-z_,\s]+),\s*embedding <=> \$1::vector AS distance(\s+FROM .*?\sORDER BY )distance(\s+LIMIT (?:\d+|\$\d+))` +
		`\s*\)\s*(?:AS nearest|nearest|by_distance)(\s*\))`)
	lateral = regexp.MustCompile(`(?s)(\bn\.id::text\s+AS to_id,\s*)1 - n\.distance\s+AS similarity(\s+FROM seeds s\s+CROSS JOIN LATERAL \(\s*SELECT mu\.id,\s*)` +
		`mu\.embedding <=> s\.emb AS distance(\s+FROM .*?\sORDER BY )distance(\s+LIMIT \$3\s*\) n\b)`)
)

// TwoDistances is a vector search that computes each distance once in an inner query as Hindsight
// writes it: the distance in the similarity and again in ORDER BY. Any other statement is unchanged.
func TwoDistances(sql string) string {
	if !strings.Contains(sql, "distance") {
		return sql
	}
	sql = nearest.ReplaceAllStringFunc(sql, func(s string) string {
		m := nearest.FindStringSubmatch(s)
		if !slices.Equal(strings.Fields(m[1]), strings.Fields(m[4])) || strings.Contains(m[5], "distance") {
			return s
		}
		return "SELECT " + m[1] + "," + m[2] + "1 - (embedding <=> $1::vector) AS similarity" + m[3] + m[5] + "embedding <=> $1::vector" + m[6] + m[7]
	})
	return lateral.ReplaceAllString(sql, "${1}n.similarity${2}1 - (mu.embedding <=> s.emb) AS similarity${3}mu.embedding <=> s.emb${4}")
}
