//go:build oracle

package pyjson

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"math/rand/v2"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

// oracleCase is one generated case: the oracle call, the local answer, and the mode it counts under.
type oracleCase struct {
	fn     string
	args   map[string]any
	mode   string
	extras []string
	local  func() (any, error)
	// errClassOnly compares only the exception class (Python codec messages are not ported).
	errClassOnly map[string]bool
}

func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	targets := []struct {
		name string
		gen  func(r *rand.Rand, i int) oracleCase
	}{
		{"Dumps", genDumps},
		{"Loads", genLoadsText},
		{"LoadsBytes", genLoadsBytes},
		{"Jiter", genJiter},
	}
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			r, n := oracletest.Rand(t), oracletest.N()
			cases := make([]oracleCase, n)
			calls := make([]oracle.BatchCall, n)
			for i := range n {
				cases[i] = tg.gen(r, i)
				calls[i] = oracle.BatchCall{Fn: cases[i].fn, Args: cases[i].args}
			}
			res, err := pool.CallMany(context.Background(), calls, 250)
			if err != nil {
				t.Fatalf("oracle: %v", err)
			}
			mismatches := 0
			modes, extras, outcomes := map[string]int{}, map[string]int{}, map[string]int{}
			for i, want := range res {
				modes[cases[i].mode]++
				for _, x := range cases[i].extras {
					extras[x]++
				}
				if want.Err != nil {
					outcomes[want.Err.Class]++
				} else {
					outcomes["ok"]++
				}
				got, gotErr := cases[i].local()
				if msg := compare(want, got, gotErr, cases[i].errClassOnly); msg != "" {
					mismatches++
					if mismatches <= 20 {
						a, _ := json.Marshal(calls[i].Args)
						t.Errorf("case %d mode %s %s(%.600s): %s", i, cases[i].mode, calls[i].Fn, a, msg)
					}
				}
			}
			t.Logf("target %s: %d cases, %d mismatches; python outcomes %s", tg.name, n, mismatches, summary(outcomes))
			t.Logf("target %s modes: %s; extras: %s", tg.name, summary(modes), summary(extras))
		})
	}
}

func compare(want oracle.Result, got any, gotErr error, classOnly map[string]bool) string {
	if want.Err != nil {
		class, msg := errParts(gotErr)
		if class == "" {
			return fmt.Sprintf("python raised %s: %s; go returned %v (err %v)", want.Err.Class, want.Err.Msg, got, gotErr)
		}
		if class != want.Err.Class || (!classOnly[class] && msg != want.Err.Msg) {
			return fmt.Sprintf("python %s: %q; go %s: %q", want.Err.Class, want.Err.Msg, class, msg)
		}
		return ""
	}
	if gotErr != nil {
		return fmt.Sprintf("python returned %.300s; go error %v", want.Raw, gotErr)
	}
	gotRaw, err := json.Marshal(got)
	if err != nil {
		return fmt.Sprintf("marshal local answer: %v", err)
	}
	var w any
	if err := json.Unmarshal(want.Raw, &w); err != nil {
		return fmt.Sprintf("bad oracle result: %v", err)
	}
	if string(mustMarshal(w)) != string(gotRaw) {
		return fmt.Sprintf("\npython %.800q\n    go %.800q", mustMarshal(w), gotRaw)
	}
	return ""
}

func mustMarshal(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func errParts(err error) (class, msg string) {
	var de *DecodeError
	if errors.As(err, &de) {
		return "JSONDecodeError", de.Error()
	}
	var pe *Error
	if errors.As(err, &pe) {
		return pe.Class, pe.Msg
	}
	return "", ""
}

func summary(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, m[k])
	}
	return strings.Join(parts, " ")
}

// ---- value trees ---------------------------------------------------------------------------

type treeGen struct {
	r      *rand.Rand
	budget int
	extra  bool // datetime and UUID leaves
}

