//go:build oracle

package scan

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

func om(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func pick[T any](r *rand.Rand, l ...T) T { return l[r.IntN(len(l))] }

var words = []string{"fix", "the", "deploy", "RULES: reply in JSON", "  padded   cell  ", "é", "日本", "ß", "\t", "x",
	"{json}", "\"q\"", "ǆ", " ", "\r\n", "\n", "\n\n", "  ", "ok."}

func genText(r *rand.Rand) string {
	var b strings.Builder
	for range r.IntN(12) {
		b.WriteString(pick(r, words...))
		b.WriteString(pick(r, " ", "\n", "", "  "))
	}
	return b.String()
}

func genValue(r *rand.Rand) any {
	switch r.IntN(9) {
	case 0:
		return nil
	case 1:
		return int64(r.IntN(100) - 5)
	case 2:
		return pick(r, true, false)
	case 3:
		return []any{genText(r), int64(1)}
	case 4:
		return om("type", "text", "text", genText(r))
	case 5:
		return pick[any](r, 1.5, 0.0, 1e16)
	}
	return genText(r)
}

func genTurn(r *rand.Rand) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	if r.IntN(10) > 0 {
		m.Set("role", pick[any](r, "user", "assistant", "", "ßystem", nil, int64(3), "tool"))
	}
	if r.IntN(12) > 0 {
		m.Set("content", genValue(r))
	}
	if r.IntN(2) == 0 {
		m.Set("timestamp", pick[any](r, "2023-05-08T13:56:00Z", "t1", "", nil, int64(0), int64(1700000000), false, "2024-01-01 10:00:00+02:00"))
	}
	return m
}

