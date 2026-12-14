//go:build oracle

package pages

import (
	"encoding/json"
	"fmt"
	"math/big"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

var (
	tagVocab   = []string{"user:dan", "user:kate", "project:x", "type:note", "type:", "Тег", "a", "b"}
	matchVocab = []string{"any", "all", "any_strict", "all_strict", "exact"}
	nameVocab  = []any{nil, "", "a", "B", "b", "x y", "Ä", "é", "日本語", "a ", "🧠", "Straße"}
)

func sample(r *rand.Rand, pool []string, n int) []any {
	out := []any{}
	for _, i := range r.Perm(len(pool))[:n] {
		out = append(out, pool[i])
	}
	return out
}

func genTagGroup(r *rand.Rand, depth int) any {
	hi := 9
	if depth >= 2 {
		hi = 5
	}
	switch k := r.IntN(hi + 1); {
	case k <= 5:
		g := map[string]any{"tags": sample(r, tagVocab, r.IntN(4))}
		if r.Float64() < 0.7 {
			g["match"] = matchVocab[r.IntN(len(matchVocab))]
		}
		return g
	case k == 6 || k == 7:
		var fs []any
		for range 1 + r.IntN(3) {
			fs = append(fs, genTagGroup(r, depth+1))
		}
		return map[string]any{[]string{"and", "or"}[k-6]: fs}
	case k == 8:
		return map[string]any{"not": genTagGroup(r, depth+1)}
	}
	return map[string]any{"bogus": 1}
}

func toPy(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pyjson.Loads(b)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func strList(v any) []string {
	if v == nil {
		return nil
	}
	out := []string{}
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func genRows(r *rand.Rand) []map[string]any {
	n := r.IntN(9)
	ids := make([]any, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("n%d", i)
	}
	rows := make([]map[string]any, n)
	for i := range rows {
		parents := append(append([]any{nil, nil}, ids...), "ghost")
		var mmTags any
		if r.IntN(3) != 0 {
			mmTags = sample(r, tagVocab, r.IntN(4))
		}
		rows[i] = map[string]any{"id": ids[i], "kind": []string{"page", "page", "folder"}[r.IntN(3)],
			"parent_id": parents[r.IntN(len(parents))], "mm_tags": mmTags,
			"name": nameVocab[r.IntN(len(nameVocab))], "sort_order": []any{nil, 0, 1, 2, -1, 1 << 30}[r.IntN(6)]}
	}
	return rows
}

func toRows(rows []map[string]any) ([]*Row, map[*Row]int) {
	out := make([]*Row, len(rows))
	index := map[*Row]int{}
	for i, m := range rows {
		row := &Row{ID: m["id"].(string), Kind: m["kind"].(string), MMTags: strList(m["mm_tags"])}
		if p, ok := m["parent_id"].(string); ok {
			row.ParentID = &p
		}
		if s, ok := m["name"].(string); ok {
			row.Name = &s
		}
		if n, ok := m["sort_order"].(int); ok {
			v := int32(n)
			row.SortOrder = &v
		}
		out[i] = row
		index[row] = i
	}
	return out, index
}

func sortCase(t *testing.T, r *rand.Rand, rows []map[string]any) oracletest.Case {
	if rows == nil {
		rows = genRows(r)
	}
	return oracletest.Case{Fn: "pages.page_tree_sort", Args: map[string]any{"rows": rows}, Want: func() any {
		in, index := toRows(rows)
		keys := []any{}
		for _, row := range in {
			keys = append(keys, []any{row.SortOrder == nil, sortOrder(row), name(row)})
		}
		SortRows(in)
		sorted := []any{}
		for _, row := range in {
			sorted = append(sorted, rows[index[row]])
		}
		return map[string]any{"keys": keys, "sorted": sorted}
	}}
}

func treeSortKeyCase(t *testing.T, r *rand.Rand) oracletest.Case {
	rows := genRows(r)
	if len(rows) > 3 {
		rows = rows[:2+r.IntN(2)]
	}
	for _, row := range rows {
		row["sort_order"] = []any{nil, 0, 0, 1, -1}[r.IntN(5)]
		row["name"] = []any{nil, "", "a", "a", "B"}[r.IntN(5)]
	}
	return sortCase(t, r, rows)
}

func pruneCase(t *testing.T, r *rand.Rand) oracletest.Case {
	rows := genRows(r)
	filter := map[string]any{}
	if r.Float64() < 0.7 {
		filter["tags"] = []any{nil, sample(r, tagVocab, 2), sample(r, tagVocab, 1), []any{}}[r.IntN(4)]
	}
	if r.Float64() < 0.7 {
		filter["tags_match"] = matchVocab[r.IntN(len(matchVocab))]
	}
	if r.Float64() < 0.7 {
		if r.IntN(2) == 0 {
			filter["tag_groups"] = nil
		} else {
			gs := []any{}
			for range 1 + r.IntN(2) {
				gs = append(gs, genTagGroup(r, 0))
			}
			filter["tag_groups"] = gs
		}
	}
	args := map[string]any{"rows": rows, "tag_filter": filter}
	return oracletest.Case{Fn: "pages.prune_page_rows", Args: args, Want: func() any {
		f := TagFilter{Tags: strList(filter["tags"]), Match: tags.Any}
		if m, ok := filter["tags_match"].(string); ok {
			f.Match = tags.Match(m)
		}
		if g, ok := filter["tag_groups"]; ok && g != nil {
			groups, err := tags.ParseGroups(toPy(t, g))
			if err != nil {
				return oracletest.Raised{Class: "ValidationError"}
			}
			f.Groups = groups
		}
		in, index := toRows(rows)
		kept, err := PruneRows(in, f)
		if err != nil {
			return oracletest.Raised{Class: fmt.Sprintf("go:%T", err)}
		}
		out := []any{}
		for _, row := range kept {
			out = append(out, rows[index[row]])
		}
		return out
	}}
}

var snippetPieces = []string{"a", "é", "日本", "🧠", " ", "\n", "\t", " ", "\x1c", " ", "　", "word ", "# H\n", "\r\n"}

func snippetCase(t *testing.T, r *rand.Rand) oracletest.Case {
	var content any
	switch r.IntN(6) {
	case 0:
		content = nil
	case 1:
		content = strings.Repeat(" ", r.IntN(3))
	default:
		var b strings.Builder
		n := []int{r.IntN(20), 270 + r.IntN(20), r.IntN(600)}[r.IntN(3)]
		for range n {
			b.WriteString(snippetPieces[r.IntN(len(snippetPieces))])
		}
		content = b.String()
	}
	return oracletest.Case{Fn: "pages.page_snippet", Args: map[string]any{"content": content}, Want: func() any {
		var p *string
		if s, ok := content.(string); ok {
			p = &s
		}
		return Snippet(p)
	}}
}

// rrfText is a fused or one-arm RRF score as Postgres numeric arithmetic prints it, at scale digits.
func rrfText(r *rand.Rand) string {
	k := big.NewRat(60, 1)
	term := func(rank int64) *big.Rat {
		return new(big.Rat).Inv(new(big.Rat).Add(k, big.NewRat(rank, 1)))
	}
	v := new(big.Rat)
	switch r.IntN(3) {
	case 0:
		v.Mul(big.NewRat(61, 1), term(1+r.Int64N(200)))
	default:
		sum := new(big.Rat)
		if r.IntN(4) != 0 {
			sum.Add(sum, term(1+r.Int64N(200)))
		}
		if r.IntN(4) != 0 {
			sum.Add(sum, term(1+r.Int64N(200)))
		}
		v.Mul(big.NewRat(61, 2), sum)
	}
	return v.FloatString(16 + r.IntN(10))
}

func rrfCase(t *testing.T, r *rand.Rand) oracletest.Case {
	var text any
	switch r.IntN(8) {
	case 0:
		text = nil
	case 1:
		text = fmt.Sprintf("%d.%0*d", r.IntN(3), 1+r.IntN(40), r.Int64N(1<<62))
	default:
		text = rrfText(r)
	}
	return oracletest.Case{Fn: "pages.score_float", Args: map[string]any{"score": text}, Want: func() any {
		var n pgtype.Numeric
		if s, ok := text.(string); ok {
			if err := n.Scan(s); err != nil {
				t.Fatal(err)
			}
		}
		f, err := ScoreFloat(n)
		if err != nil {
			t.Fatal(err)
		}
		return oracletest.Bits(f)
	}}
}

func TestOracle(t *testing.T) {
	r := oracletest.Rand(t)
	n := oracletest.N()
	pool := oracletest.Pool(t, oracle.Options{Procs: 2})
	for _, tc := range []struct {
		name string
		gen  func(*testing.T, *rand.Rand) oracletest.Case
	}{
		{"RRF", rrfCase},
		{"Snippet", snippetCase},
		{"Sort", func(t *testing.T, r *rand.Rand) oracletest.Case { return sortCase(t, r, nil) }},
		{"TreeSortKey", treeSortKeyCase},
		{"PruneRows", pruneCase},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cases := make([]oracletest.Case, n)
			for i := range cases {
				cases[i] = tc.gen(t, r)
			}
			oracletest.Run(t, pool, cases)
		})
	}
}
