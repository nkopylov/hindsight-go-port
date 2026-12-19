//go:build oracle

package present

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

var (
	uuids = []string{"3f2c1a9e-8b7d-4c6e-9a1b-2d3e4f5a6b7c", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d",
		"DEADBEEF-0000-4000-8000-0000000000AA", "11111111-2222-4333-8444-555555555555", "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"}
	rawIDs = []any{"plain-id", "f1", "o2", "c1", "p1", "bank_doc-a_0", "bank_doc-b_3", "Привет", int64(42), "42", nil, true, "None"}
	words  = []string{"the", "and", "Привет", "日本語", "naïve", "Σσς", "é", "_", "—", "🧠", "'q'", "\"dq\"", "{x}", "\t", "\x00",
		"f1", "f2", "f12", "o1", "o2", "p1", "c1", "c2", "c10", "x1", "F1", "f0", "f01", "f١", "o٣", "c２", "f1\n", "_f1", "f1_",
		"éf1", "f1é", "f1.", "f1.x", "f1.é", "f1..", "f1:", "f1:é", "f1: ", ".f1", "/f1", "f1/", "f1@", "@f1", "f1-", "-f1",
		"f1'", "[o1]", "(f2)", "`c1`", "tra64-v1-c2-ui1", "o1-preview", "src/c2/x", "c2.example", "admin@f5-1", "ns:c2",
		"c1-c2", "f1 ", " f1", "f1 ", "²f1", "f1²", "f1½", "f1́", "́f1"}
	seps  = []string{" ", " ", " ", "", "\n", ", ", "—", "\r\n", " "}
	tzs   = []string{"", "utc", "zone:Europe/Berlin", "zone:America/St_Johns", "zone:Asia/Kathmandu", "zone:Australia/Lord_Howe", "fixed:+05:45", "fixed:-03:30", "fixed:+14:00"}
	types = []string{"observation", "world", "experience", "opinion", "Observation", "observation "}
	keys  = []string{"memories", "observations", "mental_models", "chunks", "source_facts", "count", "results", "note", "query",
		"already_shown", "is_stale", "freshness"}
)

func pick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }

func uuidVariant(r *rand.Rand) string {
	u := pick(r, uuids)
	switch r.IntN(10) {
	case 0:
		return strings.ToUpper(u)
	case 1:
		return pick(r, []string{"x", "é", "—", "_", "-", " ", "٣", "/"}) + u
	case 2:
		return u + pick(r, []string{"x", "é", "—", "_", "-", "0", ".", "́"})
	case 3:
		return u[:r.IntN(36)]
	case 4:
		return strings.Replace(u, pick(r, []string{"a", "1", "-", "e"}), pick(r, []string{"g", "A", "", "--"}), 1)
	}
	return u
}

func text(r *rand.Rand, lo, hi int) string {
	var b strings.Builder
	for i := range lo + r.IntN(hi-lo+1) {
		if i > 0 {
			b.WriteString(pick(r, seps))
		}
		if r.IntN(5) == 0 {
			b.WriteString(uuidVariant(r))
		} else {
			b.WriteString(pick(r, words))
		}
	}
	return b.String()
}

func digits(r *rand.Rand, n int, lo, hi int) string {
	return fmt.Sprintf("%0*d", n, lo+r.IntN(hi-lo+1))
}

