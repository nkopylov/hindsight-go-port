package pg

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

func coverageTime(r *rand.Rand, base time.Time) *time.Time {
	var t time.Time
	switch r.IntN(12) {
	case 0:
		return nil
	case 1:
		t = time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
	case 2:
		t = time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC)
	case 3:
		t = base.Add(time.Duration(r.Int64N(3600)) * time.Second).In(time.FixedZone("", 3*3600+1800))
	default:
		t = base.Add(time.Duration(r.Int64N(400*24*3600*1e6)-30*24*3600*1e6) * time.Microsecond)
	}
	return &t
}

func TestOracleTemporalCoverage(t *testing.T) {
	n := recallOracleCases(t)
	r := rand.New(rand.NewPCG(7, 11))
	type cov struct {
		pool       []*recall.RetrievalResult
		start, end time.Time
		limit, n   int
	}
	cases := make([]cov, n)
	calls := make([]oracle.BatchCall, n)
	for i := range cases {
		base := time.Date(2023+r.IntN(4), time.Month(1+r.IntN(12)), 1+r.IntN(28), 0, 0, 0, 0, time.UTC)
		span := time.Duration(r.Int64N(200*24*3600)-10*24*3600) * time.Second
		if r.IntN(8) == 0 {
			span = 0
		}
		c := cov{start: base, end: base.Add(span), limit: r.IntN(15), n: 1 + r.IntN(10)}
		rows := make([]map[string]any, r.IntN(70))
		for j := range rows {
			sim := float64(r.IntN(6)) / 5
			if r.IntN(2) == 0 {
				sim = r.Float64()
			}
			res := &recall.RetrievalResult{ID: fmt.Sprintf("u%03d", j), Similarity: &sim,
				OccurredStart: coverageTime(r, base), MentionedAt: coverageTime(r, base), OccurredEnd: coverageTime(r, base)}
			c.pool = append(c.pool, res)
			rows[j] = map[string]any{"id": res.ID, "similarity": f64Arg(&sim),
				"occurred_start": isoArg(res.OccurredStart), "mentioned_at": isoArg(res.MentionedAt), "occurred_end": isoArg(res.OccurredEnd)}
		}
		cases[i] = c
		calls[i] = oracle.BatchCall{Fn: "recall.select_with_temporal_coverage", Args: map[string]any{
			"pool": rows, "start": pyfmt.Isoformat(c.start), "end": pyfmt.Isoformat(c.end), "limit": c.limit, "n_buckets": c.n}}
	}
	pool := oracletest.Pool(t, oracle.Options{})
	res, err := pool.CallMany(context.Background(), calls, 500)
	if err != nil {
		t.Fatal(err)
	}
	fails := 0
	for i, c := range cases {
		if res[i].Err != nil {
			t.Fatalf("case %d: python: %v", i, res[i].Err)
		}
		var want []string
		if err := json.Unmarshal(res[i].Raw, &want); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, x := range SelectWithTemporalCoverage(c.pool, c.start, c.end, c.limit, c.n) {
			got = append(got, x.ID)
		}
		if !slices.Equal(want, got) {
			if fails++; fails <= 10 {
				t.Errorf("case %d (limit %d, buckets %d, %d rows): python %v, go %v", i, c.limit, c.n, len(c.pool), want, got)
			}
		}
	}
	t.Logf("%d cases, %d mismatches", n, fails)
}
