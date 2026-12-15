//go:build oracle

package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var pieces = []string{
	"a", "Z", " ", "0", "x y", "ü", "Привет", "東京", "🧠", " ", " ", "￾", "\x7f",
	`\n`, `\t`, `\r`, `\"`, `\\`, `/`, `\u0000`, `\u0007`, `\u000b`, `\u000c`, `\u001f`, `\u007f`, `\u0085`,
	`\ud800`, `\udbff`, `\udc00`, `\udfff`, `😀`, `\ud83d`, `\ude00`, `\ud800\ud800`,
}

func genString(r *rand.Rand) string {
	var b strings.Builder
	b.WriteByte('"')
	for range r.IntN(8) {
		b.WriteString(pieces[r.IntN(len(pieces))])
	}
	b.WriteByte('"')
	return b.String()
}

func genJSON(r *rand.Rand, depth int) string {
	k := r.IntN(10)
	if depth > 3 {
		k = r.IntN(6)
	}
	switch {
	case k < 4:
		return genString(r)
	case k == 4:
		return []string{"null", "true", "false", "0", "-12", "1.5", "1e-05", "123456789012345678901234567890", "2.0"}[r.IntN(9)]
	case k == 5:
		return fmt.Sprint(r.Float64() * math.Pow(10, float64(r.IntN(30)-15)))
	case k < 8:
		parts := make([]string, r.IntN(5))
		for i := range parts {
			parts[i] = genJSON(r, depth+1)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	default:
		parts := make([]string, r.IntN(5))
		for i := range parts {
			key := genString(r)
			if r.IntN(3) == 0 {
				key = []string{`"a"`, `"a\u0000"`, `"\u0001a"`, `"a\ud800"`}[r.IntN(4)]
			}
			parts[i] = key + ": " + genJSON(r, depth+1)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
}

func dumps(t testing.TB, v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		t.Fatalf("dumps: %v", err)
	}
	return s
}

func localSanitize(t testing.TB, text string) string {
	v, err := pyjson.LoadsString(text)
	if err != nil {
		t.Fatalf("loads %q: %v", text, err)
	}
	return dumps(t, SanitizeValue(v))
}

func pythonValue(t testing.TB, raw json.RawMessage) string {
	v, err := pyjson.Loads(raw)
	if err != nil {
		t.Fatalf("oracle result: %v", err)
	}
	return dumps(t, fromWire(v))
}

// fromWire turns the oracle's {"$f64": bits} encoding of non-finite floats back into float64.
func fromWire(v any) any {
	switch x := v.(type) {
	case []any:
		for i := range x {
			x[i] = fromWire(x[i])
		}
	case *pyjson.OrderedMap:
		if bits, ok := x.Get("$f64"); ok && x.Len() == 1 {
			if s, ok := bits.(string); ok {
				if u, err := strconv.ParseUint(s, 16, 64); err == nil {
					return math.Float64frombits(u)
				}
			}
		}
		for _, k := range x.Keys() {
			e, _ := x.Get(k)
			x.Set(k, fromWire(e))
		}
	}
	return v
}

type target struct {
	name  string
	gen   func(r *rand.Rand) oracle.BatchCall
	local func(t *testing.T, c oracle.BatchCall) string
	want  func(t *testing.T, raw json.RawMessage) string
}

func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	targets := []target{
		{
			name: "SanitizeValue",
			gen: func(r *rand.Rand) oracle.BatchCall {
				return oracle.BatchCall{Fn: "llm.sanitize_value", Args: map[string]any{"json_text": genJSON(r, 0)}}
			},
			local: func(t *testing.T, c oracle.BatchCall) string {
				return localSanitize(t, c.Args.(map[string]any)["json_text"].(string))
			},
			want: func(t *testing.T, raw json.RawMessage) string { return pythonValue(t, raw) },
		},
		{
			name: "ReaskMessages",
			gen: func(r *rand.Rand) oracle.BatchCall {
				msgs := make([]Message, r.IntN(3))
				for i := range msgs {
					msgs[i] = Message{Role: []string{"system", "user", "assistant"}[r.IntN(3)], Content: fmt.Sprint("m", i, "ü")}
				}
				args := map[string]any{"messages": msgs, "correction": []string{"", "fix it", "Исправь\n"}[r.IntN(3)]}
				switch r.IntN(3) {
				case 0:
					args["reply_text"] = []string{"", "raw", "{not json"}[r.IntN(3)]
				case 1:
					args["reply_json_text"] = strings.NewReplacer(`\ud800`, "", `\udbff`, "", `\udc00`, "", `\udfff`, "",
						`😀`, "x", `\ud83d`, "", `\ude00`, "").Replace(genJSON(r, 0))
				}
				return oracle.BatchCall{Fn: "llm.reask_messages", Args: args}
			},
			local: func(t *testing.T, c oracle.BatchCall) string {
				a := c.Args.(map[string]any)
				var reply any
				if s, ok := a["reply_text"]; ok {
					reply = s
				} else if s, ok := a["reply_json_text"]; ok {
					v, err := pyjson.LoadsString(s.(string))
					if err != nil {
						t.Fatal(err)
					}
					reply = v
				}
				out, err := ReaskMessages(a["messages"].([]Message), reply, a["correction"].(string))
				if err != nil {
					return "error: " + err.Error()
				}
				b, _ := json.Marshal(out)
				return string(b)
			},
			want: func(t *testing.T, raw json.RawMessage) string {
				var m []Message
				if err := json.Unmarshal(raw, &m); err != nil {
					t.Fatal(err)
				}
				b, _ := json.Marshal(m)
				return string(b)
			},
		},
		{
			name: "ScopeOperation",
			gen: func(r *rand.Rand) oracle.BatchCall {
				scopes := []string{"", "memory", "retain", "retain_extract_facts", "reflect", "reflect_tool_call", "consolidation",
					"refresh_mental_model", "dry_run_refresh_mental_model_x", "mental_model_delta_ops", "final_rewrite", "Retain", "verification"}
				args := map[string]any{"scope": scopes[r.IntN(len(scopes))]}
				if r.IntN(2) == 0 {
					args["operation"] = scopes[r.IntN(len(scopes))]
				}
				return oracle.BatchCall{Fn: "llm.scope_operation", Args: args}
			},
			local: func(t *testing.T, c oracle.BatchCall) string {
				a := c.Args.(map[string]any)
				op, _ := a["operation"].(string)
				got := ScopeOperation(a["scope"].(string), op)
				if got == "" {
					return "null"
				}
				return fmt.Sprintf("%q", got)
			},
			want: func(t *testing.T, raw json.RawMessage) string { return string(raw) },
		},
		{
			name: "JitteredBackoff",
			gen: func(r *rand.Rand) oracle.BatchCall {
				return oracle.BatchCall{Fn: "llm.jittered_backoff", Args: map[string]any{
					"attempt": r.IntN(70), "initial": []float64{0.1, 0.5, 1, 2.5, r.Float64() * 5}[r.IntN(5)],
					"max": []float64{4, 30, 60, r.Float64() * 100}[r.IntN(4)], "u": r.Float64(),
				}}
			},
			local: func(t *testing.T, c oracle.BatchCall) string {
				a := c.Args.(map[string]any)
				u := a["u"].(float64)
				got := JitteredBackoff(a["attempt"].(int), a["initial"].(float64), a["max"].(float64), func() float64 { return u })
				return fmt.Sprint(math.Float64bits(got))
			},
			want: func(t *testing.T, raw json.RawMessage) string {
				var f float64
				if err := json.Unmarshal(raw, &f); err != nil {
					t.Fatal(err)
				}
				return fmt.Sprint(math.Float64bits(f))
			},
		},
	}
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			r, n := oracletest.Rand(t), oracletest.N()
			calls := make([]oracle.BatchCall, n)
			for i := range n {
				calls[i] = tg.gen(r)
			}
			res, err := pool.CallMany(context.Background(), calls, 500)
			if err != nil {
				t.Fatal(err)
			}
			mismatches := 0
			for i, want := range res {
				if want.Err != nil {
					t.Fatalf("case %d %v: %v", i, calls[i].Args, want.Err)
				}
				w, g := tg.want(t, want.Raw), tg.local(t, calls[i])
				if w != g {
					mismatches++
					if mismatches <= 10 {
						a, _ := json.Marshal(calls[i].Args)
						t.Errorf("case %d %.500s\npython %.500s\n    go %.500s", i, a, w, g)
					}
				}
			}
			t.Logf("target %s: %d cases, %d mismatches", tg.name, n, mismatches)
		})
	}
}

// FuzzDiffSanitizeValue compares SanitizeValue with the oracle on fuzzer-built JSON texts.
func FuzzDiffSanitizeValue(f *testing.F) {
	pool := oracletest.Pool(f, oracle.Options{Procs: 1})
	for _, s := range []string{`"a\u0000b"`, `{"a\ud800": ["\udc00", 1.5]}`, `"😀\u007f"`, `[{"a": 1, "a\u0001": 2}]`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if !utf8.ValidString(text) {
			return
		}
		if _, err := pyjson.LoadsString(text); err != nil {
			return
		}
		raw, err := pool.Call(context.Background(), "llm.sanitize_value", map[string]any{"json_text": text})
		if err != nil {
			return
		}
		if w, g := pythonValue(t, raw), localSanitize(t, text); w != g {
			t.Errorf("text %q\npython %s\n    go %s", text, w, g)
		}
	})
}