func date(r *rand.Rand) any {
	switch r.IntN(12) {
	case 0:
		return pick(r, []any{nil, int64(5), true, "", "not a date", "2026-03-07", []any{}, "0001-01-01T00:00:00", "9999-12-31T23:59:59+00:00",
			"２０２６-03-07T12:00", "2026-03-07T12:00\n", "2026-03-07T12:00\n\n", "2026-13-07T12:00", "2026-02-30T12:00", "2026-03-07T24:00",
			"2026-03-07T12:60", "2026-03-07T12:00:00.", "2026-03-07T12:00+05:4", "2026-03-07T12:00+0545", "2026-03-07t12:00",
			"2026-03-07T12:00:00.1234567+00:00", "2026-03-07T12:00:00.123456789Z", "2026-03-07T12:00:60", "2026-03-07T12:00:00+24:00",
			"2026-03-07T12:00:00-00:00", " 2026-03-07T12:00", "2026-03-07T12:00 ", "2026-03-07T1٢:00"})
	}
	year := digits(r, 4, 1001, 9998)
	if r.IntN(10) == 0 {
		year = pick(r, []string{"0001", "9999"})
	}
	s := year + "-" + digits(r, 2, 1, 12) + "-" + digits(r, 2, 1, 28) + pick(r, []string{"T", " "}) + digits(r, 2, 0, 23) + ":" + digits(r, 2, 0, 59)
	if r.IntN(3) > 0 {
		s += ":" + digits(r, 2, 0, 59)
		if r.IntN(2) == 0 {
			s += "." + digits(r, 1+r.IntN(6), 0, 9)
		}
	}
	switch r.IntN(5) {
	case 0:
		s += "Z"
	case 1, 2:
		s += pick(r, []string{"+", "-"}) + digits(r, 2, 0, 23) + pick(r, []string{":", ":", ""}) + digits(r, 2, 0, 59)
	}
	return s
}

func jvalue(r *rand.Rand, depth int) any {
	switch r.IntN(9) {
	case 0:
		return nil
	case 1:
		return r.IntN(2) == 0
	case 2:
		return int64(r.IntN(7) - 2)
	case 3:
		return pick(r, []float64{0, 1, 0.5, -2.25, 1e22, 1e-7})
	case 4:
		if depth < 2 {
			l := []any{}
			for range r.IntN(3) {
				l = append(l, jvalue(r, depth+1))
			}
			return l
		}
	case 5:
		if depth < 2 {
			m := pyjson.NewOrderedMap()
			for range r.IntN(3) {
				m.Set(pick(r, []string{"k", "id", "text", "a"}), jvalue(r, depth+1))
			}
			return m
		}
	}
	return text(r, 0, 3)
}

func idValue(r *rand.Rand, pool []any) any { return pick(r, pool) }

func item(r *rand.Rand, pool []any) any {
	switch r.IntN(25) {
	case 0:
		return "x"
	case 1:
		m := pyjson.NewOrderedMap()
		m.Set("text", text(r, 0, 3))
		return m
	}
	type kv struct {
		k string
		v any
	}
	var fields []kv
	fields = append(fields, kv{"id", idValue(r, pool)}, kv{"text", text(r, 0, 6)})
	if r.IntN(5) < 3 {
		fields = append(fields, kv{pick(r, []string{"fact_type", "type"}), pick(r, types)})
	}
	var start any
	for _, f := range []string{"mentioned_at", "occurred_start", "occurred_end", "updated_at", "created_at"} {
		if r.IntN(3) == 0 {
			v := date(r)
			if f == "occurred_start" {
				start = v
			}
			if f == "occurred_end" && r.IntN(2) == 0 {
				v = start
			}
			fields = append(fields, kv{f, v})
		}
	}
	if r.IntN(3) == 0 {
		var v any
		if r.IntN(8) == 0 {
			v = text(r, 0, 2)
		} else {
			l := []any{}
			for range r.IntN(4) {
				l = append(l, idValue(r, pool))
			}
			v = l
		}
		fields = append(fields, kv{"source_fact_ids", v})
	}
	if r.IntN(4) == 0 {
		fields = append(fields, kv{"content", text(r, 0, 5)})
	}
	for range r.IntN(3) {
		fields = append(fields, kv{pick(r, []string{"context", "tags", "metadata", "proof_count", "snippet", "chunk_id"}), jvalue(r, 0)})
	}
	if r.IntN(2) == 0 {
		r.Shuffle(len(fields), func(i, j int) { fields[i], fields[j] = fields[j], fields[i] })
	}
	m := pyjson.NewOrderedMap()
	for _, f := range fields {
		m.Set(f.k, f.v)
	}
	return m
}

