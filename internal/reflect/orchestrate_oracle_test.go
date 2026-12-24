//go:build oracle

package reflect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/decision"
	"github.com/nkopylov/hindsight-go-port/internal/doc"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	knowledge "github.com/nkopylov/hindsight-go-port/internal/knowledge/service"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	reflectp "github.com/nkopylov/hindsight-go-port/internal/prompts/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

type obj = map[string]any

func runtimeError(msg string) error { return &pyerrors.Error{Class: "RuntimeError", Msg: msg} }

// script gives its items in order, the last one repeating.
type script struct {
	mu    sync.Mutex
	items []any
	n     int
}

func (s *script) next() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	item := s.items[min(s.n, len(s.items)-1)]
	s.n++
	return item
}

// scriptedRun is the LLM, the tools and the decision model of one case.
type scriptedRun struct {
	free, done, named, verdicts script
	plain                       []any
	pruneFails                  bool
	mu                          sync.Mutex
	turns, calls, asked, used   []any
}

func (s *scriptedRun) log(to *[]any, entry ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	*to = append(*to, entry)
}

func messageValues(msgs []llm.Message) []any {
	out := make([]any, len(msgs))
	for i, m := range msgs {
		out[i] = messageValue(m)
	}
	return out
}

func toolNames(l []llm.Tool) []any {
	out := []any{}
	for _, t := range l {
		out = append(out, t.Name)
	}
	return out
}

func loads(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	out, err := pyjson.LoadsString(string(b))
	if err != nil {
		panic(err)
	}
	return out
}

func (s *scriptedRun) CallWithTools(_ context.Context, p llm.ToolCallParams) (*llm.ToolCallResult, error) {
	name, from := p.ToolChoice.FunctionName, &s.free
	choice := name
	switch name {
	case "":
		choice = string(p.ToolChoice.Mode)
	case "done":
		from = &s.done
	default:
		from = &s.named
	}
	s.log(&s.turns, p.Scope, choice, toolNames(p.Tools), toolNames(p.DeclaredTools), p.MaxCompletionTokens, messageValues(p.Messages))
	reply := from.next().(obj)
	if e, ok := reply["error"]; ok {
		return nil, runtimeError(e.(string))
	}
	res := &llm.ToolCallResult{FinishReason: reply["finish"].(string), InputTokens: 10, OutputTokens: 1}
	if t, ok := reply["text"].(string); ok {
		res.Content = &t
	}
	calls, _ := reply["calls"].([]any)
	for _, c := range calls {
		c := c.([]any)
		res.ToolCalls = append(res.ToolCalls, llm.ToolCall{ID: c[0].(string), Name: c[1].(string), Arguments: loads(c[2]).(*pyjson.OrderedMap)})
	}
	return res, nil
}

func (s *scriptedRun) Call(_ context.Context, r llm.CallParams) (llm.Result, error) {
	s.log(&s.calls, r.Scope, r.MaxCompletionTokens, r.Temperature, messageValues(r.Messages))
	content, err := pyjson.Dumps(r.Messages[len(r.Messages)-1].ContentValue(), pyjson.Options{EnsureASCII: true})
	if err != nil {
		return llm.Result{}, err
	}
	reply := s.plain[int(crc32.ChecksumIEEE([]byte(content)))%len(s.plain)]
	if reply == nil {
		return llm.Result{}, runtimeError("no reply")
	}
	return llm.Result{Content: reply, Usage: llm.TokenUsage{InputTokens: 5, OutputTokens: 2}}, nil
}
func (s *scriptedRun) VerifyConnection(context.Context) error { return nil }
func (s *scriptedRun) SupportsAttemptScopedConcurrency() bool { return false }
func (s *scriptedRun) Cleanup() error                         { return nil }

