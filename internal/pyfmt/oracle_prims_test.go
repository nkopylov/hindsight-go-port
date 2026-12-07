//go:build oracle

package pyfmt

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

// primGen draws the inputs of the text, time and number targets.
type primGen struct{ r *rand.Rand }

var primPools = [][]rune{
	[]rune("abcxyzABCXYZ019 _-.,;:'\"!?#$&()[]/\\"),
	[]rune("\t\n\v\f\r\x1c\x1d\x1e\x1f \u0085\u00a0\u1680\u2000\u2005\u200a\u2028\u2029\u202f\u205f\u3000\u200b\u180e\ufeff\x00\x7f"),
	[]rune("привет МИР ёЁ Ωμέγα ΣΟΦΟΣ ςσ άΆ ΐΰ ͅ"),
	[]rune("ßẞÄÖÜäöü İıiI ǅǄǆ ﬀﬁﬃ ŉǰ ᾳᾼ ꭰꭱᏸᏹ ſ \u212a \u212b"),
	[]rune("\u0300\u0301\u0308\u0345\u00ad\u2019\u00b7\u02bc\u05f4\u200d\u034f"),
	[]rune("😀👍🏽🇩🇪𝔄𝔞𐐀𐐨𞤀𞤢"),
}

func (g primGen) rune() rune {
	switch k := g.r.IntN(10); {
	case k < 6:
		p := primPools[g.r.IntN(len(primPools))]
		return p[g.r.IntN(len(p))]
	case k < 8:
		for {
			if c := rune(g.r.IntN(0x10000)); c < 0xD800 || c > 0xDFFF {
				return c
			}
		}
	case k < 9:
		return rune(0x10000 + g.r.IntN(unicode.MaxRune-0x10000+1))
	default:
		return rune(g.r.IntN(0x250))
	}
}

func (g primGen) text() string {
	n := g.r.IntN(24)
	if g.r.IntN(20) == 0 {
		n = g.r.IntN(400)
	}
	var b strings.Builder
	for range n {
		b.WriteRune(g.rune())
	}
	return b.String()
}

func (g primGen) spacey() string {
	var b strings.Builder
	for range g.r.IntN(8) {
		if g.r.IntN(4) == 0 {
			b.WriteRune(g.rune())
		} else {
			p := primPools[1]
			b.WriteRune(p[g.r.IntN(len(p))])
		}
	}
	return b.String()
}

var primZones = []string{"Europe/Berlin", "America/New_York", "Asia/Kolkata", "Asia/Kathmandu", "Australia/Lord_Howe", "UTC"}

// datetime returns a datetime argument of the oracle and the same value in Go; minYear keeps the
// year (and ISO year) at or above it.
func (g primGen) datetime(minYear int) (map[string]any, time.Time) {
	y := 1 + g.r.IntN(9999)
	if g.r.IntN(2) == 0 {
		y = 1970 + g.r.IntN(131)
	}
	y = max(y, minYear)
	mo := 1 + g.r.IntN(12)
	days := time.Date(y, time.Month(mo)+1, 0, 0, 0, 0, 0, time.UTC).Day()
	d, h, mi, s, us := 1+g.r.IntN(days), g.r.IntN(24), g.r.IntN(60), g.r.IntN(60), 0
	if g.r.IntN(2) == 0 {
		us = g.r.IntN(1000000)
		if g.r.IntN(4) == 0 {
			us = g.r.IntN(1000) * 1000
		}
	}
	var spec any
	loc := Naive
	switch k := g.r.IntN(20); {
	case k < 6:
	case k < 10:
		spec, loc = "utc", time.UTC
	case k < 17:
		off := g.r.IntN(2*86400-1) - 86399
		if g.r.IntN(2) == 0 {
			off -= off % 60
		}
		a, sign := off, '+'
		if a < 0 {
			a, sign = -a, '-'
		}
		str := fmt.Sprintf("fixed:%c%02d:%02d", sign, a/3600, a/60%60)
		if a%60 != 0 {
			str += fmt.Sprintf(":%02d", a%60)
		}
		spec, loc = str, time.FixedZone("", off)
	default:
		name := primZones[g.r.IntN(len(primZones))]
		l, err := time.LoadLocation(name)
		if err != nil {
			panic(err)
		}
		y, h = max(1971+g.r.IntN(67), minYear), 12
		d = min(d, time.Date(y, time.Month(mo)+1, 0, 0, 0, 0, 0, time.UTC).Day())
		spec, loc = "zone:"+name, l
	}
	args := map[string]any{"y": y, "mo": mo, "d": d, "h": h, "mi": mi, "s": s, "us": us, "tz": spec}
	return args, time.Date(y, time.Month(mo), d, h, mi, s, us*1000, loc)
}

