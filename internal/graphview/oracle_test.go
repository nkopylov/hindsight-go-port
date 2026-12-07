//go:build oracle

package graphview

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const minAssembleCases = 20000

var (
	textBases  = []string{"Alice works at Google on the AI team", "short", "", "Москва — столица России, крупнейший город", "🧠 naïve café ünïcödé text that is long enough", "exactly thirty characters long", "exactly thirty-one characters!!", "日本語のテキスト。東京は日本の首都です。"}
	linkTypes  = []string{"temporal", "semantic", "entity", "causal", "caused_by", ""}
	entityPool = []string{"Alice", "Google", "Bob", "Lisbon", "Teodoro", "Grete", "", "Ünal", "A, B"}
	factTypes  = []string{"world", "experience", "observation", "observation"}
)

type gen struct{ r *rand.Rand }

func (g gen) pick(xs []string) string { return xs[g.r.IntN(len(xs))] }

func (g gen) ids(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%08x-%04x-4%03x-8%03x-%012x", g.r.Uint32(), g.r.IntN(1<<16), g.r.IntN(1<<12), g.r.IntN(1<<12), g.r.Int64N(1<<48))
	}
	return out
}

func (g gen) when() (*time.Time, any) {
	if g.r.IntN(4) == 0 {
		return nil, nil
	}
	t := time.Date(1000+g.r.IntN(9000), time.Month(1+g.r.IntN(12)), 1+g.r.IntN(28), g.r.IntN(24), g.r.IntN(60), g.r.IntN(60), 0, time.UTC)
	if g.r.IntN(2) == 0 {
		t = t.Add(time.Duration(g.r.IntN(1_000_000)) * time.Microsecond)
	}
	return &t, t.Format("2006-01-02T15:04:05.000000+00:00")
}

func (g gen) optStr(xs ...string) (*string, any) {
	if g.r.IntN(3) == 0 {
		return nil, nil
	}
	s := g.pick(xs)
	return &s, s
}

func (g gen) text() string {
	s := g.pick(textBases)
	if g.r.IntN(3) == 0 {
		rs := []rune(s)
		s = string(rs[:g.r.IntN(len(rs)+1)])
	}
	return s
}

func (g gen) sample(pool []string, maxN int) []string {
	out := make([]string, g.r.IntN(maxN+1))
	for i := range out {
		out[i] = g.pick(pool)
	}
	return out
}

