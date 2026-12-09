//go:build oracle

package mock

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var textPieces = []string{
	"Anna", "Bob", "St", "Mr", "McDonald", "O'Brien", "Élan", "İstanbul", "Ärzte", "München", "ÀB", "Ab",
	"word", "x", "AB", "A", "Z", "a", "_", "_Ab", "Ab_", "Ab1", "1Ab", "Ab'", "東京", "北京", "Карина", "Ωmega",
	"Dž", "ǅungla", "ﬁne", "Ⅻ", "٣", "²", "F1", "F٣", "F", "[", "]", "[F1]", "[F12]", "[F٣]", "[F]", "[f1]",
	".", ". ", "..", "...", "3.30", "e.g.", "?", "!", ",", "-", ":", "\"", "'", "{", "}", "→", "✅", "🧠",
	" ", "  ", "\t", "\n", "\n\n", "\r", "\r\n", "\x0b", "\x0c", "\x1c", "\x1d", "\x1e", "\x1f", "\u0085",
	"\u00a0", "\u1680", "\u2000", "\u200b", "\u2028", "\u2029", "\u202f", "\u3000", "\ufeff", "\x00", "\x7f",
	"Extract facts from the following chunk.", "Event Date: Unknown", "Context: none",
	"Long enough sentence here", "Another one that is long",
}

func genText(r *rand.Rand, maxPieces int) string {
	var b strings.Builder
	for range r.IntN(maxPieces + 1) {
		b.WriteString(textPieces[r.IntN(len(textPieces))])
		if r.IntN(3) == 0 {
			b.WriteString(" ")
		}
	}
	return b.String()
}

func genFactLines(r *rand.Rand) string {
	var b strings.Builder
	for range r.IntN(8) {
		switch r.IntN(4) {
		case 0:
			b.WriteString(genText(r, 4))
		default:
			b.WriteString([]string{"[F1]", "[F2]", "[F10]", "[F٣]", "[F]", " [F3]", "[F4]"}[r.IntN(7)])
			b.WriteString([]string{"", " ", "   ", "\t", "\n", " \n", "\u00a0", "\u2028"}[r.IntN(8)])
			b.WriteString(genText(r, 4))
		}
		b.WriteString([]string{"\n", "\n", "\r\n", "", "\n\n", " "}[r.IntN(6)])
	}
	return b.String()
}

func genMessages(r *rand.Rand, text func() string) []llm.Message {
	n := r.IntN(4)
	msgs := make([]llm.Message, n)
	for i := range msgs {
		msgs[i] = llm.Message{Role: []string{"system", "user", "user", "assistant"}[r.IntN(4)], Content: text()}
	}
	return msgs
}

func asJSON(t testing.TB, v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		t.Fatalf("dumps: %v", err)
	}
	return s
}

func fromOracle(t testing.TB, raw json.RawMessage) string {
	v, err := pyjson.Loads(raw)
	if err != nil {
		t.Fatalf("oracle result: %v", err)
	}
	return asJSON(t, v)
}

func argMessages(a map[string]any) []llm.Message { return a["messages"].([]llm.Message) }

type target struct {
	name  string
	gen   func(r *rand.Rand) oracle.BatchCall
	local func(t *testing.T, a map[string]any) string
}

func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	targets := []target{
		{
			name: "BuildFacts",
			gen: func(r *rand.Rand) oracle.BatchCall {
				msgs := genMessages(r, func() string { return genText(r, 40) })
				return oracle.BatchCall{Fn: "mock.build_mock_facts", Args: map[string]any{"messages": msgs}}
			},
			local: func(t *testing.T, a map[string]any) string { return asJSON(t, BuildFacts(argMessages(a))) },
		},
		{
			name: "BuildConsolidation",
			gen: func(r *rand.Rand) oracle.BatchCall {
				msgs := genMessages(r, func() string { return genFactLines(r) })
				return oracle.BatchCall{Fn: "mock.build_mock_consolidation", Args: map[string]any{"messages": msgs}}
			},
			local: func(t *testing.T, a map[string]any) string {
				v, err := BuildConsolidation(argMessages(a), testModel{"_FactBatchResponse", validateFactBatch})
				if err != nil {
					t.Fatal(err)
				}
				return asJSON(t, v.(modelValue).dump)
			},
		},
		{
			name: "CompliantToolCall",
			gen: func(r *rand.Rand) oracle.BatchCall {
				names := []string{"recall", "search_observations", "search_mental_models", "expand", "done", "get_document"}
				tools := []any{}
				for range r.IntN(5) {
					tools = append(tools, map[string]any{"type": "function", "function": map[string]any{"name": names[r.IntN(len(names))]}})
				}
				choice := map[string]any{"mode": []string{"auto", "required"}[r.IntN(2)], "function_name": nil}
				if r.IntN(2) == 0 {
					choice = map[string]any{"mode": "named", "function_name": names[r.IntN(len(names))]}
				}
				msgs := genMessages(r, func() string { return genText(r, 80) })
				return oracle.BatchCall{Fn: "mock.compliant_tool_call", Args: map[string]any{"tools": tools, "tool_choice": choice, "messages": msgs}}
			},
			local: func(t *testing.T, a map[string]any) string {
				var tools []llm.Tool
				for _, x := range a["tools"].([]any) {
					tools = append(tools, llm.Tool{Name: x.(map[string]any)["function"].(map[string]any)["name"].(string)})
				}
				c := a["tool_choice"].(map[string]any)
				choice := llm.ToolChoice{Mode: llm.ToolChoiceMode(c["mode"].(string))}
				if fn, ok := c["function_name"].(string); ok {
					choice.FunctionName = fn
				}
				r := compliantToolCall(tools, choice, argMessages(a))
				var content any
				if r.Content != nil {
					content = *r.Content
				}
				calls := []any{}
				for _, tc := range r.ToolCalls {
					calls = append(calls, om("id", tc.ID, "name", tc.Name, "arguments", tc.Arguments))
				}
				return asJSON(t, om("content", content, "finish_reason", r.FinishReason, "tool_calls", calls))
			},
		},
	}
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			r, n := oracletest.Rand(t), oracletest.N()
			mismatches := 0
			for start := 0; start < n; start += 100000 {
				calls := make([]oracle.BatchCall, min(100000, n-start))
				for i := range calls {
					calls[i] = tg.gen(r)
				}
				res, err := pool.CallMany(context.Background(), calls, 500)
				if err != nil {
					t.Fatal(err)
				}
				for i, want := range res {
					a := calls[i].Args.(map[string]any)
					if want.Err != nil {
						t.Fatalf("case %d %v: %v", start+i, a, want.Err)
					}
					if w, g := fromOracle(t, want.Raw), tg.local(t, a); w != g {
						mismatches++
						if mismatches <= 10 {
							b, _ := json.Marshal(a)
							t.Errorf("case %d %.600s\npython %.800s\n    go %.800s", start+i, b, w, g)
						}
					}
				}
			}
			t.Logf("target %s: %d cases, %d mismatches", tg.name, n, mismatches)
		})
	}
}
