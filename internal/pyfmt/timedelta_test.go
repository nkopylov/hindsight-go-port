package pyfmt

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

var tdZones = []*time.Location{Naive, time.UTC, time.FixedZone("", 8*3600), time.FixedZone("", -(5*3600 + 30*60)),
	time.FixedZone("", 14*3600), time.FixedZone("", -12*3600-59*60-59)}

func genTime(r *rand.Rand, loc *time.Location) time.Time {
	var y int
	switch r.IntN(4) {
	case 0:
		y = []int{1, 2, 1969, 1970, 2000, 9998, 9999}[r.IntN(7)]
	case 1:
		y = 1 + r.IntN(9999)
	default:
		y = 2015 + r.IntN(15)
	}
	t := time.Date(y, time.Month(1+r.IntN(12)), 1+r.IntN(31), r.IntN(24), r.IntN(60), r.IntN(60),
		r.IntN(1_000_000)*1000, loc)
	if t.Year() != y || t.Year() < 1 || t.Year() > 9999 {
		return time.Date(y, 1, 1, 0, 0, 0, 0, loc)
	}
	return t
}

func genMicros(r *rand.Rand) int64 {
	const span = 315_537_897_599_999_999
	switch r.IntN(5) {
	case 0:
		return int64(r.IntN(41)) - 20
	case 1:
		e := []int64{1 << 53, 1<<53 + 1, 1<<53 - 1, 1 << 54, -(1 << 53) - 1, span, -span}
		return e[r.IntN(len(e))] + int64(r.IntN(5)) - 2
	case 2:
		return r.Int64N(2*span) - span
	}
	return r.Int64N(1<<40) - 1<<39
}

func TestOracleTimedelta(t *testing.T) {
	n := oracletest.Cases(t)
	r := oracletest.Rand(t)
	var cases []oracletest.Case
	for range n {
		loc := tdZones[r.IntN(len(tdZones))]
		bloc := loc
		if loc != Naive && r.IntN(2) == 0 {
			bloc = tdZones[1+r.IntN(len(tdZones)-1)]
		}
		a, b := genTime(r, loc), genTime(r, bloc)
		us := genMicros(r)
		d := int64(r.IntN(9)) - 4
		if d == 0 || r.IntN(2) == 0 {
			d = 2
		}
		cases = append(cases,
			oracletest.Case{Fn: "pyfmt.datetime_sub", Args: map[string]any{"a": oracletest.DateTime(a), "b": oracletest.DateTime(b)},
				Want: func() any {
					us := MicrosBetween(a, b)
					days := floorDiv(us, 86_400*microsPerSecond)
					rest := us - days*86_400*microsPerSecond
					return map[string]any{"days": days, "seconds": rest / microsPerSecond, "us": rest % microsPerSecond,
						"total_seconds": oracletest.Bits(TotalSeconds(us))}
				}},
			oracletest.Case{Fn: "pyfmt.timedelta_total_seconds", Args: map[string]any{"us": us},
				Want: func() any { return oracletest.Bits(TotalSeconds(us)) }},
			oracletest.Case{Fn: "pyfmt.timedelta_div", Args: map[string]any{"us": us, "n": d},
				Want: func() any { return DivTimedelta(us, d) }},
		)
	}
	oracletest.Run(t, oracletest.Pool(t, oracle.Options{}), cases)
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

var reprSpecials = []float64{0, math.Copysign(0, -1), math.NaN(), math.Inf(1), math.Inf(-1), 5e-324, 1e16, 1e22,
	0.1, 1.0 / 3, -2.5, 123456789.0, 1e-5, 1e-4}

func TestOracleReprFloatList(t *testing.T) {
	n := oracletest.Cases(t)
	r := oracletest.Rand(t)
	cases := make([]oracletest.Case, n)
	for i := range cases {
		xs := make([]float64, r.IntN(6))
		args := make([]any, len(xs))
		for j := range xs {
			switch r.IntN(3) {
			case 0:
				xs[j] = reprSpecials[r.IntN(len(reprSpecials))]
			case 1:
				xs[j] = math.Float64frombits(r.Uint64())
			default:
				xs[j] = float64(float32(r.NormFloat64() * 0.05))
			}
			args[j] = oracletest.Bits(xs[j])
		}
		cases[i] = oracletest.Case{Fn: "pyfmt.repr_float_list", Args: map[string]any{"xs": args},
			Want: func() any { return ReprFloatList(xs) }}
	}
	oracletest.Run(t, oracletest.Pool(t, oracle.Options{}), cases)
}

func TestPortedTimedelta(t *testing.T) {
	if got := DivTimedelta(3, 2); got != 2 {
		t.Errorf("timedelta(microseconds=3)/2 = %d µs, want 2", got)
	}
	if got := DivTimedelta(5, 2); got != 2 {
		t.Errorf("timedelta(microseconds=5)/2 = %d µs, want 2", got)
	}
	if got := DivTimedelta(-3, 2); got != -2 {
		t.Errorf("timedelta(microseconds=-3)/2 = %d µs, want -2", got)
	}
	a := time.Date(2023, 5, 30, 21, 53, 0, 0, time.FixedZone("", 8*3600))
	b := time.Date(2023, 5, 30, 13, 52, 59, 500_000_000, time.UTC)
	if got := MicrosBetween(a, b); got != 500_000 {
		t.Errorf("MicrosBetween = %d, want 500000", got)
	}
	if got := TotalSeconds(1<<53 + 1); got != 9007199254.740993 {
		t.Errorf("TotalSeconds(2**53+1) = %v", got)
	}
	if got := ReprFloatList([]float64{0.1, math.Copysign(0, -1), 1e22}); got != "[0.1, -0.0, 1e+22]" {
		t.Errorf("ReprFloatList = %q", got)
	}
}
