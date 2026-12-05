//go:build oracle

package pyfmt

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"math/rand/v2"
	"regexp"
	"strings"
	"unicode"
)

func init() {
	registerOracle("Format", genFormatCase)
	registerOracle("FormatSpec", genSpecCase)
	registerOracle("FormatDigits", genDigitCase)
	registerOracle("FormatBracePositions", genBraceCase)
	registerOracle("Escape", genEscapeCase)
}

func genFormatCase(r *rand.Rand, _ int) (string, any, func() (any, error)) {
	g := &fmtGen{r: r}
	args, kwargs := g.arguments()
	tmpl := g.template(args, kwargs)
	for allocatesHuge(tmpl) || goRefusesHuge(tmpl, args, kwargs) {
		tmpl = g.template(args, kwargs)
	}
	return "pyfmt.format",
		map[string]any{"template": tmpl, "args": oracleValue(args), "kwargs": oracleKwargs(kwargs)},
		func() (any, error) { return Format(tmpl, args, kwargs) }
}

const specTypes = "sdbcoxXneEfFgG%rsdfgé "

// genSpecCase formats one value with one spec whose type mostly suits the value.
func genSpecCase(r *rand.Rand, _ int) (string, any, func() (any, error)) {
	g := &fmtGen{r: r}
	v := g.value(0)
	types := "sdbcoxXneEfFgG%"
	switch v.(type) {
	case string:
		types = "sss "
	case float64:
		types = "eEfFgGn% "
	case int, int64, *big.Int, bool:
		types = "dbcoxXneEfFgG% "
	}
	spec := []rune(g.spec(0))
	if r.IntN(4) != 0 {
		if n := len(spec); n > 0 && strings.ContainsRune(specTypes, spec[n-1]) {
			spec = spec[:n-1]
		}
		if t := pickRune(r, types); t != ' ' {
			spec = append(spec, t)
		}
	}
	tmpl := "{0:" + string(spec) + "}"
	if r.IntN(6) == 0 {
		tmpl = "{0!" + string(pickRune(r, "rsa")) + ":" + string(spec) + "}"
	}
	args := []any{v}
	return "pyfmt.format", map[string]any{"template": tmpl, "args": oracleValue(args)},
		func() (any, error) { return Format(tmpl, args, nil) }
}

var braceBases = []string{
	"{0!r:>10} ёж 😀 {name:^7}",
	"Миссия: {mission}\n{{json}} {0[1]:*<5} {1:+,.2f}",
	"{:{}} {} 😀{{}}",
	"{0.a!s:=^9}|{0.b[k]!a}",
}

// genBraceCase inserts '{' or '}' at every position of the base templates, or deletes the rune there.
func genBraceCase(_ *rand.Rand, i int) (string, any, func() (any, error)) {
	var variants []string
	for _, base := range braceBases {
		rs := []rune(base)
		for p := 0; p <= len(rs); p++ {
			for _, c := range "{}" {
				variants = append(variants, string(rs[:p])+string(c)+string(rs[p:]))
			}
			if p < len(rs) {
				variants = append(variants, string(rs[:p])+string(rs[p+1:]))
			}
		}
		variants = append(variants, base)
	}
	tmpl := variants[i%len(variants)]
	args := []any{"é😀", []any{"x", 2.5}, 3}
	if i/len(variants)%2 == 1 {
		args = []any{Namespace{{"a", "ёж"}, {"b", Dict{{"k", []any{"z", nil}}}}}, 1234.5, 7}
	}
	kwargs := map[string]any{"name": "Ёжик", "mission": "{x}"}
	return "pyfmt.format",
		map[string]any{"template": tmpl, "args": oracleValue(args), "kwargs": oracleKwargs(kwargs)},
		func() (any, error) { return Format(tmpl, args, kwargs) }
}

// allocatesHuge reports a digit run that could be a width or precision above maxOutput but
// below the "Too many decimal digits" limit: Python allocates such a field, Go refuses (DV-21).
func allocatesHuge(tmpl string) bool {
	for _, run := range regexp.MustCompile(`[0-9]+`).FindAllString(tmpl, -1) {
		n, ok := new(big.Int).SetString(run, 10)
		if ok && n.Cmp(big.NewInt(maxOutput)) > 0 && n.Cmp(big.NewInt(math.MaxInt64)) < 0 {
			return true
		}
	}
	return false
}