var primFloats = []float64{math.Inf(1), math.Inf(-1), math.NaN(), math.Copysign(0, -1), 0, math.MaxFloat64,
	-math.MaxFloat64, math.SmallestNonzeroFloat64, 0.5, 1.5, 2.5, -0.5, 1e16, 1e-5, 1e22, 9.5e15}

func (g primGen) float() float64 {
	if g.r.IntN(50) == 0 {
		return primFloats[g.r.IntN(len(primFloats))]
	}
	switch g.r.IntN(5) {
	case 0:
		return math.Float64frombits(g.r.Uint64())
	case 1:
		return float64(g.r.IntN(1<<21)-1<<20) + 0.5
	case 2:
		return float64(g.r.IntN(1<<20)-1<<19) / float64(uint64(1)<<g.r.IntN(12))
	case 3:
		n := g.r.IntN(9)
		return float64((g.r.IntN(200000)-100000)*10+5) / math.Pow10(n+1)
	default:
		return (g.r.Float64() - 0.5) * math.Pow10(g.r.IntN(30)-10)
	}
}

func f64Arg(x float64) map[string]string {
	return map[string]string{"f64": fmt.Sprintf("%016x", math.Float64bits(x))}
}

var strftimeTokens = []string{"%a", "%A", "%b", "%B", "%d", "%f", "%H", "%I", "%j", "%m", "%M", "%p", "%S",
	"%y", "%Y", "%z", "%Z", "%%", "%G", "%V", "-", " ", ":", "T", "w", " UTC", "Дата ", "ß", "😀", "年"}

