//go:build oracle

package args

import (
	"context"
	"encoding/json"
	"math"
	"math/big"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var negZero = math.Copysign(0, -1)

func pick[T any](r *rand.Rand, l []T) T { return l[r.IntN(len(l))] }

var (
	words = []string{"", "x", " ", "a", "b", "tag", "Привет", "—", "🧠", "any", "all", "any_strict", "all_strict", "exact",
		"ANY", "low", "mid", "high", "LOW", "full", "delta", "world", "experience", "observation", "fuzzy", "general",
		"0 3 * * *", " 0 3 * * 0 ", "* * * * *", "*/5 * * * * *", "0 0 1 1 * 2030", "61 * * * *", "bad cron", "@daily",
		"@hourly", "   ", "\t", "null", "true", "7", "1_000", "root", "default", "explanation"}
	jsonStrings = []string{`["a","b"]`, `[]`, `{}`, `{"k":"v"}`, `{"k":1}`, `[1]`, `["x"]`, ` ["a"] `, `not-json`, `"str"`,
		`null`, `[NaN]`, `{"a": Infinity}`, `[{"tags":["a"]}]`, `{"tags":["a"],"match":"all"}`, `{"refresh_cron":"0 3 * * *"}`,
		`{"mode":"delta","budget":"high"}`, `[`, `{"k":"v",}`, `1`, `[["a"]]`, `{"k":{"n":[1,2.5,null]}}`, `[1e400]`,
		`{"min_semantic": 0.3}`, `{"start":"2024-01-01"}`}
	crons     = []string{"0 3 * * *", " 0 3 * * 0 ", "* * * * *", "*/5 * * * * *", "0 0 1 1 * 2030", "61 * * * *", "bad cron", "@daily", "@hourly", "", "   ", "H * * * *", "0 3 * * MON-FRI", "0 3 L * *", "1,2-5/2 * * * *"}
	boolWords = []string{"true", "false", "yes", "no", "on", "off", "t", "f", "y", "n", "1", "0"}
	extraKeys = []string{"explanation", "reasoning", "bank_id", "foo", "Tags", "limit"}
)

func randCase(r *rand.Rand, s string) string {
	b := []byte(s)
	for i := range b {
		if r.IntN(2) == 0 && b[i] >= 'a' && b[i] <= 'z' {
			b[i] -= 'a' - 'A'
		}
	}
	return string(b)
}

var spaces = []string{"", "", "", " ", "\t", "\n", "\r", "\v", "\f", " ", "\u0085", " ", "　", " ", " ",
	"\u200b", "\u180e", "\ufeff", "\x1c", "\x1f", "\x00"}

func digits(r *rand.Rand, n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteByte(byte('0' + r.IntN(10)))
	}
	return b.String()
}

func intString(r *rand.Rand) string {
	var core string
	switch r.IntN(12) {
	case 0:
		core = digits(r, 4290+r.IntN(20))
	case 1:
		core = pick(r, []string{"1", "9"}) + digits(r, 4295+r.IntN(10))
	case 2:
		core = strings.Repeat("0", r.IntN(30)) + digits(r, 1+r.IntN(25))
	case 3:
		core = "1_000"
		if r.IntN(2) == 0 {
			core = pick(r, []string{"_1", "1_", "1__0", "1_0_0", "0_1", "12_345_678"})
		}
	case 4:
		core = pick(r, []string{"1e2", "0x10", "0b1", "0o7", "inf", "nan", "٣", "７", "1.5", "-", "+", "", "--1", "+-1", "1 1", "١٢"})
	default:
		core = digits(r, 1+r.IntN(22))
	}
	sign := pick(r, []string{"", "", "", "-", "+"})
	frac := ""
	if r.IntN(4) == 0 {
		frac = pick(r, []string{".0", ".00", ".", ".5", ".0_0", "._0", ".000000", ".0.0", ".01", ". 0"})
	}
	return pick(r, spaces) + sign + core + frac + pick(r, spaces)
}

func intValue(r *rand.Rand) any {
	switch r.IntN(10) {
	case 0, 1:
		return intString(r)
	case 2:
		return pick(r, []any{7.0, 7.5, negZero, 0.0, 1.0, 1e20, 9.2e18, -9.2e18, math.Ldexp(1, 63), -math.Ldexp(1, 63), 256.0, 1000.0, 1e3})
	case 3:
		b, _ := new(big.Int).SetString(pick(r, []string{"9223372036854775808", "-9223372036854775809", "100000000000000000000000000000", "-100000000000000000000"}), 10)
		return b
	case 4:
		return pick(r, []any{true, false})
	}
	return pick(r, []int64{0, 1, -1, 7, 10, 20, 50, 51, 99, 100, 101, 255, 256, 999, 1000, 1001, 5000, 8192, 8193, 2048, 4096, 1 << 31, math.MaxInt64, math.MinInt64})
}

