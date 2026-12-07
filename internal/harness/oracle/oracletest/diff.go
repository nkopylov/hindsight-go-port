package oracletest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
)

// Cases is the case count of an HS_ORACLE-gated test: HS_ORACLE_CASES when set, else -oracle.n.
// The test is skipped unless HS_ORACLE=1.
func Cases(t testing.TB) int {
	t.Helper()
	if os.Getenv("HS_ORACLE") != "1" {
		t.Skip("HS_ORACLE=1 runs it against tools/pyoracle")
	}
	if s := os.Getenv("HS_ORACLE_CASES"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			t.Fatalf("HS_ORACLE_CASES=%q: %v", s, err)
		}
		return n
	}
	return N()
}

// Bits is a float in the oracle's exact form, {"f64": "<16 hex digits>"}.
func Bits(x float64) map[string]string {
	return map[string]string{"f64": fmt.Sprintf("%016x", math.Float64bits(x))}
}

// BitsPtr is Bits, or nil for a nil pointer.
func BitsPtr(x *float64) any {
	if x == nil {
		return nil
	}
	return Bits(*x)
}

// Raised is the Go answer of a case where Python must raise an exception of this class.
type Raised struct{ Class string }

// Case is one oracle call and the Go value its answer must equal once both pass through
// encoding/json. Floats in Bits form compare by bits, except that any two NaNs are equal (no
// output can show a payload). With Approx, floats in Bits form may differ by up to 1e-12 relative; such
// differences are counted, not failed.
type Case struct {
	Fn     string
	Args   any
	Want   func() any
	Approx bool
}

// Report counts a Run: Mismatches fail the test, Approx counts tolerated float differences and
// MaxULP is the largest of them in units in the last place.
type Report struct {
	Cases, Mismatches, Approx int
	MaxULP                    uint64
}

// Run sends the cases in batches, compares every answer, fails the test on any mismatch (stopping
// after 10) and logs the counts.
func Run(t testing.TB, pool *oracle.Pool, cases []Case) Report {
	t.Helper()
	calls := make([]oracle.BatchCall, len(cases))
	for i, c := range cases {
		calls[i] = oracle.BatchCall{Fn: c.Fn, Args: c.Args}
	}
	res, err := pool.CallMany(context.Background(), calls, 200)
	if err != nil {
		t.Fatal(err)
	}
	rep := Report{Cases: len(cases)}
	for i, r := range res {
		want := cases[i].Want()
		args, _ := json.Marshal(calls[i].Args)
		raised, wantRaise := want.(Raised)
		switch {
		case r.Err != nil:
			var oe *oracle.Error
			if !wantRaise || !errors.As(r.Err, &oe) || oe.Class != raised.Class {
				t.Errorf("case %d %s: python raised %v, go %#v\nargs %s", i, calls[i].Fn, r.Err, want, args)
				rep.Mismatches++
			}
		case wantRaise:
			t.Errorf("case %d %s: go raised %s, python answered %s\nargs %s", i, calls[i].Fn, raised.Class, r.Raw, args)
			rep.Mismatches++
		default:
			ok, approx, diff := compareJSON(want, r.Raw, cases[i].Approx, &rep.MaxULP)
			if !ok {
				t.Errorf("case %d %s mismatch\nargs %s\n%s", i, calls[i].Fn, args, diff)
				rep.Mismatches++
			}
			rep.Approx += approx
		}
		if rep.Mismatches >= 10 {
			t.Fatal("stopping after 10 mismatches")
		}
	}
	t.Logf("%d cases, %d mismatches, %d within the ULP allowance (max %d ULP)", rep.Cases, rep.Mismatches, rep.Approx, rep.MaxULP)
	return rep
}

func compareJSON(goVal any, raw json.RawMessage, approx bool, maxULP *uint64) (bool, int, string) {
	gb, err := json.Marshal(goVal)
	if err != nil {
		return false, 0, err.Error()
	}
	var g, p any
	if err := json.Unmarshal(gb, &g); err != nil {
		return false, 0, err.Error()
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return false, 0, err.Error()
	}
	n := 0
	if equalTree(g, p, approx, &n, maxULP) {
		return true, n, ""
	}
	return false, n, fmt.Sprintf("go  %s\npy  %s", gb, raw)
}

func equalTree(a, b any, approx bool, n *int, maxULP *uint64) bool {
	if x, ok := bitsValue(a); ok {
		if y, ok := bitsValue(b); ok {
			if math.Float64bits(x) == math.Float64bits(y) || math.IsNaN(x) && math.IsNaN(y) {
				return true
			}
			if approx && math.Abs(x-y) <= 1e-12*math.Max(math.Abs(x), math.Abs(y)) {
				*n++
				*maxULP = max(*maxULP, ulps(x, y))
				return true
			}
			return false
		}
	}
	switch av := a.(type) {
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for k, x := range av {
			y, ok := bv[k]
			if !ok || !equalTree(x, y, approx, n, maxULP) {
				return false
			}
		}
		return true
	case []any:
		bv, ok := b.([]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if !equalTree(av[i], bv[i], approx, n, maxULP) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(a, b)
}

func ulps(x, y float64) uint64 {
	a, b := int64(math.Float64bits(x)), int64(math.Float64bits(y))
	if (a < 0) != (b < 0) {
		return math.MaxUint64
	}
	if a > b {
		return uint64(a - b)
	}
	return uint64(b - a)
}

func bitsValue(v any) (float64, bool) {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 1 {
		return 0, false
	}
	s, ok := m["f64"].(string)
	if !ok {
		return 0, false
	}
	u, err := strconv.ParseUint(s, 16, 64)
	if err != nil {
		return 0, false
	}
	return math.Float64frombits(u), true
}

// DateTime is t as an oracle datetime argument: its wall fields, with tz null for a naive value
// (location "naive", pyfmt.Naive), "utc" for UTC and "fixed:±HH:MM[:SS]" for any other offset.
func DateTime(t time.Time) map[string]any {
	m := map[string]any{"y": t.Year(), "mo": int(t.Month()), "d": t.Day(), "h": t.Hour(), "mi": t.Minute(),
		"s": t.Second(), "us": t.Nanosecond() / 1000, "tz": nil}
	switch _, off := t.Zone(); {
	case t.Location().String() == "naive":
	case t.Location() == time.UTC:
		m["tz"] = "utc"
	default:
		sign := '+'
		if off < 0 {
			sign, off = '-', -off
		}
		tz := fmt.Sprintf("fixed:%c%02d:%02d", sign, off/3600, off/60%60)
		if off%60 != 0 {
			tz += fmt.Sprintf(":%02d", off%60)
		}
		m["tz"] = tz
	}
	return m
}