func init() {
	registerOracle("prims/isspace", func(r *rand.Rand, i int) (string, any, func() (any, error)) {
		s := primGen{r}.spacey()
		return "pyfmt.isspace", map[string]any{"text": s}, func() (any, error) { return IsSpace(s), nil }
	})
	registerOracle("prims/strip", func(r *rand.Rand, i int) (string, any, func() (any, error)) {
		g := primGen{r}
		s := g.spacey() + g.text() + g.spacey()
		side := []string{"both", "left", "right"}[r.IntN(3)]
		args := map[string]any{"text": s, "side": side}
		var chars *string
		if r.IntN(3) == 0 {
			rs := []rune(s)
			var cs []rune
			for range r.IntN(4) {
				if len(rs) > 0 && r.IntN(4) > 0 {
					cs = append(cs, rs[r.IntN(len(rs))])
				} else {
					cs = append(cs, g.rune())
				}
			}
			c := string(cs)
			chars, args["chars"] = &c, c
		}
		return "pyfmt.strip", args, func() (any, error) {
			if chars == nil {
				return map[string]func(string) string{"both": Strip, "left": LStrip, "right": RStrip}[side](s), nil
			}
			return map[string]func(string, string) string{"both": StripChars, "left": LStripChars, "right": RStripChars}[side](s, *chars), nil
		}
	})
	registerOracle("prims/split", func(r *rand.Rand, i int) (string, any, func() (any, error)) {
		g := primGen{r}
		s := g.text() + g.spacey() + g.text()
		return "pyfmt.split", map[string]any{"text": s}, func() (any, error) { return Split(s), nil }
	})
	registerOracle("prims/splitlines", func(r *rand.Rand, i int) (string, any, func() (any, error)) {
		g := primGen{r}
		s := g.text() + g.spacey() + g.text() + g.spacey()
		keep := r.IntN(2) == 0
		return "pyfmt.splitlines", map[string]any{"text": s, "keepends": keep}, func() (any, error) { return SplitLines(s, keep), nil }
	})
	registerOracle("prims/slice", func(r *rand.Rand, i int) (string, any, func() (any, error)) {
		s := primGen{r}.text()
		n := Len(s)
		args := map[string]any{"text": s}
		start, stop := 0, End
		if r.IntN(4) > 0 {
			start = r.IntN(2*n+7) - n - 3
			args["start"] = start
		}
		if r.IntN(4) > 0 {
			stop = r.IntN(2*n+7) - n - 3
			args["stop"] = stop
		}
		return "pyfmt.slice", args, func() (any, error) { return Slice(s, start, stop), nil }
	})
	registerOracle("prims/len", func(r *rand.Rand, i int) (string, any, func() (any, error)) {
		s := primGen{r}.text()
		return "pyfmt.len", map[string]any{"text": s}, func() (any, error) { return Len(s), nil }
	})
	for _, c := range []struct {
		name string
		f    func(string) string
	}{{"lower", Lower}, {"upper", Upper}, {"casefold", CaseFold}} {
		name, f := c.name, c.f
		registerOracle("prims/"+name, func(r *rand.Rand, i int) (string, any, func() (any, error)) {
			s := primGen{r}.text()
			return "pyre." + name, map[string]any{"text": s}, func() (any, error) { return f(s), nil }
		})
	}
	registerOracle("prims/isoformat", func(r *rand.Rand, i int) (string, any, func() (any, error)) {
		g := primGen{r}
		dt, t := g.datetime(1)
		sep := []rune{'T', ' ', g.rune()}[r.IntN(3)]
		ts := []Timespec{TimespecAuto, TimespecHours, TimespecMinutes, TimespecSeconds, TimespecMilliseconds, TimespecMicroseconds}[r.IntN(6)]
		args := map[string]any{"dt": dt, "sep": string(sep), "timespec": string(ts)}
		return "pyfmt.isoformat", args, func() (any, error) { return IsoformatSpec(t, sep, ts), nil }
	})
	registerOracle("prims/strftime", func(r *rand.Rand, i int) (string, any, func() (any, error)) {
		g := primGen{r}
		dt, t := g.datetime(strftimeMinYear())
		var b strings.Builder
		for range 1 + r.IntN(6) {
			b.WriteString(strftimeTokens[r.IntN(len(strftimeTokens))])
		}
		f := b.String()
		local := func() (any, error) { return Strftime(t, f) }
		if strings.Contains(f, "%G") || strings.Contains(f, "%V") {
			return "pyfmt.format", map[string]any{"template": "{0:" + f + "}", "args": []any{map[string]any{"$datetime": dt}}}, local
		}
		return "pyfmt.strftime", map[string]any{"dt": dt, "format": f}, local
	})
	registerOracle("prims/round", func(r *rand.Rand, i int) (string, any, func() (any, error)) {
		x := primGen{r}.float()
		return "pyfmt.round", map[string]any{"x": f64Arg(x), "ndigits": nil}, func() (any, error) {
			v, err := RoundHalfEven(x)
			if err != nil {
				return nil, err
			}
			n, _ := big.NewFloat(v).Int(nil)
			return map[string]any{"repr": n.String(), "f64": nil}, nil
		}
	})
	registerOracle("prims/round_digits", func(r *rand.Rand, i int) (string, any, func() (any, error)) {
		x := primGen{r}.float()
		n := r.IntN(18) - 5
		if r.IntN(4) == 0 {
			n = r.IntN(661) - 330
		}
		return "pyfmt.round", map[string]any{"x": f64Arg(x), "ndigits": n}, func() (any, error) {
			v, err := RoundDigits(x, n)
			if err != nil {
				return nil, err
			}
			return map[string]any{"repr": FloatRepr(v), "f64": fmt.Sprintf("%016x", math.Float64bits(v))}, nil
		}
	})
	registerOracle("prims/float_repr", func(r *rand.Rand, i int) (string, any, func() (any, error)) {
		x := primGen{r}.float()
		return "pyfmt.str_float", map[string]any{"x": f64Arg(x)}, func() (any, error) { return FloatRepr(x), nil }
	})
	registerOracle("prims/repr", func(r *rand.Rand, i int) (string, any, func() (any, error)) {
		v := primGen{r}.value(3)
		return "pyfmt.repr", map[string]any{"value": json.RawMessage(taggedJSON(v))}, func() (any, error) { return Repr(v) }
	})
}