func boolValue(r *rand.Rand) any {
	switch r.IntN(6) {
	case 0, 1:
		return randCase(r, pick(r, boolWords))
	case 2:
		return pick(r, spaces) + pick(r, boolWords) + pick(r, spaces)
	case 3:
		return pick(r, []any{int64(0), int64(1), int64(2), int64(-1), 0.0, 1.0, negZero, 0.5, "2", "", "maybe", "1.0", "00", "yeſ", "K"})
	}
	return r.IntN(2) == 0
}

func tagGroup(r *rand.Rand, depth int) any {
	if depth > 3 || r.IntN(3) > 0 {
		leaf := om()
		if r.IntN(10) > 0 {
			leaf.Set("tags", strList(r))
		}
		if r.IntN(3) == 0 {
			leaf.Set("match", pick(r, []any{"any", "all", "exact", "any_strict", "all_strict", "ANY", 1, nil}))
		}
		if r.IntN(4) == 0 {
			leaf.Set("resolve", pick(r, []any{"exact", "fuzzy", "x"}))
		}
		if r.IntN(8) == 0 {
			leaf.Set("extra", "e")
		}
		return leaf
	}
	k := pick(r, []string{"and", "or", "not", "filters", "filter"})
	if k == "not" || k == "filter" {
		return om(k, tagGroup(r, depth+1))
	}
	n := r.IntN(3)
	l := make([]any, n)
	for i := range l {
		l[i] = tagGroup(r, depth+1)
	}
	if r.IntN(10) == 0 {
		l = append(l, "bad")
	}
	return om(k, l)
}

func strList(r *rand.Rand) []any {
	n := pick(r, []int{0, 1, 1, 2, 3})
	l := make([]any, n)
	for i := range l {
		if r.IntN(15) == 0 {
			l[i] = pick(r, []any{int64(1), nil, true, om()})
		} else {
			l[i] = pick(r, words)
		}
	}
	return l
}

func anyValue(r *rand.Rand, depth int) any {
	switch r.IntN(11) {
	case 0:
		return nil
	case 1:
		return pick(r, words)
	case 2:
		return pick(r, jsonStrings)
	case 3:
		return intValue(r)
	case 4:
		return boolValue(r)
	case 5:
		return pick(r, []any{1.5, negZero, 1e20, 0.30000000000000004})
	case 6:
		return strList(r)
	case 7:
		if depth < 2 {
			return []any{anyValue(r, depth+1), anyValue(r, depth+1)}
		}
	case 8:
		if depth < 2 {
			return om(pick(r, words), anyValue(r, depth+1), "k", pick(r, words))
		}
	case 9:
		return om()
	}
	return pick(r, words)
}

func triggerValue(r *rand.Rand, p param) any {
	if r.IntN(10) == 0 {
		return anyValue(r, 0)
	}
	m := om()
	for _, f := range p.model.params {
		if r.IntN(4) != 0 {
			continue
		}
		m.Set(f.name, typedValue(r, f, 1))
	}
	if r.IntN(12) == 0 {
		m.Set(pick(r, extraKeys), "x")
	}
	return m
}