// expansion is one expand result: the memory asked for, its memory and chunk, or an error.
func expansion(r *rand.Rand, pool []any) any {
	m := pyjson.NewOrderedMap()
	if r.IntN(4) > 0 {
		m.Set("memory_id", idValue(r, pool))
	}
	if r.IntN(4) == 0 {
		m.Set("error", text(r, 1, 3))
		return m
	}
	if r.IntN(5) > 0 {
		mem := item(r, pool)
		if mm, ok := mem.(*pyjson.OrderedMap); ok && r.IntN(3) == 0 {
			mm.Set("type", pick(r, []any{"observation", "world", nil}))
		}
		m.Set("memory", mem)
	}
	if r.IntN(3) > 0 {
		ch := pyjson.NewOrderedMap()
		if r.IntN(4) > 0 {
			ch.Set("id", pick(r, []any{uuidVariant(r) + ":0", idValue(r, pool)}))
		}
		ch.Set("chunk_text", text(r, 0, 5))
		if r.IntN(2) == 0 {
			ch.Set("chunk_index", int64(r.IntN(4)))
		}
		if r.IntN(2) == 0 {
			ch.Set("truncated", pick(r, []any{true, false}))
		}
		if r.IntN(2) == 0 {
			ch.Set("created_at", date(r))
		}
		m.Set("chunk", ch)
	} else if r.IntN(5) == 0 {
		m.Set("chunk", jvalue(r, 0))
	}
	if r.IntN(2) == 0 {
		m.Set("document_id", text(r, 0, 2))
	}
	return m
}

func toolOutput(r *rand.Rand, pool []any) any {
	switch r.IntN(12) {
	case 0:
		m := pyjson.NewOrderedMap()
		m.Set("query", text(r, 0, 2))
		m.Set("error", text(r, 1, 4))
		return m
	case 1:
		return pick(r, []any{nil, "text " + uuidVariant(r), []any{int64(1), uuidVariant(r)}})
	}
	out := pyjson.NewOrderedMap()
	ks := slices.Clone(keys)
	r.Shuffle(len(ks), func(i, j int) { ks[i], ks[j] = ks[j], ks[i] })
	for _, k := range ks[:1+r.IntN(4)] {
		switch k {
		case "memories", "observations", "mental_models", "results":
			if r.IntN(15) == 0 {
				out.Set(k, jvalue(r, 1))
				continue
			}
			l := []any{}
			for range r.IntN(5) {
				if k == "results" && r.IntN(3) > 0 {
					l = append(l, expansion(r, pool))
					continue
				}
				l = append(l, item(r, pool))
			}
			out.Set(k, l)
		case "chunks":
			if r.IntN(15) == 0 {
				out.Set(k, jvalue(r, 1))
				continue
			}
			c := pyjson.NewOrderedMap()
			for i := range r.IntN(3) {
				if r.IntN(10) == 0 {
					c.Set(pyStr(idValue(r, pool)), jvalue(r, 1))
					continue
				}
				ch := pyjson.NewOrderedMap()
				if r.IntN(2) == 0 {
					ch.Set("chunk_index", int64(i))
				}
				ch.Set("chunk_text", text(r, 0, 5))
				if r.IntN(3) > 0 {
					ch.Set("truncated", pick(r, []any{true, false, int64(0), int64(1), "", "x", nil, []any{}}))
				}
				if r.IntN(2) == 0 {
					ch.Set(pick(r, []string{"mentioned_at", "created_at"}), date(r))
				}
				c.Set(pick(r, []string{uuidVariant(r) + fmt.Sprintf(":%d", i), pyStr(idValue(r, pool))}), ch)
			}
			out.Set(k, c)
		case "source_facts":
			sf := pyjson.NewOrderedMap()
			for range r.IntN(3) {
				if r.IntN(30) == 0 {
					sf.Set(pyStr(idValue(r, pool)), pick(r, []any{"x", nil, int64(3), []any{}}))
					continue
				}
				sf.Set(pyStr(idValue(r, pool)), item(r, pool))
			}
			out.Set(k, sf)
		case "count":
			out.Set(k, int64(r.IntN(9)))
		default:
			out.Set(k, jvalue(r, 0))
		}
	}
	return out
}

