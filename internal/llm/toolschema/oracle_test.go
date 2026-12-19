//go:build oracle

package toolschema

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var (
	words = []string{"alpha", "beta", "the", "Привет", "мир", "日本語", "naïve", "Straße", "🧠", "{x}", "{{y}}",
		"`code`", "a|b", "\t", " ", "\ufeff", "\u200b", "'q'", `"dq"`, `back\slash`, "<b>", "&amp;", "\x00", "\x07",
		"\x7f", "\u2028", "\r\n", "\n", "\x1c", "\u0085", "f1", "o2", ". ", ".", "..", "Search memories. Use it first.",
		"3f2c1a9e-8b7d-4c6e-9a1b-2d3e4f5a6b7c"}
	toolNames = []string{"recall", "search_observations", "search_mental_models", "expand", "done", "get_mental_model"}
	propNames = []string{"query", "reason", "tags", "metadata", "max_tokens", "answer", "memory_ids", "observation_ids",
		"mental_model_ids", "markdown", "answer_found"}
)

func text(r *rand.Rand, lo, hi int) string {
	n := lo + r.IntN(hi-lo+1)
	parts := make([]string, n)
	for i := range parts {
		parts[i] = words[r.IntN(len(words))]
	}
	return strings.Join(parts, " ")
}

func om(kv ...any) *pyjson.OrderedMap { return object(kv...) }

func sample(r *rand.Rand, pool []string, k int) []string {
	p := r.Perm(len(pool))[:k]
	out := make([]string, k)
	for i, j := range p {
		out[i] = pool[j]
	}
	return out
}

func genTool(r *rand.Rand, name string) Tool {
	props := pyjson.NewOrderedMap()
	for _, p := range sample(r, propNames, r.IntN(6)) {
		switch r.IntN(7) {
		case 0:
			props.Set(p, om("type", "array", "items", om("type", "string"), "description", text(r, 0, 3)))
		case 1:
			if r.IntN(2) == 0 {
				props.Set(p, om("type", "object", "properties", om("k", om("type", "string"))))
			} else {
				props.Set(p, om("type", "object"))
			}
		case 2:
			props.Set(p, om("anyOf", []any{om("type", []string{"array", "object", "string"}[r.IntN(3)]), om("type", "null")}))
		case 3:
			props.Set(p, om("description", text(r, 0, 2), "type", "string"))
		default:
			props.Set(p, om("type", []string{"string", "integer", "boolean"}[r.IntN(3)], "description", text(r, 0, 4)))
		}
	}
	fn := pyjson.NewOrderedMap()
	if r.IntN(10) == 0 {
		fn.Set("description", text(r, 0, 3))
	}
	fn.Set("name", name)
	switch r.IntN(4) {
	case 0:
		fn.Set("description", "")
	case 1:
		fn.Set("description", text(r, 1, 5)+". "+text(r, 1, 5)+".")
	case 2:
		fn.Set("description", "Search memories. Use it first.")
	}
	if r.IntN(10) < 9 {
		keys := props.Keys()
		var req []any
		for _, k := range sample(r, keys, r.IntN(len(keys)+1)) {
			req = append(req, k)
		}
		params := om("type", "object", "properties", props, "required", append([]any{}, req...))
		switch r.IntN(12) {
		case 0:
			params = pyjson.NewOrderedMap()
		case 1:
			params = om("properties", props)
		case 2:
			params.Set("description", "x")
		}
		fn.Set("parameters", params)
		if r.IntN(15) == 0 {
			fn.Set("strict", true)
		}
	}
	if r.IntN(10) < 9 {
		return om("type", "function", "function", fn)
	}
	return fn
}

func genTools(r *rand.Rand) []Tool {
	names := sample(r, toolNames, 1+r.IntN(4))
	out := make([]Tool, len(names))
	for i, n := range names {
		out[i] = genTool(r, n)
	}
	if r.IntN(20) == 0 {
		out = append(out, genTool(r, names[0]))
	}
	return out
}

type choiceArg struct {
	c   ToolChoice
	arg *pyjson.OrderedMap
}

func genChoice(r *rand.Rand, ts []Tool) choiceArg {
	mode := []ToolChoiceMode{ToolChoiceAuto, ToolChoiceRequired, ToolChoiceNamed, ToolChoiceNamed, ToolChoiceNamed}[r.IntN(5)]
	if mode == ToolChoiceNamed {
		names := []string{"nope", " done"}
		for _, t := range ts {
			names = append(names, get(function(t), "name").(string))
		}
		n := names[r.IntN(len(names))]
		return choiceArg{ToolChoice{mode, n}, om("mode", string(mode), "function_name", n)}
	}
	if r.IntN(20) == 0 {
		return choiceArg{ToolChoice{mode, "x"}, om("mode", string(mode), "function_name", "x")}
	}
	return choiceArg{ToolChoice{Mode: mode}, om("mode", string(mode))}
}