// typedValue is mostly a value of the parameter's kind, sometimes a near miss or any value.
func typedValue(r *rand.Rand, p param, depth int) any {
	if r.IntN(noise) == 0 {
		return anyValue(r, depth)
	}
	if p.nullable && r.IntN(8) == 0 {
		return nil
	}
	switch p.kind {
	case kStr:
		if len(p.enum) > 0 && r.IntN(3) > 0 {
			return pick(r, p.enum)
		}
		if p.name == "refresh_cron" || p.name == "full_refresh_cron" {
			return pick(r, crons)
		}
		return pick(r, words)
	case kInt:
		return intValue(r)
	case kBool:
		return boolValue(r)
	case kStrList:
		if r.IntN(4) == 0 {
			return pick(r, jsonStrings)
		}
		l := strList(r)
		if len(p.enum) > 0 {
			for i := range l {
				if r.IntN(5) > 0 {
					l[i] = pick(r, p.enum)
				}
			}
		}
		return l
	case kStrMap:
		if r.IntN(4) == 0 {
			return pick(r, jsonStrings)
		}
		m := om()
		for i := 0; i < r.IntN(3); i++ {
			if r.IntN(8) == 0 {
				m.Set(pick(r, words), anyValue(r, depth+1))
			} else {
				m.Set(pick(r, words), pick(r, words))
			}
		}
		return m
	case kAnyMap:
		if r.IntN(4) == 0 {
			return pick(r, jsonStrings)
		}
		m := om()
		for i := 0; i < r.IntN(3); i++ {
			m.Set(pick(r, words), anyValue(r, depth+1))
		}
		return m
	case kMapList:
		if r.IntN(4) == 0 {
			return pick(r, jsonStrings)
		}
		n := r.IntN(3)
		l := make([]any, n)
		for i := range l {
			l[i] = tagGroup(r, 0)
		}
		return l
	case kModel:
		if r.IntN(6) == 0 {
			return dumps(triggerValue(r, p))
		}
		return triggerValue(r, p)
	}
	return nil
}

type tcase struct {
	fn   string
	args *pyjson.OrderedMap
	run  func() any
	// cmp compares the Python result with the Go one; nil compares dumps of run().
	cmp func(py any) (mismatch bool, deviation bool, detail string)
}

func genValidate(r *rand.Rand) tcase {
	mode := pick(r, []catalog.Mode{catalog.Multi, catalog.Single, catalog.Knowledge})
	var names []string
	for _, n := range catalog.Names {
		if _, ok := decoders()[key{mode, n}]; ok {
			names = append(names, n)
		}
	}
	tool := pick(r, names)
	d := decoders()[key{mode, tool}]
	in := om()
	for _, p := range d.params {
		keep := 3
		if p.required {
			keep = 30
		}
		if r.IntN(keep+1) == 0 || r.IntN(2) == 0 && !p.required {
			continue
		}
		in.Set(p.name, typedValue(r, p, 0))
	}
	if r.IntN(5) == 0 {
		in.Set(pick(r, extraKeys), anyValue(r, 0))
	}
	return genValidateWith(r, mode, tool, in)
}

func genValidateWith(r *rand.Rand, mode catalog.Mode, tool string, in *pyjson.OrderedMap) tcase {
	raw := dumps(in)
	c := tcase{fn: "mcpargs.validate", args: om("mode", string(mode), "tool", tool, "arguments", in)}
	c.cmp = func(py any) (bool, bool, string) {
		res := py.(*pyjson.OrderedMap)
		accepted, _ := res.Get("accepted")
		v, err := Decode(mode, tool, json.RawMessage(raw))
		stats["cases"]++
		if e, ok := err.(*Error); ok {
			stats[e.Msg]++
		}
		if t, _ := in.Get("trigger"); t != nil && err == nil {
			stats["trigger accepted"]++
		}
		if accepted == true {
			stats["accepted"]++
			want, _ := res.Get("kwargs")
			if err != nil {
				if e, ok := err.(*Error); ok && strings.Contains(e.Msg, "P5-DV-12") && hasWideInt(want) {
					return false, true, ""
				}
				return true, false, "python accepted " + dumps(want) + "\ngo refused: " + err.Error()
			}
			got := dumps(canon(mode, tool, v))
			if got != dumps(want) {
				return true, false, "python " + dumps(want) + "\ngo     " + got
			}
			return false, false, ""
		}
		if err == nil {
			return true, false, "python refused " + dumps(res) + "\ngo accepted " + dumps(canon(mode, tool, v))
		}
		return false, false, ""
	}
	return c
}

var stamps = []string{"2024-01-15", "20240115T1030", "2024-01-15T10:30:00.123456789+0530", "2024-W03-1", "2024-W03", "2024-015",
	"0001-01-01", "9999-12-31T00:00:00Z", "bad", "", "2024-01-15T10:30:00Z", "2024-01-15 10:30", "2024-01-15T25:00",
	"Z", "2024-01-15TZ", "2024-01-15T10:30:00+05:30", "2024-01-15T10:30:00.5Z", "2024-02-30", "2024-01-15T10:30:00ZZ",
	"2024-01-15T10Z", "2024-01-15T10:30:00-00:00", " 2024-01-15", "2024-01-15T10:30:00+24:00", "1999-12-31T23:59:59.999999"}