func resolveValue(r *rand.Rand, depth int) any {
	switch r.IntN(6) {
	case 0, 1:
		return pick(r, []string{"f1", "f2", "f3", "o1", "o2", "p1", "c1", "c2", "f12", "x1", "f1\n", "f١", "F1", "f0", "f01", "f1 ", "q"})
	case 2:
		if depth < 3 {
			l := []any{}
			for range r.IntN(4) {
				l = append(l, resolveValue(r, depth+1))
			}
			return l
		}
	case 3:
		if depth < 3 {
			m := pyjson.NewOrderedMap()
			for range r.IntN(5) {
				m.Set(pick(r, []string{"query", "reason", "answer", "markdown", "memory_ids", "observation_ids", "ids", "x"}), resolveValue(r, depth+1))
			}
			return m
		}
	case 4:
		return jvalue(r, 1)
	}
	return text(r, 0, 8)
}

func tzLocation(spec string) *time.Location {
	switch {
	case spec == "" || spec == "utc":
		return time.UTC
	case strings.HasPrefix(spec, "zone:"):
		loc, err := time.LoadLocation(spec[5:])
		if err != nil {
			panic(err)
		}
		return loc
	}
	var h, m int
	if _, err := fmt.Sscanf(spec[7:], "%d:%d", &h, &m); err != nil {
		panic(err)
	}
	off := h*3600 + m*60
	if spec[6] == '-' {
		off = -off
	}
	return time.FixedZone("", off)
}

func tzArg(spec string) any {
	if spec == "" {
		return nil
	}
	return spec
}

func genOps(r *rand.Rand) []any {
	pool := make([]any, 0, 6)
	for range 2 + r.IntN(5) {
		if r.IntN(3) == 0 {
			pool = append(pool, pick(r, rawIDs))
		} else {
			pool = append(pool, pick(r, uuids))
		}
	}
	var ops []any
	for range 1 + r.IntN(8) {
		op := pyjson.NewOrderedMap()
		switch k := r.IntN(14); {
		case k < 6:
			op.Set("op", "present")
			op.Set("output", toolOutput(r, pool))
		case k < 8:
			op.Set("op", "resolve")
			op.Set("value", resolveValue(r, 0))
		case k < 10:
			op.Set("op", "resolve_text")
			op.Set("text", text(r, 0, 12))
		case k == 10:
			op.Set("op", "drop_unseen_ids")
			op.Set("text", text(r, 0, 12))
		case k == 11:
			op.Set("op", "see")
			op.Set("text", text(r, 0, 6))
		case k == 12:
			op.Set("op", "aliases")
			op.Set("prefix", pick(r, []string{"f", "o", "p", "c", "x"}))
		default:
			op.Set("op", "alias")
			op.Set("raw_id", pyStr(idValue(r, pool)))
			op.Set("prefix", pick(r, []string{"f", "o", "p", "c"}))
		}
		ops = append(ops, op)
	}
	return ops
}

func dumpPy(v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{DefaultStr: true})
	if err != nil {
		panic(err)
	}
	return s
}

func runOp(p *Presenter, op *pyjson.OrderedMap) (any, error) {
	switch get(op, "op") {
	case "present":
		return p.Present(get(op, "output"))
	case "resolve":
		return p.Resolve(get(op, "value")), nil
	case "resolve_text":
		return p.ResolveText(get(op, "text").(string)), nil
	case "drop_unseen_ids":
		return p.DropUnseenIDs(get(op, "text").(string)), nil
	case "see":
		p.See(get(op, "text").(string))
		return nil, nil
	case "alias":
		return p.Alias(get(op, "raw_id").(string), get(op, "prefix").(string)), nil
	case "aliases":
		return p.Aliases(get(op, "prefix").(string)), nil
	}
	panic("unknown op")
}

