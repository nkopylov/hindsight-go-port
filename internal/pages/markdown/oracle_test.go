//go:build oracle

package markdown

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

var pieces = []string{"a", "Page", "Привет", "Grüße", "ß", "日本", "type:", "type: x ", "type:runbook", "type:page",
	" ", "  ", "\t", "\n", "\r\n", "\r", " ", " ", "\x1c", " ", "\"", "\\", "'", "-", "- x", "#", "##",
	"true", "2026-01-01", "{", "}", "|", "*", "_", "`", "—", "\x00", "💡", "id-1", "12345678-1234-5678-1234-567812345678"}

func genText(r *rand.Rand, max int) string {
	var b strings.Builder
	for range r.IntN(max + 1) {
		b.WriteString(pieces[r.IntN(len(pieces))])
	}
	return b.String()
}

func genStrPtr(r *rand.Rand, max int) *string {
	switch r.IntN(5) {
	case 0:
		return nil
	case 1:
		s := ""
		return &s
	}
	s := genText(r, max)
	return &s
}

func genTags(r *rand.Rand) []string {
	if r.IntN(4) == 0 {
		return nil
	}
	out := []string{}
	for range r.IntN(6) {
		if r.IntN(3) == 0 {
			out = append(out, "type:"+genText(r, 2))
		} else {
			out = append(out, genText(r, 3))
		}
	}
	return out
}

var dates = []string{"2026-03-07T12:00:00+00:00", "2026-03-07T12:00:00.123456+01:00", "2025-12-31T23:59:59Z", "", " "}

func genDate(r *rand.Rand) *string {
	switch r.IntN(3) {
	case 0:
		return nil
	case 1:
		s := dates[r.IntN(len(dates))]
		return &s
	}
	return genStrPtr(r, 3)
}

func genMM(r *rand.Rand) MentalModel {
	mm := MentalModel{ID: genStrPtr(r, 2), Name: genStrPtr(r, 4), SourceQuery: genStrPtr(r, 6), Tags: genTags(r),
		Content: genStrPtr(r, 12), LastRefreshedAt: genDate(r), CreatedAt: genDate(r)}
	if r.IntN(4) == 0 {
		c := genText(r, 3) + "\n\n# H\n\nbody " + genText(r, 6) + "\n  "
		mm.Content = &c
	}
	return mm
}

func deref(v *string) any {
	if v == nil {
		return nil
	}
	return *v
}

func mmArg(mm MentalModel, r *rand.Rand) map[string]any {
	m := map[string]any{}
	if mm.ID != nil || r.IntN(2) == 0 {
		m["id"] = deref(mm.ID)
	}
	for _, kv := range []struct {
		k string
		v *string
	}{{"name", mm.Name}, {"source_query", mm.SourceQuery}, {"content", mm.Content},
		{"last_refreshed_at", mm.LastRefreshedAt}, {"created_at", mm.CreatedAt}} {
		if kv.v != nil || r.IntN(2) == 0 {
			m[kv.k] = deref(kv.v)
		}
	}
	if mm.Tags != nil {
		m["tags"] = mm.Tags
	} else if r.IntN(2) == 0 {
		m["tags"] = nil
	}
	return m
}

type orderedArgs struct {
	keys []string
	vals map[string]any
}

func (o orderedArgs) MarshalJSON() ([]byte, error) {
	b := []byte{'{'}
	for i, k := range o.keys {
		if i > 0 {
			b = append(b, ',')
		}
		kb, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		vb, err := json.Marshal(o.vals[k])
		if err != nil {
			return nil, err
		}
		b = append(append(append(b, kb...), ':'), vb...)
	}
	return append(b, '}'), nil
}

func orderedArg(fm []Field, vals map[string]any) orderedArgs {
	keys := make([]string, len(fm))
	for i, f := range fm {
		keys[i] = f.Key
	}
	return orderedArgs{keys, vals}
}

func genScalar(r *rand.Rand) any {
	switch r.IntN(9) {
	case 0:
		return nil
	case 1:
		return []string{}
	case 2:
		l := make([]string, 1+r.IntN(3))
		for i := range l {
			l[i] = genText(r, 3)
		}
		return l
	case 3:
		return int64(r.IntN(2001) - 1000)
	case 4:
		return r.IntN(2) == 0
	case 5:
		return []float64{0.5, -1.0, 1e22, 3.14, 1e-7}[r.IntN(5)]
	case 6:
		offs := []*time.Location{time.UTC, time.FixedZone("", 3600), time.FixedZone("", -5*3600-1800), pyfmt.Naive}
		return time.Date(2000+r.IntN(30), time.Month(1+r.IntN(12)), 1+r.IntN(28), r.IntN(24), r.IntN(60), r.IntN(60),
			r.IntN(2)*r.IntN(1000000)*1000, offs[r.IntN(len(offs))])
	}
	return genText(r, 5)
}

