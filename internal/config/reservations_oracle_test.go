//go:build oracle

package config

import (
	"context"
	"encoding/json"
	"flag"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
)

var reservationCases = flag.Int("oracle.reservations", 100000, "cases per target in TestOracleSlotReservations and TestOracleBankPriority")

var slotValues = []string{"0", "1", "2", "3", "10", "-0", "00", " 3 ", "\t2\n", "+4", "1_0", "007", "٣", "２",
	"-1", "1__0", "_1", "x", "", "3.0", "0x1", "1e2", " ", "+", "-"}

func slotValue(r *rand.Rand) string {
	if r.IntN(8) > 0 {
		return slotValues[r.IntN(14)]
	}
	return slotValues[r.IntN(len(slotValues))]
}

type pyAnswer struct {
	Value any
	Class string
	Msg   string
}

func runPairs(t *testing.T, calls []oracle.BatchCall, goAnswer func(i int) pyAnswer) {
	t.Helper()
	o := startOracle(t)
	res, err := o.CallMany(context.Background(), calls, 200)
	if err != nil {
		t.Fatal(err)
	}
	mismatches, raised := 0, 0
	for i, r := range res {
		g := goAnswer(i)
		var py pyAnswer
		if r.Err != nil {
			py = pyAnswer{Class: r.Err.Class, Msg: r.Err.Msg}
			raised++
		} else if err := json.Unmarshal(r.Raw, &py.Value); err != nil {
			t.Fatal(err)
		}
		gb, _ := json.Marshal(g.Value)
		var gv any
		_ = json.Unmarshal(gb, &gv)
		g.Value = gv
		if !reflect.DeepEqual(g, py) {
			mismatches++
			if mismatches <= 10 {
				a, _ := json.Marshal(calls[i].Args)
				t.Errorf("case %d %s\npython %+v\n    go %+v", i, a, py, g)
			}
		}
	}
	t.Logf("%s: %d cases, %d raised in Python, %d mismatches", calls[0].Fn, len(calls), raised, mismatches)
}

func TestOracleSlotReservations(t *testing.T) {
	r := rand.New(rand.NewPCG(*oracleSeed, 47))
	n := *reservationCases
	envs := make([]map[string]string, n)
	calls := make([]oracle.BatchCall, n)
	for i := range n {
		env := map[string]string{}
		for _, d := range pyWorkerSlotTypeDefaults {
			up := strings.ToUpper(d.K)
			k := r.IntN(10)
			both := r.IntN(60) == 0
			if k >= 1 && k <= 3 || both {
				env["HINDSIGHT_API_WORKER_"+up+"_RESERVED_SLOTS"] = slotValue(r)
			}
			if k == 4 || both {
				env["HINDSIGHT_API_WORKER_"+up+"_MAX_SLOTS"] = slotValue(r)
			}
		}
		if r.IntN(4) == 0 {
			for k := range env {
				env[k] = slotValues[r.IntN(5)]
			}
		}
		envs[i] = env
		calls[i] = oracle.BatchCall{Fn: "queue.parse_worker_slot_reservations", Args: map[string]any{"env": env}}
	}
	runPairs(t, calls, func(i int) pyAnswer {
		var environ []string
		for k, v := range envs[i] {
			environ = append(environ, k+"="+v)
		}
		p := newParser(environ)
		got := p.parseWorkerSlotReservations()
		if p.err != nil {
			return pyAnswer{Class: "ValueError", Msg: p.err.Error()}
		}
		out := [][]any{}
		for _, d := range pyWorkerSlotTypeDefaults {
			if v, ok := got[d.K]; ok {
				out = append(out, []any{d.K, v})
			}
		}
		return pyAnswer{Value: out}
	})
}

var priorityPieces = []string{"shadow-*", "prod-*", "*", "vip-*", "a", "b:c", " x ", "", ":", "1", "2", "10", "0", "-3",
	" 5 ", "+2", "1_0", "x", ",", ", ", ":", "*:", "٣"}

func TestOracleBankPriority(t *testing.T) {
	r := rand.New(rand.NewPCG(*oracleSeed, 4747))
	n := *reservationCases
	raws := make([]string, n)
	calls := make([]oracle.BatchCall, n)
	for i := range n {
		var b strings.Builder
		for range r.IntN(6) {
			if b.Len() > 0 {
				b.WriteString([]string{",", ", ", " ,", ",,"}[r.IntN(4)])
			}
			switch r.IntN(5) {
			case 0:
				b.WriteString(priorityPieces[r.IntN(len(priorityPieces))])
			default:
				b.WriteString(priorityPieces[r.IntN(6)] + ":" + priorityPieces[8+r.IntN(len(priorityPieces)-8)])
			}
		}
		if r.IntN(3) > 0 {
			b.Reset()
			for j := range r.IntN(5) {
				if j > 0 {
					b.WriteString(",")
				}
				b.WriteString(priorityPieces[r.IntN(4)] + ":" + []string{"1", "2", "5", "10"}[r.IntN(4)])
			}
		}
		raws[i] = b.String()
		calls[i] = oracle.BatchCall{Fn: "queue.parse_bank_priority", Args: map[string]any{"raw": raws[i]}}
	}
	runPairs(t, calls, func(i int) pyAnswer {
		p := newParser(nil)
		got := p.parseBankPriority(raws[i])
		if p.err != nil {
			return pyAnswer{Class: "ValueError", Msg: p.err.Error()}
		}
		out := [][]any{}
		for _, e := range got {
			out = append(out, []any{e.Pattern, e.Priority})
		}
		return pyAnswer{Value: out}
	})
}