func jvalue(r *rand.Rand, depth int) any {
	k := r.IntN(8)
	if depth >= 2 {
		k = r.IntN(5)
	}
	switch k {
	case 0:
		return nil
	case 1:
		return r.IntN(2) == 0
	case 2:
		return []any{int64(0), int64(-3), int64(7), int64(1) << 40, 1.5, math.Copysign(0, -1), 1e20}[r.IntN(7)]
	case 3, 4:
		return text(r, 0, 4)
	case 5:
		l := make([]any, r.IntN(4))
		for i := range l {
			l[i] = jvalue(r, depth+1)
		}
		return l
	}
	m := pyjson.NewOrderedMap()
	for range r.IntN(4) {
		m.Set([]string{"a", "query", "reason", "tags", "k", "ü"}[r.IntN(6)], jvalue(r, depth+1))
	}
	return m
}

func dumps(v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		panic(err)
	}
	return s
}

func genReply(r *rand.Rand, ts []Tool) string {
	names := []string{"nope"}
	for _, t := range ts {
		names = append(names, get(function(t), "name").(string))
	}
	name := names[r.IntN(len(names))]
	args := pyjson.NewOrderedMap()
	for _, k := range sample(r, []string{"query", "reason", "tags", "answer", "x"}, r.IntN(4)) {
		args.Set(k, jvalue(r, 0))
	}
	switch r.IntN(11) {
	case 9:
		call := dumps(om("name", name, "arguments", args))
		return dumps(om("call", []string{"", " ", "\n"}[r.IntN(3)]+call+[]string{"", "}", "}}", " x", "]"}[r.IntN(5)]))
	case 10:
		return dumps(om("call", []string{"recall editors", "", "[1]", `"recall"`, "{bad", "null", `{"name": "recall"`}[r.IntN(7)], "x", r.IntN(2)))
	case 0:
		return dumps(om("call", om("name", name, "arguments", args)))
	case 1:
		return dumps(args)
	case 2:
		return dumps(om(name, args))
	case 3:
		return dumps(om("call", om("name", name, "arguments", dumps(args))))
	case 4:
		return dumps(om("call", om("name", name, "answer", "x")))
	case 5:
		return []string{"", "not json", `{"call": {"name": "recall", "arguments": {"query": "cut`, "null", `"s"`, "[]"}[r.IntN(6)]
	case 6:
		return dumps(om("call", om("arguments", args)))
	case 7:
		return dumps(om("call", om("name", []any{"", nil, false, name}[r.IntN(4)], "arguments", args)))
	}
	return dumps([]any{args})
}

func genMessages(r *rand.Rand) []any {
	var out []any
	if r.IntN(10) < 7 {
		out = append(out, om("role", "system", "content", text(r, 0, 6)))
	}
	for range r.IntN(6) {
		switch r.IntN(6) {
		case 0:
			out = append(out, om("role", "user", "content", text(r, 0, 6)))
		case 1:
			out = append(out, om("role", "user", "content", []any{om("type", "text", "text", text(r, 0, 4)),
				om("type", "image_url", "image_url", om("url", "x"))}))
		case 2:
			calls := make([]any, 1+r.IntN(2))
			for i := range calls {
				args := []any{dumps(om("query", text(r, 0, 3))), "{bad", om("query", "q"), nil}[r.IntN(4)]
				fn := om("name", toolNames[r.IntN(len(toolNames))], "arguments", args)
				if args == nil && r.IntN(2) == 0 {
					fn = om("name", toolNames[r.IntN(len(toolNames))])
				}
				calls[i] = om("id", []string{"call_0", "call_1", ""}[r.IntN(3)], "type", "function", "function", fn)
			}
			m := om("role", "assistant")
			switch r.IntN(4) {
			case 0:
				m.Set("content", nil)
			case 1:
				m.Set("content", "")
			case 2:
				m.Set("content", text(r, 0, 3))
			}
			m.Set("tool_calls", calls)
			out = append(out, m)
		case 3:
			m := om("role", "tool")
			if r.IntN(5) > 0 {
				m.Set("tool_call_id", []string{"call_0", "call_1", "zz", ""}[r.IntN(4)])
			}
			m.Set("content", []any{nil, text(r, 0, 8)}[r.IntN(2)])
			if r.IntN(10) < 3 {
				m.Set("name", []string{"recall", "done", ""}[r.IntN(3)])
			}
			out = append(out, m)
		case 4:
			out = append(out, om("content", text(r, 0, 6), "role", "assistant", "extra", int64(1)))
		default:
			out = append(out, om("role", "user"))
		}
	}
	return out
}

func toolList(ts []Tool) []any {
	out := make([]any, len(ts))
	for i, t := range ts {
		out[i] = t
	}
	return out
}

type rawArgs struct{ m *pyjson.OrderedMap }

func (a rawArgs) MarshalJSON() ([]byte, error) { return []byte(dumps(a.m)), nil }

type tcase struct {
	fn   string
	args *pyjson.OrderedMap
	// run is the Go answer: a JSON value, or an error whose PyClass and text Python must raise.
	run func() (any, error)
}