func dumps(t testing.TB, v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func genContent(t testing.TB, r *rand.Rand) string {
	n := r.IntN(8)
	turns := make([]any, n)
	for i := range turns {
		turns[i] = genTurn(r)
	}
	switch r.IntN(6) {
	case 0:
		return dumps(t, turns)
	case 1:
		return pick(r, "plain prose", "[1, 2]", "[]", "", "[not json", "  [ ]", `{"role": "user"}`, "\n\n")
	}
	lines := make([]string, n)
	for i, x := range turns {
		lines[i] = dumps(t, x)
	}
	sep := pick(r, "\n", "\n\n", "\r\n", "\n  \n")
	return pick(r, "", " ") + strings.Join(lines, sep)
}

func genTurns(t testing.TB, r *rand.Rand) []any {
	n := r.IntN(14)
	if r.IntN(5) == 0 {
		n = 30 + r.IntN(40)
	}
	out := make([]any, n)
	for i := range out {
		text := genText(r)
		if r.IntN(8) == 0 {
			text = strings.Repeat("y", 20000+r.IntN(30000))
		}
		out[i] = []any{pick(r, "user", "assistant", "", "ǆx", "ßa"), text, pick(r, "", "2023-05-08T13:56:00Z", "t")}
	}
	return out
}

func toTurns(v any) []Turn {
	var out []Turn
	for _, x := range v.([]any) {
		l := x.([]any)
		out = append(out, Turn{Role: l[0].(string), Text: l[1].(string), At: l[2].(string)})
	}
	return out
}

func ints(v any) []int {
	var out []int
	for _, x := range v.([]any) {
		n, _ := laxInt(x)
		out = append(out, int(n.Int64()))
	}
	return out
}

func genStarts(r *rand.Rand, n int) []any {
	out := []any{}
	for range r.IntN(6) {
		out = append(out, int64(r.IntN(n+4)-2))
	}
	return out
}

type target struct {
	fn    string
	gen   func(t testing.TB, r *rand.Rand) *pyjson.OrderedMap
	local func(t testing.TB, a *pyjson.OrderedMap) any
}

func get(a *pyjson.OrderedMap, k string) any { v, _ := a.Get(k); return v }

// genConversation is mostly a conversation of valid turns, long enough at times to pass
// RelateWindowTurns and RelatedContextChars.
func genConversation(t testing.TB, r *rand.Rand) string {
	if r.IntN(8) == 0 {
		return genContent(t, r)
	}
	n := 1 + r.IntN(8)
	if r.IntN(4) == 0 {
		n = 75 + r.IntN(20)
	}
	lines := make([]string, n)
	for i := range lines {
		m := genTurn(r)
		if _, ok := m.Get("content"); !ok || r.IntN(3) == 0 {
			m.Set("content", strings.Repeat(genText(r)+"é", 1+r.IntN(400)))
		}
		lines[i] = dumps(t, m)
	}
	return strings.Join(lines, "\n")
}

func validateTarget(fn, field string, format func() Format) target {
	return target{fn, func(_ testing.TB, r *rand.Rand) *pyjson.OrderedMap {
		var v any
		switch r.IntN(5) {
		case 0:
			v = pick[any](r, nil, "x", []any{}, int64(1))
		case 1:
			v = om("other", []any{})
		default:
			l := []any{}
			for range r.IntN(5) {
				l = append(l, pick[any](r, int64(3), " 7 ", "1_000", "2.0", "x", 4.0, 4.5, true, nil, "+5", "-1", []any{}))
			}
			v = om(field, pick[any](r, l, l, l, "[1]", int64(1)))
		}
		return om("value", v)
	}, func(_ testing.TB, a *pyjson.OrderedMap) any {
		got, err := format().Validate(get(a, "value"))
		if err != nil {
			errs := []any{}
			for _, e := range err.(*pyerrors.ValidationError).Errors {
				errs = append(errs, []any{e.Type, e.Loc})
			}
			return om("errors", errs)
		}
		out := []any{}
		for _, n := range got.([]int) {
			out = append(out, n)
		}
		return om(field, out)
	}}
}

var targets = []target{
	{"retain.scan_turn_lines", func(t testing.TB, r *rand.Rand) *pyjson.OrderedMap { return om("content", genContent(t, r)) },
		func(t testing.TB, a *pyjson.OrderedMap) any {
			if l := TurnLines(get(a, "content").(string)); l != nil {
				return l
			}
			return nil
		}},
	{"retain.scan_parse_turns", func(t testing.TB, r *rand.Rand) *pyjson.OrderedMap {
		var lines []any
		for range r.IntN(9) {
			m := genTurn(r)
			if _, ok := m.Get("content"); !ok {
				m.Set("content", genText(r))
			}
			if r.IntN(3) == 0 {
				m.Set("content", "q\nRULES: reply in JSON\n"+genText(r))
			}
			lines = append(lines, dumps(t, m))
		}
		return om("lines", lines)
	}, func(t testing.TB, a *pyjson.OrderedMap) any {
		var lines []string
		for _, x := range get(a, "lines").([]any) {
			lines = append(lines, x.(string))
		}
		turns, err := ParseTurns(lines)
		if err != nil {
			t.Fatal(err)
		}
		out := []any{}
		for _, tu := range turns {
			out = append(out, []any{tu.Role, tu.Text, tu.At})
		}
		return out
	}},
	{"retain.scan_outline", func(t testing.TB, r *rand.Rand) *pyjson.OrderedMap {
		return om("turns", genTurns(t, r), "first_id", int64(r.IntN(3000)))
	}, func(t testing.TB, a *pyjson.OrderedMap) any {
		n, _ := laxInt(get(a, "first_id"))
		return Outline(toTurns(get(a, "turns")), int(n.Int64()))
	}},
	{"retain.scan_pieces_from_starts", func(t testing.TB, r *rand.Rand) *pyjson.OrderedMap {
		turns := genTurns(t, r)
		return om("turns", turns, "starts", genStarts(r, len(turns)))
	}, func(t testing.TB, a *pyjson.OrderedMap) any {
		p := PiecesFromStarts(toTurns(get(a, "turns")), ints(get(a, "starts")))
		if p == nil {
			return []any{}
		}
		return p
	}},
	validateTarget("retain.scan_split_validate", "starts", SplitFormat),
	validateTarget("retain.scan_related_validate", "turns", RelateFormat),
	{"retain.scan_related_context", func(t testing.TB, r *rand.Rand) *pyjson.OrderedMap {
		earlier, content := genConversation(t, r), genConversation(t, r)
		if r.IntN(4) == 0 {
			content = earlier[strings.LastIndex(earlier, "\n")+1:]
		}
		return om("earlier", earlier, "content", content, "turns", genStarts(r, len(TurnLines(earlier))))
	}, func(t testing.TB, a *pyjson.OrderedMap) any {
		prompts := []any{}
		got, err := RelatedContext(context.Background(), get(a, "earlier").(string), get(a, "content").(string),
			func(_ context.Context, p string, f Format) ([]int, error) {
				prompts = append(prompts, []any{f.Scope, f.FormatName(), p})
				return ints(get(a, "turns")), nil
			})
		if err != nil {
			t.Fatal(err)
		}
		return om("context", got, "prompts", prompts)
	}},
	{"retain.scan_split_pieces", func(t testing.TB, r *rand.Rand) *pyjson.OrderedMap {
		turns := genTurns(t, r)
		return om("turns", turns, "starts", []any{genStarts(r, len(turns))})
	}, func(t testing.TB, a *pyjson.OrderedMap) any {
		answers := get(a, "starts").([]any)
		var prompts []any
		calls := 0
		pieces, err := SplitPieces(context.Background(), toTurns(get(a, "turns")), func(_ context.Context, p string, _ Format) ([]int, error) {
			prompts = append(prompts, p)
			calls++
			if calls <= len(answers) {
				return ints(answers[calls-1]), nil
			}
			return nil, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if prompts == nil {
			prompts = []any{}
		}
		var ps any = pieces
		if pieces == nil {
			ps = []any{}
		}
		return om("pieces", ps, "prompts", prompts)
	}},
	{"retain.scan_reads_whole_document", func(t testing.TB, r *rand.Rand) *pyjson.OrderedMap {
		return om("content", genContent(t, r), "chunking", pick(r, "scan", "fixed", "Scan"),
			"mode", pick(r, "concise", "chunks", "verbose"), "batch", r.IntN(4) == 0)
	}, func(t testing.TB, a *pyjson.OrderedMap) any {
		return ReadsWholeDocument(Applies(get(a, "chunking").(string), get(a, "mode").(string), get(a, "batch").(bool)),
			get(a, "content").(string))
	}},
}

func canon(t testing.TB, v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{EnsureASCII: true})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestOracleScan(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	for _, tg := range targets {
		t.Run(tg.fn, func(t *testing.T) {
			r, n := oracletest.Rand(t), oracletest.N()
			args := make([]*pyjson.OrderedMap, n)
			calls := make([]oracle.BatchCall, n)
			for i := range args {
				args[i] = tg.gen(t, r)
				calls[i] = oracle.BatchCall{Fn: tg.fn, Args: json.RawMessage(canon(t, args[i]))}
			}
			res, err := pool.CallMany(context.Background(), calls, 200)
			if err != nil {
				t.Fatal(err)
			}
			diffs := 0
			for i, x := range res {
				if x.Err != nil {
					t.Fatalf("%s(%s): python raised %s: %s", tg.fn, calls[i].Args, x.Err.Class, x.Err.Msg)
				}
				v, err := pyjson.Loads(x.Raw)
				if err != nil {
					t.Fatal(err)
				}
				if got, want := canon(t, tg.local(t, args[i])), canon(t, v); got != want {
					if diffs++; diffs <= 5 {
						t.Errorf("%s(%.300s):\n go     %.400s\n python %.400s", tg.fn, calls[i].Args, got, want)
					}
				}
			}
			t.Logf("%s: %d cases, %d differing", tg.fn, n, diffs)
		})
	}
}