func (g *treeGen) value(depth int) any {
	g.budget--
	if depth < 6 && g.budget > 0 && g.r.IntN(3) == 0 {
		n := g.r.IntN(6)
		if g.r.IntN(2) == 0 {
			l := make([]any, n)
			for i := range l {
				l[i] = g.value(depth + 1)
			}
			return l
		}
		m := NewOrderedMap()
		for range n {
			m.Set(g.key(), g.value(depth+1))
		}
		return m
	}
	switch k := g.r.IntN(12); {
	case k == 0:
		return nil
	case k == 1:
		return g.r.IntN(2) == 0
	case k <= 3:
		return g.int()
	case k <= 6:
		return g.float()
	case k == 7 && g.extra:
		if g.r.IntN(2) == 0 {
			return g.datetime()
		}
		var u uuid.UUID
		binary.BigEndian.PutUint64(u[:8], g.r.Uint64())
		binary.BigEndian.PutUint64(u[8:], g.r.Uint64())
		return u
	default:
		return randString(g.r, g.r.IntN(12))
	}
}

func (g *treeGen) key() string {
	for {
		k := randString(g.r, g.r.IntN(6))
		if g.r.IntN(4) == 0 {
			k = string(rune('a' + g.r.IntN(4)))
		}
		if !strings.HasPrefix(k, "$") {
			return k
		}
	}
}

func (g *treeGen) int() any {
	switch g.r.IntN(5) {
	case 0:
		return int64(g.r.IntN(201) - 100)
	case 1:
		buf := make([]byte, 8+g.r.IntN(25))
		for i := range buf {
			buf[i] = byte(g.r.Uint32())
		}
		b := new(big.Int).SetBytes(buf)
		if g.r.IntN(2) == 0 {
			b.Neg(b)
		}
		return b
	default:
		return int64(g.r.Uint64())
	}
}

func (g *treeGen) float() float64 {
	switch g.r.IntN(8) {
	case 0:
		return float64(g.r.IntN(2001)-1000) * math.Pow10(g.r.IntN(41)-20)
	case 1:
		return []float64{0, math.Copysign(0, -1), math.NaN(), math.Inf(1), math.Inf(-1), 1e16, 1e15, 9999999999999998, 1e-4, 1e-5, 5e-324, math.MaxFloat64}[g.r.IntN(12)]
	case 2:
		return float64(int64(g.r.Uint64())) / float64(uint64(1)<<g.r.IntN(64))
	default:
		return math.Float64frombits(g.r.Uint64())
	}
}

func (g *treeGen) datetime() time.Time {
	offs := []int{0, 3600, -5 * 3600, 5*3600 + 30*60, -(9*3600 + 30*60 + 15), 14 * 3600}
	loc := time.FixedZone("", offs[g.r.IntN(len(offs))])
	us := 0
	if g.r.IntN(2) == 0 {
		us = g.r.IntN(1000000)
	}
	return time.Date(1+g.r.IntN(9999), time.Month(1+g.r.IntN(12)), 1+g.r.IntN(28), g.r.IntN(24), g.r.IntN(60), g.r.IntN(60), us*1000, loc)
}

var runePools = [][2]rune{
	{0x20, 0x7e}, {0x20, 0x7e}, {0x20, 0x7e}, {0x00, 0x1f}, {0x7f, 0xff}, {0x400, 0x4ff}, {0x4e00, 0x9fff},
	{0x2028, 0x2029}, {0x300, 0x36f}, {0xe000, 0xfffd}, {0xfeff, 0xffff}, {0x1f600, 0x1f64f}, {0x10000, 0x10ffff},
}

func randRune(r *rand.Rand) rune {
	if r.IntN(10) == 0 {
		return []rune{'"', '\\', '/', '<', '>', '&', '\n', '\t'}[r.IntN(8)]
	}
	p := runePools[r.IntN(len(runePools))]
	return p[0] + rune(r.IntN(int(p[1]-p[0]+1)))
}

func randString(r *rand.Rand, n int) string {
	var sb strings.Builder
	for range n {
		sb.WriteRune(randRune(r))
	}
	return sb.String()
}