func (s *scriptedRun) Sufficient(_ context.Context, query, evidence string, pictures []decision.Picture) (bool, error) {
	labels := []any{}
	for _, p := range pictures {
		labels = append(labels, p.Label)
	}
	s.log(&s.asked, "sufficient", query, evidence, labels)
	if v, ok := s.verdicts.next().(bool); ok {
		return v, nil
	}
	return false, runtimeError("no verdict")
}

func (s *scriptedRun) Rank(_ context.Context, query string, docs []string, _ decision.RankOptions) ([]float64, error) {
	s.log(&s.asked, "prune", query, docs)
	if s.pruneFails {
		return nil, runtimeError("no ranks")
	}
	out := make([]float64, len(docs))
	for i, d := range docs {
		out[i] = float64(crc32.ChecksumIEEE([]byte(d)) % 3)
	}
	return out, nil
}

func (s *scriptedRun) tools(scripts obj) ToolFuncs {
	run := func(name string) func(args ...any) (*pyjson.OrderedMap, []knowledge.Picture, error) {
		from := &script{items: scripts[name].([]any)}
		return func(args ...any) (*pyjson.OrderedMap, []knowledge.Picture, error) {
			s.log(&s.used, append([]any{name}, args...)...)
			item := from.next().(obj)
			if e, ok := item["raise"]; ok {
				return nil, nil, runtimeError(e.(string))
			}
			out := pyjson.NewOrderedMap()
			for k, v := range loads(item).(*pyjson.OrderedMap).All() {
				if k != "pictures" {
					out.Set(k, v)
				}
			}
			var pictures []knowledge.Picture
			labels, _ := item["pictures"].([]any)
			for _, l := range labels {
				pictures = append(pictures, knowledge.Picture{Label: l.(string), MediaType: "image/png", Data: []byte(l.(string))})
			}
			return out, pictures, nil
		}
	}
	pages, read, obs, recall, expand := run("search_mental_models"), run("read_mental_models"), run("search_observations"), run("recall"), run("expand")
	text := func(o *pyjson.OrderedMap, _ []knowledge.Picture, err error) (*pyjson.OrderedMap, error) {
		return o, err
	}
	return ToolFuncs{
		SearchMentalModels: func(_ context.Context, q any, n int) (*pyjson.OrderedMap, error) { return text(pages(q, n)) },
		ReadMentalModels:   func(_ context.Context, ids []any, n int) (*pyjson.OrderedMap, error) { return text(read(ids, n)) },
		SearchObservations: func(_ context.Context, q any, n int) (*pyjson.OrderedMap, error) { return text(obs(q, n)) },
		Recall: func(_ context.Context, q any, n, c int) (*pyjson.OrderedMap, []knowledge.Picture, error) {
			return recall(q, n, c)
		},
		Expand: func(_ context.Context, ids []any) (*pyjson.OrderedMap, error) { return text(expand(ids)) },
	}
}

// caseGen builds random scripts.
type caseGen struct{ *rand.Rand }

func (g caseGen) odds(n int) bool { return g.IntN(n) == 0 }

func (g caseGen) pick(l ...any) any { return l[g.IntN(len(l))] }

func (g caseGen) list(n int, f func(i int) any) []any {
	out := []any{}
	for i := range n {
		out = append(out, f(i))
	}
	return out
}

func (g caseGen) item(prefix string) obj {
	n := g.IntN(12)
	o := obj{"id": fmt.Sprintf("%s-%d", prefix, n), "text": g.pick("Alice lives in Oslo.", "Боб moved", "short", "\"q\" & <b>").(string) + fmt.Sprint(n)}
	for _, k := range []string{"occurred_start", "occurred_end", "mentioned_at"} {
		if g.odds(3) {
			o[k] = g.pick("2026-05-01T00:00:00+00:00", "2026-05-02T10:30:00+00:00", "2026-06-01")
		}
	}
	return o
}