func (g gen) assembleCase() (map[string]any, func() *pyjson.OrderedMap) {
	pool := g.ids(2 + g.r.IntN(40))
	nUnits := g.r.IntN(min(len(pool), 30) + 1)
	if g.r.IntN(8) == 0 {
		nUnits = len(pool)
	}
	perm := g.r.Perm(len(pool))
	var units []Unit
	var unitArgs []any
	for i := range nUnits {
		u := Unit{ID: pool[perm[i]], Text: g.text(), FactType: g.pick(factTypes)}
		if g.r.IntN(40) == 0 && i > 0 {
			u.ID = units[g.r.IntN(len(units))].ID
		}
		a := map[string]any{"id": u.ID, "text": u.Text, "fact_type": u.FactType}
		u.EventDate, a["event_date"] = g.when()
		u.OccurredStart, a["occurred_start"] = g.when()
		u.OccurredEnd, a["occurred_end"] = g.when()
		u.MentionedAt, a["mentioned_at"] = g.when()
		u.CreatedAt, a["created_at"] = g.when()
		u.Context, a["context"] = g.optStr("", "Work conversation", "кухня")
		u.DocumentID, a["document_id"] = g.optStr("", "doc-1", "journal/2026/02")
		u.ChunkID, a["chunk_id"] = g.optStr("", "b_doc-1_0")
		switch g.r.IntN(4) {
		case 0:
			a["tags"] = nil
		case 1:
			u.Tags, a["tags"] = []string{}, []string{}
		default:
			u.Tags = g.sample([]string{"travel", "kitchen", "user:alice", "日本"}, 3)
			a["tags"] = u.Tags
		}
		switch g.r.IntN(4) {
		case 0:
			a["proof_count"] = nil
		default:
			n := int64([]int{0, 1, 1, 3}[g.r.IntN(4)])
			u.ProofCount, a["proof_count"] = &n, n
		}
		if u.FactType == "observation" || g.r.IntN(5) == 0 {
			switch g.r.IntN(5) {
			case 0:
				a["source_memory_ids"] = nil
			default:
				u.SourceMemoryIDs = g.sample(pool, 4)
				a["source_memory_ids"] = u.SourceMemoryIDs
			}
		} else {
			a["source_memory_ids"] = []string{}
		}
		units = append(units, u)
		unitArgs = append(unitArgs, a)
	}

	var links []Link
	var linkArgs []any
	for range g.r.IntN(60) {
		l := Link{From: g.pick(pool), To: g.pick(pool), LinkType: g.pick(linkTypes)}
		switch g.r.IntN(4) {
		case 0:
			l.Weight = 1.0
		case 1:
			l.Weight = float64(g.r.IntN(11)) / 10
		default:
			l.Weight = g.r.Float64()
		}
		links = append(links, l)
		linkArgs = append(linkArgs, map[string]any{"from_unit_id": l.From, "to_unit_id": l.To, "link_type": l.LinkType,
			"weight": map[string]any{"f64": fmt.Sprintf("%016x", math.Float64bits(l.Weight))}, "entity_name": nil})
	}

	var rows []EntityRow
	var rowArgs []any
	entityIDs := g.ids(len(entityPool))
	nRows := g.r.IntN(40)
	if g.r.IntN(6) == 0 {
		nRows = 60 + g.r.IntN(60)
	}
	for range nRows {
		k := g.r.IntN(len(entityPool))
		if g.r.IntN(3) == 0 {
			k = 0
		}
		row := EntityRow{UnitID: g.pick(pool), EntityID: entityIDs[k], CanonicalName: entityPool[k]}
		rows = append(rows, row)
		rowArgs = append(rowArgs, map[string]any{"unit_id": row.UnitID, "entity_id": row.EntityID, "canonical_name": row.CanonicalName})
	}

	total, limit := int64(g.r.IntN(5000)), int64(g.r.IntN(5001))
	maxEdges := []int{1, 2, 3, 5, 8, 20, MaxEdges}[g.r.IntN(7)]
	args := map[string]any{"units": orEmpty(unitArgs), "links": orEmpty(linkArgs), "unit_entities": orEmpty(rowArgs),
		"total": total, "limit": limit, "max_edges": maxEdges}
	return args, func() *pyjson.OrderedMap { return Assemble(units, links, rows, total, limit, maxEdges) }
}

func orEmpty(xs []any) []any {
	if xs == nil {
		return []any{}
	}
	return xs
}

func canonical(raw []byte) (string, error) {
	v, err := pyjson.Loads(raw)
	if err != nil {
		return "", err
	}
	return dumps(v)
}

func dumps(v any) (string, error) {
	return pyjson.Dumps(v, pyjson.Options{Separators: &[2]string{",", ":"}})
}

func TestOracleAssemble(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	g := gen{oracletest.Rand(t)}
	n := max(oracletest.N(), minAssembleCases)
	calls := make([]oracle.BatchCall, n)
	locals := make([]func() *pyjson.OrderedMap, n)
	edges := 0
	for i := range calls {
		args, local := g.assembleCase()
		calls[i] = oracle.BatchCall{Fn: "graphview.assemble", Args: args}
		locals[i] = local
	}
	res, err := pool.CallMany(context.Background(), calls, 200)
	if err != nil {
		t.Fatalf("oracle: %v", err)
	}
	mismatches := 0
	for i, want := range res {
		got := locals[i]()
		if e, ok := got.Get("edges"); ok {
			edges += len(e.([]any))
		}
		msg := ""
		if want.Err != nil {
			msg = fmt.Sprintf("python %s: %s", want.Err.Class, want.Err.Msg)
		} else if w, err := canonical(want.Raw); err != nil {
			msg = err.Error()
		} else if gs, err := dumps(got); err != nil {
			msg = err.Error()
		} else if w != gs {
			msg = fmt.Sprintf("\npython %s\n    go %s", w, gs)
		}
		if msg != "" {
			mismatches++
			if mismatches <= 10 {
				a, _ := json.Marshal(calls[i].Args)
				t.Errorf("case %d args %s: %s", i, a, msg)
			}
		}
	}
	t.Logf("target assemble: %d cases, %d mismatches; %d edges in all", n, mismatches, edges)
}