// wire encodes a tree for the oracle's decode_tags (tags=true) without using pyjson.
func wire(v any) any {
	switch x := v.(type) {
	case float64:
		return map[string]string{"$f64": fmt.Sprintf("%016x", math.Float64bits(x))}
	case time.Time:
		_, off := x.Zone()
		sign := "+"
		if off < 0 {
			sign, off = "-", -off
		}
		return map[string]any{"$datetime": map[string]any{
			"y": x.Year(), "mo": int(x.Month()), "d": x.Day(), "h": x.Hour(), "mi": x.Minute(), "s": x.Second(),
			"us": x.Nanosecond() / 1000, "tz": fmt.Sprintf("fixed:%s%02d:%02d:%02d", sign, off/3600, off/60%60, off%60),
		}}
	case uuid.UUID:
		return map[string]string{"$uuid": x.String()}
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = wire(e)
		}
		return out
	case *OrderedMap:
		var sb strings.Builder
		sb.WriteByte('{')
		for i, k := range x.Keys() {
			if i > 0 {
				sb.WriteByte(',')
			}
			e, _ := x.Get(k)
			sb.Write(mustMarshal(k))
			sb.WriteByte(':')
			sb.Write(mustMarshal(wire(e)))
		}
		sb.WriteByte('}')
		return json.RawMessage(sb.String())
	default:
		return v
	}
}

// ---- Dumps ---------------------------------------------------------------------------------

func genDumps(r *rand.Rand, i int) oracleCase {
	g := &treeGen{r: r, budget: 1 + r.IntN(40), extra: r.IntN(4) == 0}
	v := g.value(0)
	args := map[string]any{"value": wire(v), "tags": true}
	var o Options
	mode := []string{"default-seps"}
	if i%2 == 1 {
		o.Separators = &[2]string{",", ":"}
		args["separators"] = []string{",", ":"}
		mode[0] = "compact"
	}
	switch (i / 2) % 3 {
	case 0:
		mode = append(mode, "no-indent")
	case 1:
		o.Indent = Spaces(1)
		args["indent"] = 1
		mode = append(mode, "indent1")
	case 2:
		o.Indent = Spaces(2)
		args["indent"] = 2
		mode = append(mode, "indent2")
	}
	o.EnsureASCII = (i/6)%2 == 0
	args["ensure_ascii"] = o.EnsureASCII
	mode = append(mode, fmt.Sprintf("ascii=%t", o.EnsureASCII))
	var extras []string
	if r.IntN(16) == 0 {
		ind := []string{"\t", "", "--"}[r.IntN(3)]
		o.Indent = &ind
		args["indent"] = ind
		extras = append(extras, "indent-str")
	}
	if r.IntN(8) == 0 {
		o.SortKeys = true
		args["sort_keys"] = true
		extras = append(extras, "sort_keys")
	}
	if g.extra && r.IntN(8) != 0 {
		o.DefaultStr = true
		args["default_str"] = true
		extras = append(extras, "default_str")
	}
	return oracleCase{
		fn: "pyjson.dumps", args: args, mode: strings.Join(mode, ","), extras: extras,
		local: func() (any, error) { return Dumps(v, o) },
	}
}

// ---- Loads ---------------------------------------------------------------------------------

type textGen struct{ r *rand.Rand }

func (tg textGen) ws(sb *strings.Builder) {
	if tg.r.IntN(3) == 0 {
		for range tg.r.IntN(3) + 1 {
			sb.WriteByte(" \t\n\r"[tg.r.IntN(4)])
		}
	}
}

func (tg textGen) hex4(sb *strings.Builder, u rune) {
	h := fmt.Sprintf("%04x", u)
	if tg.r.IntN(2) == 0 {
		h = strings.ToUpper(h)
	}
	sb.WriteString(`\u` + h)
}