func (g caseGen) output(tool string) any {
	switch g.IntN(25) {
	case 0:
		return obj{"error": "no luck"}
	case 1:
		return obj{"raise": "database gone"}
	}
	switch tool {
	case "search_mental_models":
		fresh := g.odds(2)
		return obj{"query": "q", "mental_models": g.list(g.IntN(3), func(int) any {
			n := g.IntN(4)
			m := obj{"id": fmt.Sprintf("mm-%d", n), "name": "Page", "is_stale": !fresh && g.odds(2)}
			m[g.pick("content", "content", "snippet").(string)] = g.pick("Alice's page", "Алиса", "Alice's page", "")
			return m
		})}
	case "read_mental_models":
		return obj{"mental_models": g.list(g.IntN(2), func(int) any { return obj{"id": "mm-9", "content": "the whole page"} })}
	case "search_observations":
		facts := obj{}
		for i := range g.IntN(4) {
			facts[fmt.Sprintf("mem-%d", i)] = obj{"id": fmt.Sprintf("mem-%d", i), "text": "source"}
		}
		return obj{"observations": g.list(g.IntN(4), func(int) any {
			o := g.item("obs")
			o["source_fact_ids"] = g.list(g.IntN(3), func(i int) any { return fmt.Sprintf("mem-%d", i) })
			return o
		}), "source_facts": facts}
	case "recall":
		o := obj{"memories": g.list(g.IntN(5), func(int) any { return g.item("mem") })}
		if g.odds(2) {
			chunks := obj{}
			for range g.IntN(3) {
				n := g.IntN(5)
				chunks[fmt.Sprintf("chunk-%d", n)] = obj{"chunk_text": fmt.Sprint("passage ", n), "mentioned_at": "2026-05-02T10:30:00+00:00"}
			}
			o["chunks"] = chunks
		}
		if g.odds(8) {
			o["pictures"] = []any{"Picture " + fmt.Sprint(g.IntN(9))}
		}
		return o
	}
	return obj{"memories": g.list(g.IntN(2), func(int) any { return g.item("mem") })}
}

func (g caseGen) doneCall() any {
	args := obj{"answer": g.pick("Oslo.", "In Oslo [f1].", "Осло"), "memory_ids": []any{"f1", "f2", "mem-1"}, "observation_ids": []any{"o1"}}
	switch g.IntN(10) {
	case 0:
		args = obj{"answer_found": false, "answer": g.pick("", "nothing")}
	case 1:
		args = obj{"answer_found": true}
	case 2, 3:
		args = obj{"_raw": g.pick(`{"answer": "A", "memory_ids": ["mem`, `{"answer": "whole"}`, `{"answer": "tail",}`)}
	case 4:
		args = obj{"markdown": "# Alice\n\nLives in Oslo."}
	}
	return []any{g.pick("d", "d", ""), g.pick("done", "done", "functions.done"), args}
}

func (g caseGen) turn(kind string) any {
	finish := g.pick("tool_calls", "tool_calls", "stop", "length")
	search := func() any {
		name := g.pick("recall", "recall", "search_observations", "search_mental_models")
		args := obj{"query": g.pick("Alice's address", "Осло", "Alice's address", ""), "reason": "why"}
		if g.odds(5) {
			args["max_tokens"] = g.pick(100, 3000, "x")
		}
		return []any{g.pick("r", "s", ""), name, args}
	}
	extra := func() any {
		return g.pick([]any{"e", "expand", obj{"memory_ids": []any{"f1"}}}, []any{"p", "read_mental_models", obj{"mental_model_ids": []any{"p1"}}},
			[]any{"x", "browse", obj{"url": "u"}})
	}
	calls := []any{search()}
	switch n := g.IntN(20); {
	case n == 0:
		return obj{"error": g.pick("overloaded", "maximum context length exceeded")}
	case n == 1:
		return obj{"text": "Alice lives in Oslo.", "finish": "stop"}
	case kind == "done":
		calls = []any{g.doneCall()}
	case kind == "named" && n < 14:
	case n < 6:
		calls = append(calls, extra())
	case n < 8:
		calls = []any{extra()}
	case n < 11:
		calls = []any{[]any{"a", "answer_ready", obj{"answer_found": !g.odds(3)}}}
	case n < 12:
		calls = append(calls, []any{"a", "answer_ready", obj{"answer_found": true}})
	case n < 17:
		calls = []any{g.doneCall()}
	case n < 18:
		calls = append(calls, g.doneCall())
	}
	return obj{"calls": calls, "finish": finish}
}