// goRefusesHuge catches widths that a nested replacement field builds at format time.
func goRefusesHuge(tmpl string, args []any, kwargs map[string]any) bool {
	var pe *Error
	_, err := Format(tmpl, args, kwargs)
	return errors.As(err, &pe) && pe.Class == "MemoryError"
}

var ndDigits = func() []rune {
	var out []rune
	for r := rune(0x80); r <= unicode.MaxRune; r++ {
		if unicode.Is(unicode.Nd, r) {
			out = append(out, r)
		}
	}
	return out
}()

// genDigitCase walks every non-ASCII decimal digit as a field index and as a width.
func genDigitCase(r *rand.Rand, i int) (string, any, func() (any, error)) {
	d := ndDigits[i%len(ndDigits)]
	tmpl := "{" + string(d) + "}|{0:" + string(d) + "}|{0:.1" + string(d) + "}"
	if i/len(ndDigits)%2 == 1 {
		tmpl = "{0:" + string(ndDigits[r.IntN(len(ndDigits))]) + string(d) + "}"
	}
	args := []any{"x", 1, 2, 3, 4, 5, 6, 7, 8, 9}
	return "pyfmt.format", map[string]any{"template": tmpl, "args": oracleValue(args)},
		func() (any, error) { return Format(tmpl, args, nil) }
}

func genEscapeCase(r *rand.Rand, _ int) (string, any, func() (any, error)) {
	n := r.IntN(30)
	var b strings.Builder
	for range n {
		switch r.IntN(4) {
		case 0:
			b.WriteByte('{')
		case 1:
			b.WriteByte('}')
		default:
			b.WriteString(randText(r, 3))
		}
	}
	text := b.String()
	return "pyfmt.escape_for_prompt", map[string]any{"text": text},
		func() (any, error) { return EscapeForPrompt(text), nil }
}

var textPool = []rune("aZ09 _-.:!#%+=<>^,'\"\\\t\n\r\x00\x07\x1f\x7f\u0085\u00a0ßİ" +
	"\u0301\u200b\u2028\u3000\ufeffЁжüя日本\U0001f600\U0001f9e0٣३")

func randText(r *rand.Rand, max int) string {
	n := r.IntN(max + 1)
	out := make([]rune, n)
	for i := range out {
		if r.IntN(10) == 0 {
			c := rune(0x20 + r.IntN(0x2ffe0))
			for c >= 0xd800 && c <= 0xdfff {
				c = rune(0x20 + r.IntN(0xd000))
			}
			out[i] = c
		} else {
			out[i] = textPool[r.IntN(len(textPool))]
		}
	}
	return string(out)
}

var (
	kwNames   = []string{"a", "name", "facts_text", "x y", "ключ", "😀", "0x", "-1", "mission", "don't", "\t"}
	attrNames = []string{"a", "b", "facts", "ключ", "x_1", "_", "__", "Upper"}
	keyNames  = []string{"k", "0", "key", "ё", "1 ", "-1", ""}
)

func pickRune(r *rand.Rand, s string) rune {
	rs := []rune(s)
	return rs[r.IntN(len(rs))]
}

type fmtGen struct {
	r       *rand.Rand
	auto    bool
	nargs   int
	kwNames []string
}

func (g *fmtGen) pick(xs []string) string { return xs[g.r.IntN(len(xs))] }

func (g *fmtGen) arguments() ([]any, map[string]any) {
	args := make([]any, g.r.IntN(5))
	for i := range args {
		args[i] = g.value(2)
	}
	kwargs := map[string]any{}
	for range g.r.IntN(5) {
		kwargs[g.pick(kwNames)] = g.value(2)
	}
	return args, kwargs
}

var specialFloats = []float64{0, math.Copysign(0, -1), math.Inf(1), math.Inf(-1), math.NaN(), 0.5, 1.5, 2.5,
	-2.5, 0.125, 1e16, 1e15, 9.999999999999999e15, 1e-4, 1e-5, 123456.789, 1e22, 5e-324, math.MaxFloat64,
	0.1, 1 / 3.0, 2.675, 1e100, 999999.5, 0.0005, 0.00049999}

