//go:build oracle

package pg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
)

const minCases = 10000

var (
	fieldPool = []string{"created_at", "updated_at", "mentioned_at", "occurred_start", "occurred_end",
		"event_date", "", "CREATED_AT", "id; DROP"}
	offsets = []string{"", "", "+00:00", "+00:00", "Z", "+02:00", "-05:30", "+14:00"}
)

func genISO(r *rand.Rand) *string {
	if r.IntN(3) == 0 {
		return nil
	}
	s := fmt.Sprintf("2026-%02d-%02d", 1+r.IntN(2), 1+r.IntN(3))
	if r.IntN(4) != 0 {
		s += fmt.Sprintf("T%02d:%02d:00", r.IntN(24), []int{0, 30}[r.IntN(2)])
		if r.IntN(3) == 0 {
			s += fmt.Sprintf(".%06d", r.IntN(1000000))
		}
		s += offsets[r.IntN(len(offsets))]
	}
	return &s
}

func parseISO(s *string) *time.Time {
	if s == nil {
		return nil
	}
	d, err := pyiso.FromISOFormat(*s)
	if err != nil {
		panic(err)
	}
	t := d.Time()
	return &t
}

func local(field *string, start, end *time.Time, surface, def string, off int) any {
	allowed := MemoryTimeFields
	if surface == "document" {
		allowed = DocumentTimeFields
	}
	c, err := BuildTimeClause(field, start, end, allowed, def, off)
	var ve *ValueError
	var te *TypeError
	switch {
	case errors.As(err, &ve):
		return [2]string{"ValueError", ve.Msg}
	case errors.As(err, &te):
		return [2]string{"TypeError", te.Msg}
	case err != nil:
		return [2]string{"go-error", err.Error()}
	}
	params := make([]string, len(c.Params))
	for i, p := range c.Params {
		params[i] = pyfmt.Isoformat(p)
	}
	var order any
	if c.OrderBy != "" {
		order = c.OrderBy
	}
	return map[string]any{"conditions": c.Conditions, "params": params, "next": c.Next, "order_by": order}
}

func TestOracleSQL(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r, n := oracletest.Rand(t), max(oracletest.N(), minCases)
	calls := make([]oracle.BatchCall, n)
	locals := make([]func() any, n)
	for i := range n {
		var field *string
		if r.IntN(3) != 0 {
			f := fieldPool[r.IntN(len(fieldPool))]
			field = &f
		}
		start, end := genISO(r), genISO(r)
		if start != nil && end != nil && r.IntN(4) == 0 {
			end = start
		}
		surface := []string{"memory", "document"}[r.IntN(2)]
		def := []string{"created_at", "updated_at", "mentioned_at"}[r.IntN(3)]
		off := 1 + r.IntN(20)
		calls[i] = oracle.BatchCall{Fn: "store.time_clause", Args: map[string]any{"surface": surface, "time_field": field,
			"start_date": start, "end_date": end, "default_field": def, "param_offset": off}}
		locals[i] = func() any { return local(field, parseISO(start), parseISO(end), surface, def, off) }
	}
	res, err := pool.CallMany(context.Background(), calls, 500)
	if err != nil {
		t.Fatalf("oracle: %v", err)
	}
	mismatches, outcomes := 0, map[string]int{}
	for i, want := range res {
		var w, g any
		if want.Err != nil {
			outcomes[want.Err.Class]++
			w = []any{want.Err.Class, want.Err.Msg}
		} else {
			outcomes["ok"]++
			_ = json.Unmarshal(want.Raw, &w)
		}
		b, _ := json.Marshal(locals[i]())
		_ = json.Unmarshal(b, &g)
		if !reflect.DeepEqual(w, g) {
			mismatches++
			if mismatches <= 20 {
				a, _ := json.Marshal(calls[i].Args)
				t.Errorf("case %d args %s:\npython %v\n    go %v", i, a, w, g)
			}
		}
	}
	t.Logf("time_clause: %d cases, %d mismatches; python outcomes %v", n, mismatches, outcomes)
}