// strftimeMinYear is 1001 when the oracle's libc zero-pads %Y below 1000 (macOS), where only a
// Linux oracle can check those years (H-21).
var strftimeMinYear = sync.OnceValue(func() int {
	pool, err := oracle.Start(oracle.Options{})
	if err != nil {
		panic(err)
	}
	defer pool.Close()
	var info struct {
		PadsYear bool `json:"strftime_pads_year"`
	}
	if err := pool.CallInto(context.Background(), "_ctl.info", nil, &info); err != nil {
		panic(err)
	}
	if info.PadsYear {
		return 1001
	}
	return 1
})

func (g primGen) value(depth int) any {
	k := g.r.IntN(10)
	if depth == 0 {
		k = g.r.IntN(7)
	}
	switch k {
	case 0:
		return nil
	case 1:
		return g.r.IntN(2) == 0
	case 2:
		return int64(g.r.Uint64())
	case 3:
		return int64(g.r.IntN(2001) - 1000)
	case 4:
		return g.float()
	case 5, 6:
		return g.text()
	case 7, 8:
		l := make([]any, g.r.IntN(4))
		for i := range l {
			l[i] = g.value(depth - 1)
		}
		return l
	default:
		d := Dict{}
		seen := map[string]bool{}
		for range g.r.IntN(4) {
			k := g.text()
			if seen[k] || strings.HasPrefix(k, "$") {
				continue
			}
			seen[k] = true
			d = append(d, Item{Key: k, Value: g.value(depth - 1)})
		}
		return d
	}
}

