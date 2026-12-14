//go:build oracle

package tools

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"math/big"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func pick[T any](r *rand.Rand, l []T) T { return l[r.IntN(len(l))] }

var (
	encWords = []string{"", "x", "Привет", "—", "🧠", "a\"b", "back\\slash", "line\nbreak", "tab\t", "\x00\x1f\x7f",
		"<script>&amp;</script>", "  ", "é", "日本語", "status", "error", "results", "based_on", "1e+20", "NaN",
		"\ufeff", "\U0001F600x", "operation_id", " "}
	encFloats = []float64{0, math.Copysign(0, -1), 1, -1, 0.1, 0.30000000000000004, 1e20, 1e16, 1e15, 9999999999999998,
		123456789012345680, 1e-4, 1e-5, 1e-7, 1.5e-10, 2.5, 1e100, 5e-324, math.MaxFloat64, 1.0 / 3, 100, 1e21, 12345.678,
		math.NaN(), math.Inf(1), math.Inf(-1)}
	encOffsets = []int{0, 0, 0, 3600, -8 * 3600, 5*3600 + 30*60, -(3*3600 + 30*60), 14 * 3600, -12 * 3600, 45, -5*3600 - 1}
)

func randFloat(r *rand.Rand, finite bool) float64 {
	for {
		var f float64
		switch r.IntN(4) {
		case 0:
			f = pick(r, encFloats)
		case 1:
			f = math.Float64frombits(r.Uint64())
		case 2:
			f = (r.Float64() - 0.5) * math.Pow(10, float64(r.IntN(40)-20))
		default:
			f = float64(r.IntN(2000)-1000) / float64(1+r.IntN(64))
		}
		if !finite || (!math.IsNaN(f) && !math.IsInf(f, 0)) {
			return f
		}
	}
}

func randTime(r *rand.Rand) time.Time {
	sec := r.Int64N(253402300799-(-62135596800)) - 62135596800
	if r.IntN(3) > 0 {
		sec = 1700000000 + r.Int64N(100000000)
	}
	ns := 0
	if r.IntN(2) == 0 {
		ns = r.IntN(1000000) * 1000
	}
	t := time.Unix(sec, int64(ns)).In(time.FixedZone("", pick(r, encOffsets)))
	if t.Year() < 1 || t.Year() > 9999 {
		return time.Date(2024, 1, 15, 10, 30, 0, 0, time.UTC)
	}
	return t
}

func randValue(r *rand.Rand, depth int, finite bool) any {
	n := 9
	if depth >= 4 {
		n = 7
	}
	switch r.IntN(n) {
	case 0:
		return nil
	case 1:
		return r.IntN(2) == 0
	case 2:
		switch r.IntN(4) {
		case 0:
			return new(big.Int).Lsh(big.NewInt(int64(r.IntN(9)+1)), uint(64+r.IntN(80)))
		case 1:
			return int64(r.Uint64())
		}
		return int64(r.IntN(2001) - 1000)
	case 3:
		return randFloat(r, finite)
	case 4:
		if r.IntN(2) == 0 {
			return pick(r, encWords)
		}
		var b strings.Builder
		for range r.IntN(6) {
			b.WriteString(pick(r, encWords))
		}
		return b.String()
	case 5:
		return randTime(r)
	case 6:
		var u uuid.UUID
		for i := range u {
			u[i] = byte(r.IntN(256))
		}
		return u
	case 7:
		l := make([]any, r.IntN(4))
		for i := range l {
			l[i] = randValue(r, depth+1, finite)
		}
		return l
	}
	return randDict(r, depth+1, finite)
}

func randDict(r *rand.Rand, depth int, finite bool) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for range r.IntN(5) {
		k := pick(r, encWords)
		if r.IntN(3) == 0 {
			k += fmt.Sprint(r.IntN(10))
		}
		m.Set(k, randValue(r, depth, finite))
	}
	return m
}

func pyIsoformat(t time.Time) string {
	s := t.Format("2006-01-02T15:04:05")
	if us := t.Nanosecond() / 1000; us != 0 {
		s += fmt.Sprintf(".%06d", us)
	}
	_, off := t.Zone()
	sign := '+'
	if off < 0 {
		sign, off = '-', -off
	}
	s += fmt.Sprintf("%c%02d:%02d", sign, off/3600, off/60%60)
	if off%60 != 0 {
		s += fmt.Sprintf(":%02d", off%60)
	}
	return s
}