func scalarArg(v any) any {
	switch x := v.(type) {
	case float64:
		return map[string]any{"$f64": oracletest.Bits(x)["f64"]}
	case time.Time:
		return map[string]any{"$datetime": oracletest.DateTime(x)}
	}
	return v
}

func genNodes(r *rand.Rand) []Node {
	n := r.IntN(9)
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("n%d", i)
	}
	nodes := make([]Node, n)
	for i, id := range ids {
		nd := Node{ID: id, Kind: []string{"page", "page", "folder", "other"}[r.IntN(4)], Name: genText(r, 3)}
		switch k := r.IntN(n + 3); {
		case k < 2:
		case k == 2:
			g := "ghost"
			nd.ParentID = &g
		default:
			p := ids[k-3]
			nd.ParentID = &p
		}
		if r.IntN(3) > 0 {
			s := int64(r.IntN(5) - 2)
			nd.SortOrder = &s
		}
		if r.IntN(2) == 0 {
			nd.SourceQuery = genStrPtr(r, 4)
		}
		if r.IntN(2) == 0 {
			nd.Description = genStrPtr(r, 4)
		}
		nodes[i] = nd
	}
	return nodes
}

func nodeArg(n Node) map[string]any {
	m := map[string]any{"id": n.ID, "kind": n.Kind, "name": n.Name, "parent_id": deref(n.ParentID)}
	if n.SortOrder != nil {
		m["sort_order"] = *n.SortOrder
	}
	if n.SourceQuery != nil {
		m["source_query"] = *n.SourceQuery
	}
	if n.Description != nil {
		m["description"] = *n.Description
	}
	return m
}

func genHistory(r *rand.Rand) []HistoryEntry {
	h := make([]HistoryEntry, r.IntN(4))
	for i := range h {
		h[i] = HistoryEntry{PreviousContent: genStrPtr(r, 10), ChangedAt: genDate(r)}
	}
	return h
}

func TestOracle(t *testing.T) {
	r := oracletest.Rand(t)
	n := oracletest.N()
	pool := oracletest.Pool(t, oracle.Options{Procs: 2})
	var cases []oracletest.Case
	for range n {
		tags := genTags(r)
		cases = append(cases, oracletest.Case{Fn: "pages.page_type", Args: map[string]any{"tags": tags}, Want: func() any {
			pt := Type(tags)
			return map[string]any{"type": pt.Type, "display_tags": pt.DisplayTags}
		}})
		mm := genMM(r)
		arg := mmArg(mm, r)
		cases = append(cases, oracletest.Case{Fn: "pages.frontmatter", Args: map[string]any{"mm": arg},
			Want: func() any { return frontmatterDict(Frontmatter(mm)) }})
		notice := r.IntN(2) == 0
		cases = append(cases, oracletest.Case{Fn: "pages.render_document", Args: map[string]any{"mm": arg, "notice_when_empty": notice},
			Want: func() any { return RenderDocument(mm, notice) }})
		var fm []Field
		fmArg := map[string]any{}
		for _, k := range r.Perm(6)[:r.IntN(7)] {
			key := []string{"id", "type", "title", "tags", "x", "timestamp"}[k]
			v := genScalar(r)
			fm = append(fm, Field{key, v})
			fmArg[key] = scalarArg(v)
		}
		cases = append(cases, oracletest.Case{Fn: "pages.render_frontmatter", Args: map[string]any{"fm": orderedArg(fm, fmArg)},
			Want: func() any { return RenderFrontmatter(fm) }})
		id := genText(r, 3)
		cases = append(cases, oracletest.Case{Fn: "pages.page_filename", Args: map[string]any{"page_id": id},
			Want: func() any { return map[string]any{"page": PageFilename(id), "log": LogFilename(id)} }})
		nodes := genNodes(r)
		nodeArgs := make([]any, len(nodes))
		for i, nd := range nodes {
			nodeArgs[i] = nodeArg(nd)
		}
		cases = append(cases, oracletest.Case{Fn: "pages.render_index", Args: map[string]any{"nodes": nodeArgs},
			Want: func() any { return RenderIndex(nodes) }})
		hist := genHistory(r)
		histArgs := make([]any, len(hist))
		for i, h := range hist {
			histArgs[i] = map[string]any{"previous_content": deref(h.PreviousContent), "changed_at": deref(h.ChangedAt), "previous_reflect_response": nil}
		}
		cases = append(cases, oracletest.Case{Fn: "pages.render_log", Args: map[string]any{"mm": arg, "history": histArgs},
			Want: func() any { return RenderLog(mm, hist) }})
	}
	if rep := oracletest.Run(t, pool, cases); rep.Mismatches > 0 {
		t.Fatalf("%d mismatches", rep.Mismatches)
	}
}

func frontmatterDict(fm []Field) map[string]any {
	m := map[string]any{}
	for _, f := range fm {
		m[f.Key] = f.Value
	}
	return m
}
