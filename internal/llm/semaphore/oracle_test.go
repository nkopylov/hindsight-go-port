//go:build oracle

package semaphore

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

var lanePool = []*string{nil, sp("t1"), sp("t2"), sp("a"), sp("b"), sp("c"), sp("")}

func genOps(r *rand.Rand) (int, []op) {
	capacity := 1 + r.IntN(3)
	n := 4 + r.IntN(40)
	var ops []op
	next := 0
	for len(ops) < n {
		o := run(capacity, ops)
		held := capacity - o.Free
		cancelled := map[int]bool{}
		for _, x := range ops {
			if x.Op == "cancel" {
				cancelled[x.ID] = true
			}
		}
		var queued []int
		for i, st := range o.Steps {
			if st.Queued != nil && *st.Queued && !cancelled[ops[i].ID] {
				queued = append(queued, ops[i].ID)
			}
		}
		switch k := r.IntN(10); {
		case k < 5 || (held == 0 && len(queued) == 0):
			ops = append(ops, op{Op: "acquire", ID: next, Background: r.IntN(4) == 0,
				Tenant: lanePool[r.IntN(3)], Bank: lanePool[r.IntN(len(lanePool))], Document: lanePool[r.IntN(len(lanePool))]})
			next++
		case k < 8 && held > 0:
			ops = append(ops, op{Op: "release"})
		case len(queued) > 0:
			ops = append(ops, op{Op: "cancel", ID: queued[r.IntN(len(queued))]})
		}
	}
	return capacity, ops
}

type pyOutcome struct {
	Steps  []step `json:"steps"`
	Free   int    `json:"free"`
	Locked bool   `json:"locked"`
}

func TestOracleSemaphore(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r, n := oracletest.Rand(t), oracletest.N()
	type tc struct {
		capacity int
		ops      []op
	}
	cases := make([]tc, n)
	calls := make([]oracle.BatchCall, n)
	for i := range n {
		c, ops := genOps(r)
		cases[i] = tc{c, ops}
		calls[i] = oracle.BatchCall{Fn: "llm.cross_loop_semaphore", Args: map[string]any{"capacity": c, "ops": ops}}
	}
	res, err := pool.CallMany(context.Background(), calls, 100)
	if err != nil {
		t.Fatal(err)
	}
	mismatches, grants := 0, 0
	for i, want := range res {
		if want.Err != nil {
			t.Fatalf("case %d: %v", i, want.Err)
		}
		var py pyOutcome
		if err := json.Unmarshal(want.Raw, &py); err != nil {
			t.Fatal(err)
		}
		got := run(cases[i].capacity, cases[i].ops)
		wantS := outcome(py).String()
		for _, st := range py.Steps {
			if st.Granted != nil {
				grants++
			}
		}
		if got.String() != wantS {
			mismatches++
			if mismatches <= 10 {
				a, _ := json.Marshal(calls[i].Args)
				t.Errorf("case %d %s\npython %s\n    go %s", i, a, wantS, got)
			}
		}
	}
	t.Logf("target semaphore: %d cases, %d grants, %d mismatches", n, grants, mismatches)
}