func tagged(v any) any {
	one := func(k string, x any) *pyjson.OrderedMap {
		m := pyjson.NewOrderedMap()
		m.Set(k, x)
		return m
	}
	switch x := v.(type) {
	case time.Time:
		return one("$dt", pyIsoformat(x))
	case uuid.UUID:
		return one("$uuid", x.String())
	case float64:
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], math.Float64bits(x))
		return one("$f", hex.EncodeToString(b[:]))
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = tagged(e)
		}
		return out
	case *pyjson.OrderedMap:
		out := pyjson.NewOrderedMap()
		for k, e := range x.All() {
			out.Set(k, tagged(e))
		}
		return out
	}
	return v
}

type encArgs struct{ m *pyjson.OrderedMap }

func (a encArgs) MarshalJSON() ([]byte, error) {
	s, err := pyjson.Dumps(a.m, pyjson.Options{})
	return []byte(s), err
}

type encCase struct {
	fn    string
	value any
	args  *pyjson.OrderedMap
	run   func() (string, error)
}

func genEnc(r *rand.Rand, fn string) encCase {
	finite := fn == "mcpencode.text" || r.IntN(10) > 0
	var v any = randDict(r, 0, finite)
	if fn != "mcpencode.structured" && r.IntN(8) == 0 {
		v = randValue(r, 1, finite)
	}
	args := pyjson.NewOrderedMap()
	args.Set("value", tagged(v))
	c := encCase{fn: fn, value: v, args: args}
	switch fn {
	case "mcpencode.text":
		indent := r.IntN(2) == 0
		args.Set("indent", indent)
		c.run = func() (string, error) { return TextJSON(v, indent) }
	case "mcpencode.structured":
		c.run = func() (string, error) { b, err := StructuredJSON(v); return string(b), err }
	case "mcpencode.model_json":
		c.run = func() (string, error) { b, err := ModelJSON(v); return string(b), err }
	case "mcpencode.reflect_text":
		c.run = func() (string, error) { return ReflectText(v, nil) }
	}
	return c
}

// TestOracleEncode checks the four result encoders byte for byte against the reference on
// random nested values.
func TestOracleEncode(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	for _, fn := range []string{"mcpencode.text", "mcpencode.structured", "mcpencode.model_json", "mcpencode.reflect_text"} {
		t.Run(strings.TrimPrefix(fn, "mcpencode."), func(t *testing.T) {
			r, n := oracletest.Rand(t), oracletest.N()
			const chunk = 20000
			mismatches, errs := 0, 0
			for done := 0; done < n; done += chunk {
				cases := make([]encCase, min(chunk, n-done))
				calls := make([]oracle.BatchCall, len(cases))
				for i := range cases {
					cases[i] = genEnc(r, fn)
					calls[i] = oracle.BatchCall{Fn: fn, Args: encArgs{cases[i].args}}
				}
				res, err := pool.CallMany(context.Background(), calls, 100)
				if err != nil {
					t.Fatal(err)
				}
				for i, py := range res {
					if py.Err != nil {
						t.Fatalf("case %d: oracle %v", done+i, py.Err)
					}
					out, err := pyjson.Loads(py.Raw)
					if err != nil {
						t.Fatal(err)
					}
					m := out.(*pyjson.OrderedMap)
					var want string
					if ok, has := m.Get("ok"); has {
						want = "ok " + ok.(string)
					} else {
						e, _ := m.Get("error")
						l := e.([]any)
						want = "error " + l[1].(string)
						errs++
					}
					got, gerr := cases[i].run()
					g := "ok " + got
					if gerr != nil {
						g = "error " + gerr.Error()
					}
					if g != want {
						mismatches++
						if mismatches <= 8 {
							args, _ := pyjson.Dumps(cases[i].args, pyjson.Options{})
							t.Errorf("case %d\nargs   %.1500s\npython %q\ngo     %q", done+i, args, want, g)
						}
					}
				}
			}
			t.Logf("%d cases, %d mismatches, %d reference errors", n, mismatches, errs)
		})
	}
}