func optStr(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func callsValue(calls []ToolCall) any {
	out := make([]any, len(calls))
	for i, c := range calls {
		id := c.ID[:len(c.ID)-12] + strings.Repeat("0", 12)
		out[i] = om("id", id, "name", c.Name, "arguments", c.Arguments)
	}
	return out
}

func genCase(r *rand.Rand) tcase {
	ts := genTools(r)
	switch r.IntN(7) {
	case 0:
		ch := genChoice(r, ts)
		return tcase{"reflect.tvs_response_schema", om("tools", toolList(ts), "tool_choice", ch.arg), func() (any, error) {
			if err := ch.c.Validate(); err != nil {
				return nil, err
			}
			h, err := ResponseSchema(ts, ch.c)
			if err != nil {
				return nil, err
			}
			return om("name", h.Name, "schema", h.Schema), nil
		}}
	case 1:
		ch := genChoice(r, ts)
		asCall := r.IntN(2) == 0
		return tcase{"reflect.tvs_turn_request", om("tools", toolList(ts), "tool_choice", ch.arg, "as_call", asCall), func() (any, error) {
			if err := ch.c.Validate(); err != nil {
				return nil, err
			}
			return TurnRequest(ts, ch.c, asCall)
		}}
	case 2, 3:
		ch := genChoice(r, ts)
		content := genReply(r, ts)
		fn := "reflect.tvs_calls_from_reply"
		if r.IntN(2) == 0 {
			fn = "reflect.tvs_reply_violation"
		}
		return tcase{fn, om("content", content, "tools", toolList(ts), "tool_choice", ch.arg), func() (any, error) {
			if err := ch.c.Validate(); err != nil {
				return nil, err
			}
			calls, err := CallsFromReply(&content, ts, ch.c)
			if err != nil {
				return nil, err
			}
			if fn == "reflect.tvs_calls_from_reply" {
				return callsValue(calls), nil
			}
			return optStr(ReplyViolation(&content, calls, ts)), nil
		}}
	case 4:
		calls := make([]any, r.IntN(3))
		for i := range calls {
			args := []any{dumps(om("query", text(r, 0, 3))), om("query", "q"), "{bad", nil, "[1, 2]"}[r.IntN(5)]
			fn := om("name", append(cloneStrings(toolNames), "")[r.IntN(len(toolNames)+1)], "arguments", args)
			switch r.IntN(10) {
			case 0:
				calls[i] = om("id", "x")
			case 1:
				calls[i] = om("function", nil)
			default:
				calls[i] = om("function", fn)
			}
		}
		schema := r.IntN(100) < 85
		return tcase{"reflect.tvs_native_call_reply", om("schema_format", schema, "tool_calls", calls), func() (any, error) {
			return optStr(NativeCallReply(schema, calls)), nil
		}}
	case 5:
		msgs := genMessages(r)
		keep := r.IntN(2) == 0
		return tcase{"reflect.tvs_as_text_messages", om("messages", msgs, "tools", toolList(ts), "keep_parts", keep), func() (any, error) {
			return AsTextMessages(DeepCopy(msgs).([]any), ts, keep), nil
		}}
	}
	msgs := genMessages(r)
	if len(msgs) == 0 {
		msgs = []any{om("role", "system", "content", "s")}
	}
	req := text(r, 0, 5)
	return tcase{"reflect.tvs_with_cached_turn_request", om("messages", msgs, "request", req), func() (any, error) {
		return WithCachedTurnRequest(DeepCopy(msgs).([]any), req), nil
	}}
}

func cloneStrings(s []string) []string { return append([]string(nil), s...) }

func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{Procs: 2})
	r, n := oracletest.Rand(t), oracletest.N()
	cases := make([]tcase, n)
	calls := make([]oracle.BatchCall, n)
	for i := range cases {
		cases[i] = genCase(r)
		calls[i] = oracle.BatchCall{Fn: cases[i].fn, Args: rawArgs{cases[i].args}}
	}
	res, err := pool.CallMany(context.Background(), calls, 500)
	if err != nil {
		t.Fatal(err)
	}
	mismatches, raised := 0, 0
	perFn := map[string]int{}
	for i, py := range res {
		c := cases[i]
		perFn[c.fn]++
		gv, gerr := c.run()
		var want, got string
		var oe *oracle.Error
		switch {
		case py.Err != nil && errors.As(py.Err, &oe):
			raised++
			want = "raise " + oe.Class + ": " + oe.Msg
		case py.Err != nil:
			t.Fatalf("case %d: %v", i, py.Err)
		default:
			v, err := pyjson.Loads(py.Raw)
			if err != nil {
				t.Fatal(err)
			}
			want = dumps(v)
		}
		if gerr != nil {
			var e *Error
			if !errors.As(gerr, &e) {
				t.Fatalf("case %d: unclassed error %v", i, gerr)
			}
			got = "raise " + e.Class + ": " + e.Msg
		} else {
			got = dumps(gv)
		}
		if want != got {
			mismatches++
			if mismatches <= 10 {
				t.Errorf("case %d %s\nargs   %.1500s\npython %.1500s\n    go %.1500s", i, c.fn, dumps(c.args), want, got)
			}
		}
	}
	b, _ := json.Marshal(perFn)
	t.Logf("%d cases (%s), %d raised in Python, %d mismatches", n, b, raised, mismatches)
}