func sortedJSON(t *testing.T, l []any) []any {
	out := make([]any, len(l))
	keys := make([]string, len(l))
	for i, v := range l {
		keys[i] = jsonOf(t, v)
	}
	slices.Sort(keys)
	for i, k := range keys {
		if err := json.Unmarshal([]byte(k), &out[i]); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func plainMaps(v any) any {
	switch x := v.(type) {
	case *pyjson.OrderedMap:
		out := obj{}
		for k, e := range x.All() {
			out[k] = plainMaps(e)
		}
		return out
	case obj:
		out := obj{}
		for k, e := range x {
			out[k] = plainMaps(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = plainMaps(e)
		}
		return out
	}
	return v
}

func jsonOf(t *testing.T, v any) string {
	var plain any
	b, err := json.Marshal(plainMaps(v))
	if err == nil {
		err = json.Unmarshal(b, &plain)
	}
	if err == nil {
		b, err = json.Marshal(plain)
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The original reads the real clock.
var promptMinute = regexp.MustCompile(`The current date and time is [-0-9]+ [0-9:]+`)

// Every request to the LLM, the tools and the decision model, and how the run ends, equal the original's.
func TestOracleOrchestrated(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	g := caseGen{oracletest.Rand(t)}
	enc, err := tokenizer.Get("o200k_base")
	if err != nil {
		t.Fatal(err)
	}
	ends, name := map[string]int{}, "T"
	for i := range oracletest.Cases(t) {
		many := func(n int, f func(int) any) []any { return g.list(1+g.IntN(n), f) }
		in := obj{
			"query": g.pick("Where does Alice live?", "Где Алиса?"), "context": g.pick("", " ", "The plan: move.", strings.Repeat("длинный ", 900)),
			"decision": !g.odds(8), "abstain": g.odds(4), "as_document": g.odds(4), "pages": !g.odds(4), "observations": !g.odds(5), "recall": !g.odds(6),
			"budget": g.pick("low", "mid", "high"), "max_iterations": 1 + g.IntN(7), "max_context_tokens": g.pick(100000, 100000, 100000, 3000, 1800),
			"recall_max_tokens": g.pick(2048, 9000), "max_llm_calls": g.pick(nil, nil, nil, 3), "prune_fails": g.odds(6),
			"free": many(6, func(int) any { return g.turn("free") }), "done": many(2, func(int) any { return g.turn("done") }),
			"named":    many(3, func(int) any { return g.turn("named") }),
			"plain":    many(3, func(int) any { return g.pick("Alice address", "\" quoted\"", " Oslo ", "", nil) }),
			"verdicts": many(4, func(int) any { return g.pick(true, false, false, false, nil) }),
		}
		scripts := obj{}
		for _, name := range []string{"search_mental_models", "read_mental_models", "search_observations", "recall", "expand"} {
			scripts[name] = many(4, func(int) any { return g.output(name) })
		}
		in["tools"] = scripts
		raw, err := pool.Call(context.Background(), "reflect.orchestrated", in)
		if err != nil {
			t.Fatal(err)
		}
		var py struct {
			Turns, Calls, Asked, Used []any
			Result                    obj
		}
		if err := json.Unmarshal(raw, &py); err != nil {
			t.Fatal(err)
		}

		run := &scriptedRun{free: script{items: in["free"].([]any)}, done: script{items: in["done"].([]any)}, named: script{items: in["named"].([]any)},
			verdicts: script{items: in["verdicts"].([]any)}, plain: in["plain"].([]any), pruneFails: in["prune_fails"].(bool)}
		p := Params{LLM: &llm.Provider{Name: "fake", Model: "fake-1", Impl: run}, BankID: "b", Query: in["query"].(string), Context: in["context"].(string),
			Profile: reflectp.BankProfile{Name: &name, Mission: "M"}, Tools: run.tools(scripts), MaxIterations: in["max_iterations"].(int),
			HasMentalModels: in["pages"].(bool), IncludeObservations: in["observations"].(bool), IncludeRecall: in["recall"].(bool),
			Budget: in["budget"].(string), MaxContextTokens: in["max_context_tokens"].(int), StoreDocumentText: true,
			AnswerAsDocument: in["as_document"].(bool), Abstain: in["abstain"].(bool), Encoding: enc,
			ToolLimits: &ToolLimits{RecallMaxTokens: in["recall_max_tokens"].(int), RecallChunkMaxTokens: 1000, ObservationsMaxTokens: 5000, MentalModelsReadMaxTokens: 6000}}
		if in["decision"].(bool) {
			p.Decision = run
		}
		if n, ok := in["max_llm_calls"].(int); ok {
			p.MaxLLMCalls = &n
		}
		temp := 0.9
		p.Temperature = &temp
		res, err := Run(context.Background(), p)
		var got obj
		if err != nil {
			got = obj{"class": pyerrors.Class(err), "error": pyerrors.Str(err)}
			if inv := (*doc.SectionsInvalidError)(nil); errors.As(err, &inv) {
				got["class"] = "DocumentSectionsInvalidError"
			}
			ends[got["class"].(string)]++
		} else {
			scopes, trace := []string{}, []any{}
			for _, c := range res.LLMTrace {
				scopes = append(scopes, c.Scope)
			}
			slices.Sort(scopes)
			for _, c := range res.ToolTrace {
				trace = append(trace, []any{c.Tool, c.Input, c.Output, c.Iteration})
			}
			ids := func(l []string) []string { return append([]string{}, l...) }
			got = obj{"text": res.Text, "iterations": res.Iterations, "tools_called": res.ToolsCalled, "abstained": res.Abstained, "scopes": scopes,
				"trace": trace, "cited": []any{ids(res.UsedMemoryIDs), ids(res.UsedMentalModelIDs), ids(res.UsedObservationIDs)},
				"tokens": []any{res.Usage.InputTokens, res.Usage.OutputTokens}}
			for _, s := range slices.Compact(slices.Clone(scopes)) {
				ends[s]++
			}
		}
		for _, d := range []struct {
			what    string
			py, go_ any
		}{{"turns", py.Turns, run.turns}, {"calls", sortedJSON(t, py.Calls), sortedJSON(t, run.calls)}, {"asked", sortedJSON(t, py.Asked), sortedJSON(t, run.asked)},
			{"used", sortedJSON(t, py.Used), sortedJSON(t, run.used)}, {"result", py.Result, got}} {
			if d.what == "asked" && got["class"] == "ReflectToolExecutionError" {
				continue // the original still asks about a round that has already failed
			}
			a, b := promptMinute.ReplaceAllString(jsonOf(t, d.py), "now"), promptMinute.ReplaceAllString(jsonOf(t, d.go_), "now")
			if a != b && a != "null" && !(a == "[]" && b == "null") {
				at := 0
				for at < min(len(a), len(b)) && a[at] == b[at] {
					at++
				}
				from := max(0, at-300)
				t.Errorf("case %d, %s differ\npython %.900s\ngo     %.900s\ninput %.3000s\nresults\n%s\n%s", i, d.what, a[from:], b[from:], jsonOf(t, in), jsonOf(t, py.Result), jsonOf(t, got))
				return
			}
		}
	}
	t.Logf("%v", ends)
}