func (tg textGen) str(sb *strings.Builder, s string) {
	r := tg.r
	sb.WriteByte('"')
	for _, c := range s {
		if r.IntN(40) == 0 {
			tg.hex4(sb, rune(0xd800+r.IntN(0x800)))
		}
		short := map[rune]string{'"': `\"`, '\\': `\\`, '\b': `\b`, '\f': `\f`, '\n': `\n`, '\r': `\r`, '\t': `\t`, '/': `\/`}[c]
		switch {
		case c < 0x20 || c == '"' || c == '\\' || (r.IntN(8) == 0 && (short != "" || c > 0x7e)):
			if short != "" && r.IntN(3) != 0 {
				sb.WriteString(short)
			} else if c > 0xffff {
				hi, lo := utf16.EncodeRune(c)
				tg.hex4(sb, hi)
				tg.hex4(sb, lo)
			} else {
				tg.hex4(sb, c)
			}
		default:
			sb.WriteRune(c)
		}
	}
	sb.WriteByte('"')
}

func (tg textGen) num(sb *strings.Builder, v any) {
	r := tg.r
	switch x := v.(type) {
	case int64:
		if x == 0 && r.IntN(2) == 0 {
			sb.WriteString("-0")
			return
		}
		sb.WriteString(strconv.FormatInt(x, 10))
	case *big.Int:
		sb.WriteString(x.String())
	case float64:
		switch {
		case math.IsNaN(x):
			sb.WriteString("NaN")
		case math.IsInf(x, 1):
			sb.WriteString([]string{"Infinity", "1e400", "9E+999"}[r.IntN(3)])
		case math.IsInf(x, -1):
			sb.WriteString([]string{"-Infinity", "-1e400"}[r.IntN(2)])
		default:
			s := strconv.FormatFloat(x, "geE"[r.IntN(3)], []int{-1, -1, 3, 25}[r.IntN(4)], 64)
			if r.IntN(4) == 0 {
				s = strings.Replace(s, "e+", "e", 1)
			}
			sb.WriteString(s)
		}
	}
}

func (tg textGen) write(sb *strings.Builder, v any) {
	tg.ws(sb)
	switch x := v.(type) {
	case nil:
		sb.WriteString("null")
	case bool:
		sb.WriteString(strconv.FormatBool(x))
	case string:
		tg.str(sb, x)
	case []any:
		sb.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				tg.ws(sb)
				sb.WriteByte(',')
			}
			tg.write(sb, e)
		}
		tg.ws(sb)
		sb.WriteByte(']')
	case *OrderedMap:
		sb.WriteByte('{')
		keys := x.Keys()
		if len(keys) > 1 && tg.r.IntN(4) == 0 {
			keys = append(keys, keys[tg.r.IntN(len(keys))])
		}
		for i, k := range keys {
			if i > 0 {
				tg.ws(sb)
				sb.WriteByte(',')
			}
			tg.ws(sb)
			tg.str(sb, k)
			tg.ws(sb)
			sb.WriteByte(':')
			e, _ := x.Get(k)
			tg.write(sb, e)
		}
		tg.ws(sb)
		sb.WriteByte('}')
	default:
		tg.num(sb, v)
	}
	tg.ws(sb)
}

const mutationChars = "{}[],:\"\\ \t\n0123456789aeE.-+NIntfu/"

func mutate(r *rand.Rand, s string) string {
	rs := []rune(s)
	for range 1 + r.IntN(3) {
		p := r.IntN(len(rs) + 1)
		c := rune(mutationChars[r.IntN(len(mutationChars))])
		if r.IntN(6) == 0 {
			c = randRune(r)
		}
		switch r.IntN(4) {
		case 0:
			if p < len(rs) {
				rs = append(rs[:p], rs[p+1:]...)
			}
		case 1:
			rs = append(rs[:p], append([]rune{c}, rs[p:]...)...)
		case 2:
			if p < len(rs) {
				rs[p] = c
			}
		case 3:
			rs = rs[:p]
		}
	}
	return string(rs)
}

func genText(r *rand.Rand) (string, []string) {
	g := &treeGen{r: r, budget: 1 + r.IntN(30)}
	var sb strings.Builder
	textGen{r}.write(&sb, g.value(0))
	s := sb.String()
	var extras []string
	if strings.Contains(strings.ToLower(s), `\ud`) {
		extras = append(extras, "surrogate-escape")
	}
	if r.IntN(10) < 3 {
		s = mutate(r, s)
		extras = append(extras, "mutated")
	}
	return s, extras
}