var specialInts = []int64{0, 1, -1, 7, 10, 42, 255, 256, 1000, 65535, 0x10ffff, 0x110000, -255, 1234567,
	math.MaxInt64, math.MinInt64, 0xe9, 0x1f600}

func (g *fmtGen) value(depth int) any {
	k := g.r.IntN(12)
	if depth <= 0 && k >= 9 {
		k = 0
	}
	switch k {
	case 0, 1:
		return randText(g.r, 12)
	case 2:
		v := specialInts[g.r.IntN(len(specialInts))]
		if v >= 0xd800 && v <= 0xdfff {
			v = 0
		}
		return v
	case 3:
		v := g.r.Int64N(2_000_001) - 1_000_000
		if v >= 0xd800 && v <= 0xdfff {
			v = 1
		}
		return int(v)
	case 4:
		n := new(big.Int).Lsh(big.NewInt(1), uint(64+g.r.IntN(1100)))
		n.Add(n, big.NewInt(g.r.Int64()))
		if g.r.IntN(2) == 0 {
			n.Neg(n)
		}
		return n
	case 5:
		return specialFloats[g.r.IntN(len(specialFloats))]
	case 6:
		return math.Float64frombits(g.r.Uint64())
	case 7:
		return float64(g.r.IntN(2_000_000)-1_000_000) / float64([]int{1, 8, 10, 100, 1000, 3}[g.r.IntN(6)])
	case 8:
		return []any{true, false, nil}[g.r.IntN(3)]
	case 9:
		l := make([]any, g.r.IntN(4))
		for i := range l {
			l[i] = g.value(depth - 1)
		}
		return l
	case 10:
		var d Dict
		for range g.r.IntN(4) {
			d = append(d, Item{g.pick(keyNames), g.value(depth - 1)})
		}
		return dedupDict(d)
	default:
		var ns Namespace
		for range g.r.IntN(4) {
			ns = append(ns, Attr{g.pick(attrNames[:6]), g.value(depth - 1)})
		}
		return dedupNamespace(ns)
	}
}

func dedupDict(d Dict) Dict {
	var out Dict
	for _, it := range d {
		if _, ok := out.lookup(it.Key); !ok {
			out = append(out, it)
		}
	}
	return out
}

func dedupNamespace(ns Namespace) Namespace {
	seen := map[string]bool{}
	var out Namespace
	for _, a := range ns {
		if !seen[a.Name] {
			seen[a.Name] = true
			out = append(out, a)
		}
	}
	return out
}

func (g *fmtGen) template(args []any, kwargs map[string]any) string {
	g.auto, g.nargs, g.kwNames = g.r.IntN(2) == 0, len(args), nil
	for _, k := range kwNames {
		if _, ok := kwargs[k]; ok {
			g.kwNames = append(g.kwNames, k)
		}
	}
	var b strings.Builder
	for range 1 + g.r.IntN(5) {
		switch g.r.IntN(5) {
		case 0:
			b.WriteString(randText(g.r, 6))
		case 1:
			b.WriteString([]string{"{{", "}}", "{{{{", " {{x}} "}[g.r.IntN(4)])
		default:
			b.WriteString(g.field(2))
		}
	}
	s := b.String()
	if g.r.IntN(7) == 0 {
		rs := []rune(s)
		for range 1 + g.r.IntN(2) {
			i := g.r.IntN(len(rs) + 1)
			if g.r.IntN(2) == 0 && i < len(rs) {
				rs = append(rs[:i], rs[i+1:]...)
			} else {
				c := pickRune(g.r, "{}!:[].0")
				rs = append(rs[:i], append([]rune{c}, rs[i:]...)...)
			}
		}
		s = string(rs)
	}
	return s
}

