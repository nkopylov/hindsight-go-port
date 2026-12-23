package sqlequiv

import "testing"

const (
	arm = "(SELECT * FROM (SELECT id, tags, 1 - distance AS similarity, NULL::float AS bm25_score, 'semantic' AS source" +
		" FROM (SELECT id, tags, embedding <=> $1::vector AS distance FROM t WHERE bank_id = $2 ORDER BY distance LIMIT 5) AS nearest)" +
		" AS semantic_world WHERE similarity >= 0.3 ORDER BY similarity DESC)"
	armPython = "(SELECT * FROM (SELECT id, tags, 1 - (embedding <=> $1::vector) AS similarity, NULL::float AS bm25_score, 'semantic' AS source" +
		" FROM t WHERE bank_id = $2 ORDER BY embedding <=> $1::vector LIMIT 5)" +
		" AS semantic_world WHERE similarity >= 0.3 ORDER BY similarity DESC)"
	links = "SELECT s.unit_id AS from_id, n.id::text AS to_id, 1 - n.distance AS similarity FROM seeds s CROSS JOIN LATERAL ( SELECT mu.id," +
		" mu.embedding <=> s.emb AS distance FROM t mu WHERE mu.bank_id = $1 ORDER BY distance LIMIT $3 ) n"
	linksPython = "SELECT s.unit_id AS from_id, n.id::text AS to_id, n.similarity FROM seeds s CROSS JOIN LATERAL ( SELECT mu.id," +
		" 1 - (mu.embedding <=> s.emb) AS similarity FROM t mu WHERE mu.bank_id = $1 ORDER BY mu.embedding <=> s.emb LIMIT $3 ) n"
)

func TestTwoDistances(t *testing.T) {
	for in, want := range map[string]string{
		arm:                       armPython,
		arm + " UNION ALL " + arm: armPython + " UNION ALL " + armPython,
		links:                     linksPython,
		armPython:                 armPython,
		linksPython:               linksPython,
	} {
		if got := TwoDistances(in); got != want {
			t.Errorf("TwoDistances(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestTwoDistancesKeepsOtherDifferences(t *testing.T) {
	for _, in := range []string{
		"SELECT id, 1 - distance AS similarity FROM (SELECT id, tags, embedding <=> $1::vector AS distance FROM t ORDER BY distance LIMIT 5) AS nearest)",
		"SELECT id, 1 - distance AS similarity FROM (SELECT id, embedding <=> $2::vector AS distance FROM t ORDER BY distance LIMIT 5) AS nearest)",
		"SELECT id, 1 - distance AS similarity FROM (SELECT id, embedding <-> $1::vector AS distance FROM t ORDER BY distance LIMIT 5) AS nearest)",
		"SELECT id, 1 - distance AS similarity FROM (SELECT id, embedding <=> $1::vector AS distance FROM t ORDER BY distance DESC LIMIT 5) AS nearest)",
		"SELECT id, 1 - distance AS similarity FROM (SELECT id, embedding <=> $1::vector AS distance FROM t WHERE distance < 1 ORDER BY distance LIMIT 5) AS nearest)",
		"SELECT id, 1 - distance AS similarity FROM (SELECT id, embedding <=> $1::vector AS distance FROM t ORDER BY distance) AS nearest)",
	} {
		if got := TwoDistances(in); got != in {
			t.Errorf("TwoDistances(%q) = %q, want it unchanged", in, got)
		}
	}
}