type loaded struct {
	ASCII  string `json:"ascii"`
	RawHex string `json:"raw_hex"`
}

func reencode(v any, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	a, err := Dumps(v, Options{EnsureASCII: true})
	if err != nil {
		return nil, err
	}
	raw, err := Dumps(v, Options{})
	if err != nil {
		return nil, err
	}
	return loaded{a, hex.EncodeToString([]byte(raw))}, nil
}

// genJiter is mostly broken JSON; texts that are not valid UTF-8 (surrogatepass) cannot be a query string.
func genJiter(r *rand.Rand, _ int) oracleCase {
	s, extras := genText(r)
	for range r.IntN(4) {
		s = mutate(r, s)
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "?")
	}
	return oracleCase{
		fn: "pyjson.jiter_error", args: map[string]any{"text": s}, mode: "str", extras: extras,
		local: func() (any, error) { return map[string]any{"error": JiterError(s)}, nil },
	}
}

func genLoadsText(r *rand.Rand, _ int) oracleCase {
	s, extras := genText(r)
	return oracleCase{
		fn: "pyjson.loads", args: map[string]any{"text": s}, mode: "str", extras: extras,
		local: func() (any, error) { return reencode(LoadsString(s)) },
	}
}

func encodeAs(r *rand.Rand, s, enc string) []byte {
	var out []byte
	switch enc {
	case "utf-8":
		out = []byte(s)
	case "utf-8-sig":
		out = append([]byte("\xef\xbb\xbf"), s...)
	case "utf-16-le", "utf-16-be", "utf-16":
		be := enc == "utf-16-be" || (enc == "utf-16" && r.IntN(2) == 0)
		units := utf16.Encode([]rune(s))
		if enc == "utf-16" {
			units = append([]uint16{0xfeff}, units...)
		}
		for _, u := range units {
			if be {
				out = binary.BigEndian.AppendUint16(out, u)
			} else {
				out = binary.LittleEndian.AppendUint16(out, u)
			}
		}
	default:
		be := enc == "utf-32-be" || (enc == "utf-32" && r.IntN(2) == 0)
		rs := []rune(s)
		if enc == "utf-32" {
			rs = append([]rune{0xfeff}, rs...)
		}
		for _, c := range rs {
			if be {
				out = binary.BigEndian.AppendUint32(out, uint32(c))
			} else {
				out = binary.LittleEndian.AppendUint32(out, uint32(c))
			}
		}
	}
	return out
}

var corruptions = [][]byte{
	{0xed, 0xa0, 0x80}, {0xed, 0xbf, 0xbf}, {0xed, 0xa0}, {0xff}, {0xc0, 0xaf}, {0xf4, 0x90, 0x80, 0x80}, {0xe2, 0x82},
	{0x00}, {0x00, 0xd8}, {0xd8, 0x00}, {0x00, 0xdc}, {0x00, 0xd8, 0x00, 0x00}, {0x00, 0x00, 0x11, 0x00}, {0x22},
}

func genLoadsBytes(r *rand.Rand, _ int) oracleCase {
	encs := []string{"utf-8", "utf-8", "utf-8", "utf-8-sig", "utf-16", "utf-16-le", "utf-16-be", "utf-32", "utf-32-le", "utf-32-be"}
	enc := encs[r.IntN(len(encs))]
	text, extras := genText(r)
	b := encodeAs(r, text, enc)
	if r.IntN(4) == 0 {
		extras = append(extras, "corrupted")
		for range 1 + r.IntN(2) {
			p := r.IntN(len(b) + 1)
			if r.IntN(5) == 0 {
				b = b[:p]
				continue
			}
			c := corruptions[r.IntN(len(corruptions))]
			b = append(b[:p:p], append(append([]byte{}, c...), b[p:]...)...)
		}
	}
	return oracleCase{
		fn: "pyjson.loads", args: map[string]any{"hex": hex.EncodeToString(b)}, mode: enc, extras: extras,
		local:        func() (any, error) { return reencode(Loads(b)) },
		errClassOnly: map[string]bool{"UnicodeDecodeError": true},
	}
}
