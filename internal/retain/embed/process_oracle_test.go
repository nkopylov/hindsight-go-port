//go:build oracle

package embed

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
)

type relJSON struct {
	RelationType    string `json:"relation_type"`
	TargetFactIndex int    `json:"target_fact_index"`
}

func canonical(t *testing.T, raw []byte) string {
	t.Helper()
	v, err := pyjson.Loads(raw)
	if err != nil {
		t.Fatal(err)
	}
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestOracleRemapCausalRelations(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r, n := oracletest.Rand(t), oracletest.N()
	calls := make([]oracle.BatchCall, n)
	perFacts := make([][][]extract.CausalRelation, n)
	retained := make([][]int, n)
	for i := range n {
		facts := r.IntN(6)
		per := make([][]extract.CausalRelation, facts)
		pyPer := make([][]relJSON, facts)
		for j := range facts {
			pyPer[j] = []relJSON{}
			for range r.IntN(3) {
				c := extract.CausalRelation{RelationType: "caused_by", TargetFactIndex: r.IntN(facts+2) - 1}
				per[j] = append(per[j], c)
				pyPer[j] = append(pyPer[j], relJSON{c.RelationType, c.TargetFactIndex})
			}
		}
		ret, pyRet, next := make([]int, facts), make([]*int, facts), 0
		for j := range facts {
			if r.IntN(3) == 0 {
				ret[j] = -1
				continue
			}
			ret[j] = next
			k := next
			pyRet[j] = &k
			next++
		}
		perFacts[i], retained[i] = per, ret
		calls[i] = oracle.BatchCall{Fn: "retain.remap_causal_relations", Args: map[string]any{
			"relations_per_fact": pyPer, "retained_index_by_original": pyRet}}
	}
	res, err := pool.CallMany(context.Background(), calls, 200)
	if err != nil {
		t.Fatal(err)
	}
	for i, py := range res {
		if py.Err != nil {
			t.Fatalf("case %d: %v", i, py.Err)
		}
		got := [][]relJSON{}
		for _, rels := range RemapCausalRelations(perFacts[i], retained[i]) {
			l := []relJSON{}
			for _, c := range rels {
				l = append(l, relJSON{c.RelationType, c.TargetFactIndex})
			}
			got = append(got, l)
		}
		g, _ := json.Marshal(got)
		if want, have := canonical(t, py.Raw), canonical(t, g); want != have {
			a, _ := json.Marshal(calls[i].Args)
			t.Fatalf("case %d %s\npython %s\n    go %s", i, a, want, have)
		}
	}
	t.Logf("remap_causal_relations: %d cases", n)
}