// taggedJSON encodes v for decode_tags: floats as {"$f64": bits}, Dict keys in order.
func taggedJSON(v any) []byte {
	switch x := v.(type) {
	case float64:
		b, _ := json.Marshal(map[string]string{"$f64": fmt.Sprintf("%016x", math.Float64bits(x))})
		return b
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = string(taggedJSON(e))
		}
		return []byte("[" + strings.Join(parts, ",") + "]")
	case Dict:
		parts := make([]string, len(x))
		for i, it := range x {
			k, _ := json.Marshal(it.Key)
			parts[i] = string(k) + ":" + string(taggedJSON(it.Value))
		}
		return []byte("{" + strings.Join(parts, ",") + "}")
	}
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// TestOracleUnicode checks the per-code-point tables against Python for every code point.
func TestOracleUnicode(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	ctx := context.Background()

	var cps []rune
	for c := rune(1); c <= unicode.MaxRune; c++ {
		if c < 0xD800 || c > 0xDFFF {
			cps = append(cps, c)
		}
	}
	probe := func(name, fn string, local func(string) string, seg func(rune) string) {
		const chunk = 4096
		var calls []oracle.BatchCall
		var texts []string
		for lo := 0; lo < len(cps); lo += chunk {
			parts := make([]string, 0, chunk)
			for _, c := range cps[lo:min(lo+chunk, len(cps))] {
				parts = append(parts, seg(c))
			}
			text := strings.Join(parts, "\x00")
			texts = append(texts, text)
			calls = append(calls, oracle.BatchCall{Fn: fn, Args: map[string]any{"text": text}})
		}
		for _, s := range []string{"\x00", "1\x00Σ", "A\x00Σ", "AΣ\x00"} {
			texts = append(texts, s)
			calls = append(calls, oracle.BatchCall{Fn: fn, Args: map[string]any{"text": s}})
		}
		res, err := pool.CallMany(ctx, calls, 4)
		if err != nil {
			t.Fatal(err)
		}
		bad := 0
		for i, r := range res {
			var want string
			if r.Err != nil || json.Unmarshal(r.Raw, &want) != nil {
				t.Fatalf("%s chunk %d: %v", name, i, r.Err)
			}
			if got := local(texts[i]); got != want {
				w, gt := strings.Split(want, "\x00"), strings.Split(got, "\x00")
				for j := range min(len(w), len(gt)) {
					if w[j] != gt[j] {
						bad++
						if bad <= 10 {
							t.Errorf("%s: segment %q: python %q, go %q", name, strings.Split(texts[i], "\x00")[j], w[j], gt[j])
						}
					}
				}
				if len(w) != len(gt) {
					bad++
					t.Errorf("%s chunk %d: %d segments, go %d", name, i, len(w), len(gt))
				}
			}
		}
		t.Logf("target unicode/%s: %d cases, %d mismatches", name, len(cps)+4, bad)
	}
	self := func(c rune) string { return string(c) }
	probe("lower", "pyre.lower", Lower, self)
	probe("upper", "pyre.upper", Upper, self)
	probe("casefold", "pyre.casefold", CaseFold, self)
	probe("title", "pyfmt.title", Title, self)
	probe("title_after_cased", "pyfmt.title", Title, func(c rune) string { return "a" + string(c) + "Σ" })
	probe("title_after_uncased", "pyfmt.title", Title, func(c rune) string { return "1" + string(c) + "aB" })
	probe("capitalize", "pyfmt.capitalize", Capitalize, func(c rune) string { return string(c) + "AΣ" + string(c) })
	probe("sigma_after_digit", "pyre.lower", Lower, func(c rune) string { return "1" + string(c) + "Σ" })
	probe("sigma_after_letter", "pyre.lower", Lower, func(c rune) string { return "A" + string(c) + "Σ" })
	probe("sigma_before", "pyre.lower", Lower, func(c rune) string { return "AΣ" + string(c) })

	var calls []oracle.BatchCall
	var starts []int
	all := append([]rune{0}, cps...)
	for lo := 0; lo < len(all); lo += 4096 {
		calls = append(calls, oracle.BatchCall{Fn: "pyfmt.char_props", Args: map[string]any{"text": string(all[lo:min(lo+4096, len(all))])}})
		starts = append(starts, lo)
	}
	res, err := pool.CallMany(ctx, calls, 4)
	if err != nil {
		t.Fatal(err)
	}
	badSpace, badPrint := 0, 0
	for i, r := range res {
		var props []string
		if r.Err != nil || json.Unmarshal(r.Raw, &props) != nil {
			t.Fatalf("char_props chunk %d: %v", i, r.Err)
		}
		for j, p := range props {
			c := all[starts[i]+j]
			if isSpaceRune(c) != strings.Contains(p, "s") {
				badSpace++
				t.Errorf("U+%04X: isspace python %v", c, strings.Contains(p, "s"))
			}
			if unicode.IsPrint(c) != strings.Contains(p, "p") {
				badPrint++
				if badPrint <= 10 {
					t.Errorf("U+%04X: isprintable python %v", c, strings.Contains(p, "p"))
				}
			}
		}
	}
	t.Logf("target unicode/isspace: %d cases, %d mismatches", len(all), badSpace)
	t.Logf("target unicode/isprintable: %d cases, %d mismatches", len(all), badPrint)
}
