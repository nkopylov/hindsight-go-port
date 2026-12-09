//go:build oracle

package extract

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

type scripted struct {
	replies []scriptedReply
	calls   []llm.Request
}

type scriptedReply struct {
	content any
	in, out int64
}

func (s *scripted) Call(_ context.Context, r llm.Request) (llm.Result, error) {
	s.calls = append(s.calls, r)
	if len(s.replies) == 0 {
		return llm.Result{}, errors.New("replies exhausted")
	}
	x := s.replies[0]
	s.replies = s.replies[1:]
	return llm.Result{Content: x.content, Usage: llm.TokenUsage{InputTokens: x.in, OutputTokens: x.out, TotalTokens: x.in + x.out}}, nil
}

func genReplyContent(r *rand.Rand) any {
	facts := []any{}
	for range r.IntN(5) {
		facts = append(facts, genRawFact(r))
	}
	switch r.IntN(10) {
	case 0:
		return pick[any](r, "not json", "", nil, int64(3), []any{om("what", "x")})
	case 1:
		return om("items", facts)
	case 2:
		return dumpsNoT(om("facts", facts))
	default:
		return om("facts", facts)
	}
}

type chunkCase struct {
	env     map[string]string
	text    string
	index   int
	total   int
	context string
	date    dtSpec
	meta    *pyjson.OrderedMap
	replies string
}

func genChunkCase(r *rand.Rand) (oracle.BatchCall, chunkCase) {
	env := map[string]string{}
	if r.IntN(2) == 0 {
		env["HINDSIGHT_API_RETAIN_EXTRACTION_MODE"] = pick(r, "concise", "verbose", "verbatim")
	}
	if r.IntN(3) == 0 {
		env["HINDSIGHT_API_RETAIN_EXTRACT_CAUSAL_LINKS"] = pick(r, "true", "false")
	}
	retries := r.IntN(4)
	if r.IntN(4) > 0 {
		env["HINDSIGHT_API_LLM_MAX_RETRIES"] = fmt.Sprint(retries)
	} else {
		retries = 10
	}
	if r.IntN(4) == 0 {
		retries = r.IntN(3)
		env["HINDSIGHT_API_RETAIN_LLM_MAX_RETRIES"] = fmt.Sprint(retries)
	}
	if r.IntN(4) == 0 {
		env["HINDSIGHT_API_LLM_TEMPERATURE_RETAIN"] = pick(r, "0.2", "1")
	}
	if r.IntN(4) == 0 {
		env["HINDSIGHT_API_LLM_STRICT_SCHEMA_RETAIN"] = pick(r, "true", "false")
	}
	replies := []any{}
	for range retries + 1 {
		replies = append(replies, om("content", genReplyContent(r), "input_tokens", int64(r.IntN(50)), "output_tokens", int64(r.IntN(50))))
	}
	c := chunkCase{env: env, text: genChunkText(r), total: 1 + r.IntN(3), context: pick(r, "", "chat", "Работа"),
		date: genDate(r, true), replies: dumpsNoT(replies)}
	c.index = r.IntN(c.total)
	if r.IntN(3) == 0 {
		c.meta = om("source", pick[any](r, "slack", int64(2)), "topic", "x")
	}
	args := map[string]any{"env": env, "chunk": c.text, "chunk_index": c.index, "total_chunks": c.total, "context": c.context,
		"event_date": c.date.arg, "replies": json.RawMessage(c.replies)}
	if c.meta != nil {
		args["metadata"] = json.RawMessage(dumpsNoT(c.meta))
	}
	return oracle.BatchCall{Fn: "retain.extract_facts_from_chunk", Args: args}, c
}

func localChunk(t testing.TB, c chunkCase) string {
	llmCalls := &scripted{}
	for _, rv := range loads(t, []byte(c.replies)).([]any) {
		m := rv.(*pyjson.OrderedMap)
		content, _ := m.Get("content")
		in, _ := m.Get("input_tokens")
		out, _ := m.Get("output_tokens")
		llmCalls.replies = append(llmCalls.replies, scriptedReply{content, in.(int64), out.(int64)})
	}
	x := &Extractor{LLM: llmCalls, Provider: "fake", Model: "fake-model", Settings: settingsForEnv(t, c.env)}
	p, err := x.prepare()
	if err != nil {
		return errText(err)
	}
	in := chunkInput{index: c.index, total: c.total, content: Content{Content: c.text, Context: c.context, EventDate: c.date.z}}
	if c.meta != nil {
		in.metadata = metadataItems(c.meta)
	}
	facts, usage, err := x.fromChunk(context.Background(), p, c.text, in)
	calls := []any{}
	for _, r := range llmCalls.calls {
		msgs := []any{}
		for _, m := range r.Messages {
			msgs = append(msgs, om("role", m.Role, "content", m.Content))
		}
		var temp, strict, maxTokens any
		if r.Temperature != nil {
			temp = *r.Temperature
		}
		if r.StrictSchema != nil {
			strict = *r.StrictSchema
		}
		if r.MaxCompletionTokens != nil {
			maxTokens = int64(*r.MaxCompletionTokens)
		}
		calls = append(calls, om("messages", msgs, "scope", r.Scope, "temperature", temp, "strict_schema", strict,
			"max_completion_tokens", maxTokens, "skip_validation", r.SkipValidation))
	}
	if err != nil {
		var e *Error
		var pe *pyval.Exception
		var cls, msg string
		switch {
		case errors.As(err, &e):
			cls, msg = e.Class, e.Msg
		case errors.As(err, &pe):
			cls, msg = pe.Class, pe.Msg
		default:
			cls, msg = "go", err.Error()
		}
		return dumps(t, om("facts", nil, "usage", nil, "calls", calls, "error", om("class", cls, "message", msg)))
	}
	fl := []any{}
	for _, f := range facts {
		fl = append(fl, factOut(f))
	}
	return dumps(t, om("facts", fl, "usage", om("input_tokens", usage.InputTokens, "output_tokens", usage.OutputTokens,
		"total_tokens", usage.TotalTokens, "cached_tokens", usage.CachedTokens, "thoughts_tokens", usage.ThoughtsTokens),
		"calls", calls, "error", nil))
}

func TestOracleExtractFactsFromChunk(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r, n := oracletest.Rand(t), min(oracletest.N(), 5000)
	calls := make([]oracle.BatchCall, n)
	cases := make([]chunkCase, n)
	var info struct {
		PadsYear bool `json:"strftime_pads_year"`
	}
	if err := pool.CallInto(context.Background(), "_ctl.info", nil, &info); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		calls[i], cases[i] = genChunkCase(r)
		// The macOS oracle zero-pads the prompt's %Y below year 1000 (H-21).
		for info.PadsYear && cases[i].date.z != nil && cases[i].date.z.Year < 1000 {
			calls[i], cases[i] = genChunkCase(r)
		}
	}
	res, err := pool.CallMany(context.Background(), calls, 50)
	if err != nil {
		t.Fatal(err)
	}
	mismatches := 0
	for i, py := range res {
		want, got := pyAnswer(t, py), localChunk(t, cases[i])
		if want != got {
			mismatches++
			if mismatches <= 5 {
				a, _ := json.Marshal(calls[i].Args)
				d := 0
				for d < len(want) && d < len(got) && want[d] == got[d] {
					d++
				}
				lo := max(0, d-300)
				t.Errorf("case %d %.1500s\nat %d\npython %.1200s\n    go %.1200s", i, a, d, want[lo:], got[lo:])
			}
		}
	}
	t.Logf("extract_facts_from_chunk: %d cases, %d mismatches", n, mismatches)
}