func pairs(m map[string]string) [][]any {
	out := [][]any{}
	for k, v := range m {
		out = append(out, []any{k, v})
	}
	slices.SortFunc(out, func(a, b []any) int {
		return cmp.Or(strings.Compare(a[0].(string), b[0].(string)), strings.Compare(a[1].(string), b[1].(string)))
	})
	return out
}

func presenterState(p *Presenter) map[string]any {
	counters := [][]any{}
	for k, v := range p.counters {
		counters = append(counters, []any{k, v})
	}
	slices.SortFunc(counters, func(a, b []any) int { return strings.Compare(a[0].(string), b[0].(string)) })
	shown := [][]any{}
	for k := range p.shown {
		shown = append(shown, []any{k.list, k.id, k.hasContent})
	}
	slices.SortFunc(shown, func(a, b []any) int {
		ba, bb := a[2].(bool), b[2].(bool)
		return cmp.Or(strings.Compare(a[0].(string), b[0].(string)), strings.Compare(a[1].(string), b[1].(string)),
			cmp.Compare(boolInt(ba), boolInt(bb)))
	})
	seen := []string{}
	for k := range p.seen {
		seen = append(seen, k)
	}
	slices.Sort(seen)
	return map[string]any{"alias_by_id": pairs(p.aliasByID), "id_by_alias": pairs(p.idByAlias), "counters": counters, "shown": shown, "seen": seen}
}

var hits = map[string]int{}