func stamp(r *rand.Rand) string {
	s := pick(r, stamps)
	if r.IntN(4) == 0 && s != "" {
		b := []rune(s)
		i := r.IntN(len(b))
		switch r.IntN(3) {
		case 0:
			b = append(b[:i], b[i+1:]...)
		case 1:
			b[i] = rune(pick(r, []byte("0123456789T:-+Z. W")))
		case 2:
			b = append(b[:i], append([]rune{rune(pick(r, []byte("0Z:")))}, b[i:]...)...)
		}
		s = string(b)
	}
	return s
}

func optStr(r *rand.Rand, gen func() string) *string {
	if r.IntN(3) == 0 {
		return nil
	}
	s := gen()
	return &s
}

func val(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func dtNorm(d *ContentDict) any {
	m := om("content", d.Content, "context", d.Context)
	if d.EventDate != nil {
		m.Set("event_date", om("$dt", d.EventDate.Isoformat()))
	}
	if d.Tags != nil {
		l := make([]any, len(d.Tags))
		for i, s := range d.Tags {
			l[i] = s
		}
		m.Set("tags", l)
	}
	if d.Metadata != nil {
		m.Set("metadata", d.Metadata)
	}
	for _, kv := range []struct {
		k string
		v *string
	}{{"document_id", d.DocumentID}, {"strategy", d.Strategy}, {"update_mode", d.UpdateMode}} {
		if kv.v != nil {
			m.Set(kv.k, *kv.v)
		}
	}
	return m
}

func genContent(r *rand.Rand) tcase {
	content := pick(r, []string{"c", "", " ", "\t\n", "　", "\x1c", "Привет", "a b"})
	ctx := pick(r, words)
	ts := optStr(r, func() string { return stamp(r) })
	var tagList []string
	if r.IntN(2) == 0 {
		tagList = []string{}
		for i := 0; i < r.IntN(3); i++ {
			tagList = append(tagList, pick(r, words))
		}
	}
	var meta *pyjson.OrderedMap
	if r.IntN(3) == 0 {
		meta = om("k", pick(r, words))
	}
	docID := optStr(r, func() string { return pick(r, words) })
	strategy := optStr(r, func() string { return pick(r, words) })
	mode := optStr(r, func() string { return pick(r, []string{"replace", "append", ""}) })
	var tagsArg any
	if tagList != nil {
		l := make([]any, len(tagList))
		for i, s := range tagList {
			l[i] = s
		}
		tagsArg = l
	}
	var metaArg any
	if meta != nil {
		metaArg = meta
	}
	args := om("content", content, "context", ctx, "timestamp", val(ts), "tags", tagsArg, "metadata", metaArg,
		"document_id", val(docID), "strategy", val(strategy), "update_mode", val(mode))
	return tcase{fn: "mcpargs.build_content_dict", args: args, run: func() any {
		d, msg := BuildContentDict(content, ctx, ts, tagList, meta, docID, strategy, mode, nil)
		var e any
		if msg != "" {
			e = msg
			return om("dict", om(), "error", e)
		}
		return om("dict", dtNorm(&d), "error", e)
	}}
}

func genTimestamp(r *rand.Rand) tcase {
	ts := stamp(r)
	return tcase{fn: "mcpargs.parse_timestamp", args: om("timestamp", ts), run: func() any {
		d, err := ParseTimestamp(ts)
		if err != nil {
			return om("$error", "ValueError", "msg", err.Error())
		}
		return om("$dt", d.Isoformat())
	}}
}

func genMM(r *rand.Rand) tcase {
	name := optStr(r, func() string { return pick(r, []string{"", " ", "n", "　", "\x1c"}) })
	q := optStr(r, func() string { return pick(r, []string{"", " ", "q", "\t"}) })
	var mt *int
	if r.IntN(2) == 0 {
		v := pick(r, []int{-1, 0, 255, 256, 2048, 8192, 8193, 1 << 40})
		mt = &v
	}
	tm := optStr(r, func() string {
		return pick(r, []string{"any", "all", "exact", "ANY", "x", "it's", "\"q\"", "Привет", ""})
	})
	var mtArg any
	if mt != nil {
		mtArg = int64(*mt)
	}
	args := om("name", val(name), "source_query", val(q), "max_tokens", mtArg, "tags_match", val(tm))
	return tcase{fn: "mcpargs.validate_mm_inputs", args: args, run: func() any {
		if msg := ValidateMentalModelInputs(name, q, mt, tm); msg != "" {
			return msg
		}
		return nil
	}}
}

type rawArgs struct{ m *pyjson.OrderedMap }

func (a rawArgs) MarshalJSON() ([]byte, error) { return []byte(dumps(a.m)), nil }

var (
	pool  *oracle.Pool
	noise = 6
	stats = map[string]int{}
)

func run(t *testing.T, gen func(r *rand.Rand) tcase) {
	r, n := oracletest.Rand(t), oracletest.N()
	clear(stats)
	const chunk = 20000
	mismatches, deviations := 0, 0
	for done := 0; done < n; done += chunk {
		m := min(chunk, n-done)
		cases := make([]tcase, m)
		calls := make([]oracle.BatchCall, m)
		for i := range cases {
			cases[i] = gen(r)
			calls[i] = oracle.BatchCall{Fn: cases[i].fn, Args: rawArgs{cases[i].args}}
		}
		res, err := pool.CallMany(context.Background(), calls, 100)
		if err != nil {
			t.Fatal(err)
		}
		for i, py := range res {
			c := cases[i]
			var want any
			if py.Err != nil {
				e := py.Err
				if c.cmp != nil {
					t.Fatalf("case %d %s: %v\nargs %.1500s", done+i, c.fn, py.Err, dumps(c.args))
				}
				want = om("$error", e.Class, "msg", e.Msg)
			} else {
				want, _ = pyjson.Loads(py.Raw)
			}
			var bad, dev bool
			var detail string
			if c.cmp != nil {
				bad, dev, detail = c.cmp(want)
			} else if w, g := dumps(want), dumps(c.run()); w != g {
				bad, detail = true, "python "+w+"\ngo     "+g
			}
			if dev {
				deviations++
			}
			if bad {
				mismatches++
				if mismatches <= 8 {
					t.Errorf("case %d %s\nargs   %.1500s\n%.3000s", done+i, c.fn, dumps(c.args), detail)
				}
			}
		}
	}
	b, _ := json.Marshal(stats)
	t.Logf("%d cases, %d mismatches, %d accepted under P5-DV-12 (stats %s)", n, mismatches, deviations, b)
}

func TestOracle(t *testing.T) {
	pool = oracletest.Pool(t, oracle.Options{Env: []string{"HINDSIGHT_API_ENABLE_KB=false"}})
	t.Run("Validate", func(t *testing.T) {
		run(t, genValidate)
		if n := oracletest.N(); n >= 1000 && (stats["accepted"] < n/10 || stats["accepted"] > n*9/10) {
			t.Errorf("unbalanced generator: %d of %d accepted", stats["accepted"], n)
		}
	})
	t.Run("Trigger", func(t *testing.T) {
		noise = 25
		defer func() { noise = 6 }()
		run(t, genTrigger)
		if n := oracletest.N(); n >= 1000 && stats["trigger accepted"] < n/20 {
			t.Errorf("only %d of %d triggers accepted", stats["trigger accepted"], n)
		}
	})
	t.Run("BuildContentDict", func(t *testing.T) { run(t, genContent) })
	t.Run("ParseTimestamp", func(t *testing.T) { run(t, genTimestamp) })
	t.Run("ValidateMentalModelInputs", func(t *testing.T) { run(t, genMM) })
}

// genTrigger calls the four tools that take a trigger with valid required arguments and a trigger
// of mostly well-typed fields, so the model validators see accepted input.
func genTrigger(r *rand.Rand) tcase {
	for {
		c := genValidate(r)
		tool, _ := c.args.Get("tool")
		mode, _ := c.args.Get("mode")
		d := decoders()[key{catalog.Mode(mode.(string)), tool.(string)}]
		var tp *param
		for i := range d.params {
			if d.params[i].kind == kModel {
				tp = &d.params[i]
			}
		}
		if tp == nil {
			continue
		}
		in, _ := c.args.Get("arguments")
		m := in.(*pyjson.OrderedMap)
		for _, p := range d.params {
			if p.required {
				m.Set(p.name, pick(r, []string{"n", "q", "id-1"}))
			}
		}
		trig := om()
		for _, f := range tp.model.params {
			if r.IntN(3) == 0 {
				trig.Set(f.name, typedValue(r, f, 1))
			}
		}
		m.Set("trigger", trig)
		return genValidateWith(r, catalog.Mode(mode.(string)), tool.(string), m)
	}
}