func (g *fmtGen) field(depth int) string {
	var b strings.Builder
	b.WriteByte('{')
	switch k := g.r.IntN(20); {
	case k < 8 && g.auto:
	case k < 8:
		fmt.Fprint(&b, g.r.IntN(max(g.nargs, 1)+1))
	case k < 14 && len(g.kwNames) > 0:
		b.WriteString(g.kwNames[g.r.IntN(len(g.kwNames))])
	case k < 16:
		b.WriteString(g.pick(kwNames))
	case k < 17:
		b.WriteString([]string{"٣", "00", "99999999999999999999", "1x", "३", ""}[g.r.IntN(6)])
	default:
		fmt.Fprint(&b, g.r.IntN(5))
	}
	if g.r.IntN(4) == 0 {
		for range 1 + g.r.IntN(2) {
			switch g.r.IntN(6) {
			case 0, 1:
				b.WriteString("." + g.pick(attrNames))
			case 2, 3:
				b.WriteString("[" + fmt.Sprint(g.r.IntN(4)) + "]")
			case 4:
				b.WriteString("[" + g.pick(keyNames) + "]")
			default:
				b.WriteString([]string{".", "[", "[0", "x", "[]", "[٣]", "[99999999999999999999]", "[a:b]"}[g.r.IntN(8)])
			}
		}
	}
	if g.r.IntN(4) == 0 {
		b.WriteString("!" + string(pickRune(g.r, "rsarsarsaxé я}:")))
	}
	if g.r.IntN(4) != 0 {
		b.WriteString(":" + g.spec(depth))
	}
	b.WriteByte('}')
	return b.String()
}

func (g *fmtGen) spec(depth int) string {
	if depth > 0 && g.r.IntN(10) == 0 {
		if g.r.IntN(2) == 0 {
			return g.field(depth - 1)
		}
		return g.spec(0) + g.field(depth-1)
	}
	if g.r.IntN(12) == 0 {
		return randText(g.r, 4)
	}
	var b strings.Builder
	if g.r.IntN(4) == 0 {
		if g.r.IntN(2) == 0 {
			b.WriteRune(pickRune(g.r, "*0 xé😀_,.={"))
		}
		b.WriteRune(pickRune(g.r, "<>=^"))
	}
	if g.r.IntN(4) == 0 {
		b.WriteRune(pickRune(g.r, "+- "))
	}
	if g.r.IntN(12) == 0 {
		b.WriteByte('z')
	}
	if g.r.IntN(8) == 0 {
		b.WriteByte('#')
	}
	if g.r.IntN(6) == 0 {
		b.WriteByte('0')
	}
	if g.r.IntN(2) == 0 {
		fmt.Fprint(&b, g.r.IntN(25))
	}
	if g.r.IntN(6) == 0 {
		b.WriteString([]string{",", "_", ",_", "_,"}[g.r.IntN(4)])
	}
	if g.r.IntN(3) == 0 {
		b.WriteString("." + []string{fmt.Sprint(g.r.IntN(20)), "", "0", "40", "99999999999999999999", "2147483648"}[g.r.IntN(6)])
	}
	if g.r.IntN(3) != 0 {
		b.WriteRune(pickRune(g.r, specTypes))
	}
	return b.String()
}

// oracleValue encodes a Format argument for the oracle's decode_tags.
func oracleValue(v any) any {
	switch x := v.(type) {
	case float64:
		return map[string]any{"$f64": fmt.Sprintf("%016x", math.Float64bits(x))}
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = oracleValue(e)
		}
		return out
	case Dict:
		o := orderedJSON{}
		for _, it := range x {
			o = append(o, jsonKV{it.Key.(string), oracleValue(it.Value)})
		}
		return o
	case Namespace:
		o := orderedJSON{}
		for _, a := range x {
			o = append(o, jsonKV{a.Name, oracleValue(a.Value)})
		}
		return map[string]any{"$ns": o}
	}
	return v
}

func oracleKwargs(kw map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range kw {
		out[k] = oracleValue(v)
	}
	return out
}

type jsonKV struct {
	k string
	v any
}

type orderedJSON []jsonKV

func (o orderedJSON) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	b.WriteByte('{')
	for i, kv := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, err := json.Marshal(kv.k)
		if err != nil {
			return nil, err
		}
		v, err := json.Marshal(kv.v)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return []byte(b.String()), nil
}