func coverage(kind string, op *pyjson.OrderedMap, res any, err error) {
	switch {
	case err != nil:
		hits[kind+"/error:"+err.(*pyval.Exception).Class]++
	case kind == "present":
		d := dumpPy(res)
		for _, k := range []string{"already_shown", `"truncated": true`, `"o1"`, `"c1"`, `"p1"`} {
			if strings.Contains(d, k) {
				hits["present/"+k]++
			}
		}
	case kind == "resolve_text" || kind == "drop_unseen_ids":
		if res != get(op, "text") {
			hits[kind+"/changed"]++
		}
	case kind == "resolve":
		if dumpPy(res) != dumpPy(get(op, "value")) {
			hits[kind+"/changed"]++
		}
	}
	hits[kind]++
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func goSteps(tz string, textOnly bool, ops []any) any {
	p := New(tzLocation(tz), textOnly)
	out := []any{}
	for _, o := range ops {
		op := o.(*pyjson.OrderedMap)
		before := dumpPy(op)
		res, err := runOp(p, op)
		step := map[string]any{"result": nil, "error": nil, "mutated": dumpPy(op) != before, "state": presenterState(p)}
		var pe *pyval.Exception
		coverage(get(op, "op").(string), op, res, err)
		switch {
		case errors.As(err, &pe):
			step["error"] = []any{pe.Class, pe.Msg}
		case err != nil:
			step["error"] = []any{"GoError", err.Error()}
		default:
			step["result"] = dumpPy(res)
		}
		out = append(out, step)
	}
	return out
}

// encodeArgs dumps args the way the oracle reads them and decodes them back, so both sides work on
// the same values (dict key order included).
func encodeArgs(t *testing.T, args *pyjson.OrderedMap) (json.RawMessage, *pyjson.OrderedMap) {
	s, err := pyjson.Dumps(args, pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	v, err := pyjson.LoadsString(s)
	if err != nil {
		t.Fatal(err)
	}
	return json.RawMessage(s), v.(*pyjson.OrderedMap)
}

type ocase struct {
	fn   string
	args json.RawMessage
	want func() (any, error)
}

func normalize(raw []byte) (any, error) {
	var v any
	err := json.Unmarshal(raw, &v)
	return v, err
}

func runCases(t *testing.T, pool *oracle.Pool, cases []ocase) int {
	t.Helper()
	calls := make([]oracle.BatchCall, len(cases))
	for i, c := range cases {
		calls[i] = oracle.BatchCall{Fn: c.fn, Args: c.args}
	}
	res, err := pool.CallMany(context.Background(), calls, 100)
	if err != nil {
		t.Fatal(err)
	}
	bad := 0
	for i, r := range res {
		want, gerr := cases[i].want()
		var ok bool
		var detail string
		var pe *pyval.Exception
		switch {
		case r.Err != nil && errors.As(gerr, &pe):
			ok = r.Err.Class == pe.Class && r.Err.Msg == pe.Msg
			detail = fmt.Sprintf("python %s: %s\ngo     %s: %s", r.Err.Class, r.Err.Msg, pe.Class, pe.Msg)
		case r.Err != nil || gerr != nil:
			detail = fmt.Sprintf("python %v\ngo     %v %v", r.Err, gerr, want)
		default:
			gb, _ := json.Marshal(want)
			g, _ := normalize(gb)
			p, _ := normalize(r.Raw)
			ok = reflect.DeepEqual(g, p)
			detail = fmt.Sprintf("go %s\npy %s", gb, r.Raw)
		}
		if !ok {
			bad++
			if bad <= 10 {
				t.Errorf("%s mismatch\nargs %s\n%s", cases[i].fn, cases[i].args, detail)
			}
		}
	}
	return bad
}

func TestOracle(t *testing.T) {
	r := oracletest.Rand(t)
	n := oracletest.N()
	pool := oracletest.Pool(t, oracle.Options{Procs: 3})
	const chunk = 20000
	total, bad := 0, 0
	for done := 0; done < n; done += chunk {
		var cases []ocase
		for range min(chunk, n-done) {
			tz := pick(r, tzs)
			args := pyjson.NewOrderedMap()
			args.Set("tz", tzArg(tz))
			textOnly := r.IntN(4) == 0
			if textOnly {
				args.Set("text_only", true)
			}
			args.Set("ops", genOps(r))
			raw, dec := encodeArgs(t, args)
			ops := get(dec, "ops").([]any)
			cases = append(cases, ocase{"reflect.present_steps", raw, func() (any, error) { return goSteps(tz, textOnly, ops), nil }})

			ta := pyjson.NewOrderedMap()
			ta.Set("value", date(r))
			ta.Set("tz", tzArg(tz))
			raw, tdec := encodeArgs(t, ta)
			cases = append(cases, ocase{"reflect.compact_timestamp", raw, func() (any, error) {
				return CompactTimestamp(get(tdec, "value"), tzLocation(tz))
			}})

			da := pyjson.NewOrderedMap()
			d := item(r, rawIDs)
			if m, ok := d.(*pyjson.OrderedMap); ok {
				for range r.IntN(5) {
					m.Set(pick(r, []string{"scores", "chunk_id", "document_id", "context", "context", "tags", "metadata", "entities", "proof_count"}),
						pick(r, []any{nil, "", []any{}, pyjson.NewOrderedMap(), int64(0), false, 0.0, text(r, 0, 4), strings.Repeat("é", 199+r.IntN(3)),
							strings.Repeat("x", 200) + "😀", []any{"a"}}))
				}
				if c, ok := m.Get("context"); ok {
					if _, isStr := c.(string); !isStr && c != nil {
						m.Set("context", pick(r, []any{nil, "", text(r, 0, 4), strings.Repeat("é", 199+r.IntN(3))}))
					}
				}
				da.Set("d", m)
			} else {
				da.Set("d", pyjson.NewOrderedMap())
			}
			raw, ddec := encodeArgs(t, da)
			dd := get(ddec, "d").(*pyjson.OrderedMap)
			cases = append(cases, ocase{"reflect.prune_nulls", raw, func() (any, error) {
				return pyjson.Dumps(PruneNulls(dd), pyjson.Options{})
			}})
			cases = append(cases, ocase{"reflect.drop_unread_fields", raw, func() (any, error) {
				return pyjson.Dumps(DropUnreadFields(dd), pyjson.Options{})
			}})
		}
		total += len(cases)
		bad += runCases(t, pool, cases)
		if bad >= 10 {
			t.Fatalf("stopping after %d mismatches", bad)
		}
	}
	t.Logf("%d sequences, %d calls, %d mismatches; coverage %v", n, total, bad, hits)
	if bad > 0 {
		t.Fatalf("%d mismatches", bad)
	}
}
