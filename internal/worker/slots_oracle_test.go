//go:build oracle

package worker

import (
	"math/rand/v2"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
)

var slotTypes = []string{"consolidation", "retain", "graph_maintenance", "refresh_mental_model", "export_bank", "unknown"}

func genSlots(r *rand.Rand) (int, []queue.Reservation, int, map[string]int, [][]any) {
	maxSlots := r.IntN(13)
	var res []queue.Reservation
	for _, i := range r.Perm(len(slotTypes))[:r.IntN(4)] {
		res = append(res, queue.Reservation{Type: slotTypes[i], Limit: r.IntN(6)})
	}
	byType := map[string]int{}
	var pairs [][]any
	sum := 0
	for _, i := range r.Perm(len(slotTypes))[:r.IntN(5)] {
		n := r.IntN(7)
		byType[slotTypes[i]] = n
		pairs = append(pairs, []any{slotTypes[i], n})
		sum += n
	}
	inFlight := sum
	if r.IntN(4) == 0 {
		inFlight = r.IntN(16)
	}
	return maxSlots, res, inFlight, byType, pairs
}

func TestOracleAvailableSlots(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r, n := oracletest.Rand(t), oracletest.N()
	cases := make([]oracletest.Case, n)
	for i := range n {
		maxSlots, res, inFlight, byType, pairs := genSlots(r)
		resPairs := [][]any{}
		for _, x := range res {
			resPairs = append(resPairs, []any{x.Type, x.Limit})
		}
		if pairs == nil {
			pairs = [][]any{}
		}
		cases[i] = oracletest.Case{
			Fn:   "queue.available_slots",
			Args: map[string]any{"max_slots": maxSlots, "reservations": resPairs, "in_flight": inFlight, "by_type": pairs},
			Want: func() any {
				got, shared := AvailableSlots(maxSlots, res, inFlight, byType)
				out := [][]any{}
				for _, x := range got {
					out = append(out, []any{x.Type, x.Limit})
				}
				return map[string]any{"reserved": out, "shared": shared}
			},
		}
	}
	oracletest.Run(t, pool, cases)
}
