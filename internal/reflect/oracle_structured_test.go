//go:build oracle

package reflect

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// canned answers every plain call with one reply (or error) and records the call.
type canned struct {
	reply any
	err   error
	got   *llm.CallParams
}

func (c *canned) Call(_ context.Context, p llm.CallParams) (llm.Result, error) {
	c.got = &p
	if c.err != nil {
		return llm.Result{}, c.err
	}
	return llm.Result{Content: c.reply, Usage: llm.TokenUsage{InputTokens: 11, OutputTokens: 7}}, nil
}
func (c *canned) VerifyConnection(context.Context) error { return nil }
func (c *canned) SupportsAttemptScopedConcurrency() bool { return false }
func (c *canned) Cleanup() error                         { return nil }

var (
	soNames   = []string{"summary", "crops", "a", "b", "a_b", "1", "_x", "ß", "", "model_config", "model_dump", "x y"}
	soTypes   = []any{"string", "integer", "number", "boolean", "object", "array", "null", nil, 3}
	soReplies = []string{`{"summary": "s", "crops": ["a"]}`, `{}`, `{"a": null, "b": "", "summary": []}`, `[1, 2]`,
		`"{\"a\": 1}"`, `"not json"`, `null`, `5`, `true`, `"[1, 2]"`, `"x"`, `{"$raise": {"cls": "ValueError", "msg": "bad"}}`,
		`{"$raise": {"cls": "TimeoutError", "msg": ""}}`, `"` + string(make([]byte, 0)) + `"`}
	addrRE = regexp.MustCompile(`0x[0-9a-f]+`)
)

func soSchema(r *rand.Rand, depth int) *pyjson.OrderedMap {
	s := pyjson.NewOrderedMap()
	typ := soTypes[r.IntN(len(soTypes))]
	if depth == 0 {
		typ = "object"
	}
	if depth >= 3 && (typ == "object" || typ == "array") {
		typ = "string"
	}
	if typ != nil {
		s.Set("type", typ)
	}
	if r.IntN(3) == 0 {
		s.Set("description", []string{"", "d", "Описание «q»", "{x}"}[r.IntN(4)])
	}
	switch typ {
	case "object":
		props := pyjson.NewOrderedMap()
		var req []any
		for range r.IntN(4) {
			n := soNames[r.IntN(len(soNames))]
			props.Set(n, soSchema(r, depth+1))
			if r.IntN(2) == 0 {
				req = append(req, n)
			}
		}
		if depth > 0 || r.IntN(15) > 0 {
			s.Set("properties", props)
		}
		if r.IntN(10) > 0 {
			s.Set("required", append([]any{}, req...))
		} else if r.IntN(2) == 0 {
			s.Set("required", 5)
		}
	case "array":
		if r.IntN(4) > 0 {
			s.Set("items", soSchema(r, depth+1))
		}
	}
	return s
}

// TestOracleStructuredOutput compares the structured-output pass with reflect's
// _generate_structured_output on canned replies: the request it makes and the result it returns.
func TestOracleStructuredOutput(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	type tc struct {
		schema *pyjson.OrderedMap
		answer string
		reply  string
		max    *int
	}
	var cases []tc
	var calls []oracle.BatchCall
	for range min(oracletest.N(), 20000) {
		c := tc{schema: soSchema(r, 0), answer: []string{"Ilse grows pumpkins.", "", "a {b} \"c\"\nü"}[r.IntN(3)],
			reply: soReplies[r.IntN(len(soReplies))]}
		if r.IntN(2) == 0 {
			c.max = ptr(1 + r.IntN(5000))
		}
		text, err := pyjson.Dumps(c.schema, pyjson.Options{})
		if err != nil {
			t.Fatal(err)
		}
		args := map[string]any{"answer": c.answer, "response_schema": json.RawMessage(text), "reply": json.RawMessage(c.reply)}
		if c.max != nil {
			args["max_tokens"] = *c.max
		}
		cases = append(cases, c)
		calls = append(calls, oracle.BatchCall{Fn: "reflect.structured_output", Args: args})
	}
	res, err := pool.CallMany(context.Background(), calls, 64)
	if err != nil {
		t.Fatal(err)
	}
	bad, calledN := 0, 0
	classes := map[string]int{}
	for i, rr := range res {
		c := cases[i]
		if rr.Err != nil {
			t.Fatalf("case %d: oracle raised %s: %s", i, rr.Err.Class, rr.Err.Msg)
		}
		var want struct {
			Request *struct {
				Messages             []llm.Message   `json:"messages"`
				ResponseFormatName   string          `json:"response_format_name"`
				ResponseFormatSchema json.RawMessage `json:"response_format_schema"`
				Scope                string          `json:"scope"`
				StrictSchema         bool            `json:"strict_schema"`
				Temperature          *float64        `json:"temperature"`
				MaxCompletionTokens  *int            `json:"max_completion_tokens"`
				MaxRetries           int             `json:"max_retries"`
				SkipValidation       bool            `json:"skip_validation"`
			} `json:"request"`
			Result struct {
				StructuredOutput json.RawMessage `json:"structured_output"`
				Error            *string         `json:"error"`
				InputTokens      int64           `json:"input_tokens"`
				OutputTokens     int64           `json:"output_tokens"`
			} `json:"result"`
		}
		if err := json.Unmarshal(rr.Raw, &want); err != nil {
			t.Fatal(err)
		}
		fake := &canned{}
		replyV, err := pyjson.LoadsString(c.reply)
		if err != nil {
			t.Fatal(err)
		}
		if m, ok := replyV.(*pyjson.OrderedMap); ok {
			if rv, ok := m.Get("$raise"); ok {
				rm := rv.(*pyjson.OrderedMap)
				cls, _ := rm.Get("cls")
				msg, _ := rm.Get("msg")
				fake.err = &pyval.Exception{Class: cls.(string), Msg: msg.(string)}
			}
		}
		fake.reply = replyV
		strict, temp := false, (*float64)(nil)
		if want.Request != nil {
			strict, temp = want.Request.StrictSchema, want.Request.Temperature
		}
		prov := &llm.Provider{Name: "openrouter", Model: "m", Impl: fake}
		got, err := generateStructuredOutput(context.Background(), prov, c.answer, c.schema, "oracle", c.max, temp, strict)
		if err != nil {
			t.Fatal(err)
		}
		src, _ := pyjson.Dumps(c.schema, pyjson.Options{})
		fail := func(format string, a ...any) {
			bad++
			t.Errorf("schema %s reply %s: "+format, append([]any{src, c.reply}, a...)...)
			if bad > 10 {
				t.FailNow()
			}
		}
		if (want.Request == nil) != (fake.got == nil) {
			fail("python called %v, go called %v", want.Request != nil, fake.got != nil)
			continue
		}
		if g := fake.got; g != nil {
			w := want.Request
			format := g.ResponseFormat.(*jsonschema.Schema)
			gotMsgs, _ := json.Marshal(g.Messages)
			wantMsgs, _ := json.Marshal(w.Messages)
			var ws any
			_ = json.Unmarshal(w.ResponseFormatSchema, &ws)
			wsj, _ := json.Marshal(ws)
			var gs any
			_ = json.Unmarshal([]byte(format.ProviderText()), &gs)
			gsj, _ := json.Marshal(gs)
			switch {
			case string(gotMsgs) != string(wantMsgs):
				fail("messages\n go %s\n py %s", gotMsgs, wantMsgs)
			case format.FormatName() != w.ResponseFormatName || string(gsj) != string(wsj):
				fail("format %s %s, python %s %s", format.FormatName(), gsj, w.ResponseFormatName, wsj)
			case g.Scope != w.Scope || g.MaxRetries != w.MaxRetries || !g.SkipValidation || g.InitialBackoff != 0.25 || g.MaxBackoff != 1:
				fail("call %+v", g)
			case (g.MaxCompletionTokens == nil) != (w.MaxCompletionTokens == nil) ||
				(g.MaxCompletionTokens != nil && *g.MaxCompletionTokens != *w.MaxCompletionTokens):
				fail("max_completion_tokens")
			}
		}
		gotErr, wantErr := "<nil>", "<nil>"
		if got.Error != nil {
			gotErr = *got.Error
		}
		if want.Result.Error != nil {
			wantErr = addrRE.ReplaceAllString(*want.Result.Error, "0x0")
		}
		if want.Request != nil {
			calledN++
		}
		cls, _, _ := strings.Cut(wantErr, ":")
		classes[cls]++
		if gotErr != wantErr {
			fail("error\n go %s\n py %s", gotErr, wantErr)
			continue
		}
		gotOut := "null"
		if got.Output != nil {
			s, _ := pyjson.Dumps(got.Output, pyjson.Options{})
			gotOut = canonical(s)
		}
		if w := canonical(string(orNullRaw(want.Result.StructuredOutput))); gotOut != w {
			fail("output %s, python %s", gotOut, w)
		}
		if got.Usage.InputTokens != want.Result.InputTokens || got.Usage.OutputTokens != want.Result.OutputTokens {
			fail("usage %+v", got.Usage)
		}
	}
	t.Logf("target reflect.structured_output: %d cases (%d calls, outcomes %v), %d mismatches", len(res), calledN, classes, bad)
}

func orNullRaw(raw json.RawMessage) []byte {
	if len(raw) == 0 {
		return []byte("null")
	}
	return raw
}

func canonical(s string) string {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return "!" + s
	}
	out, _ := json.Marshal(v)
	return string(out)
}
