package gemini

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// factsModel is test_gemini_json_repair.py's _Facts: facts: list[str].
type factsModel struct{ *jsonschema.Schema }

func (factsModel) Validate(v any) (any, error) {
	m, _ := v.(*pyjson.OrderedMap)
	x, _ := m.Get("facts")
	list, ok := x.([]any)
	if !ok {
		return nil, &pyerrors.ValidationError{Title: "_Facts", Errors: []pyerrors.LineError{
			{Loc: []any{"facts"}, Type: "list_type", Msg: "Input should be a valid list", Input: x}}}
	}
	return list, nil
}

func newFactsModel(t *testing.T) factsModel {
	t.Helper()
	raw, err := pyjson.LoadsString(`{"title": "_Facts", "type": "object", "properties": {"facts": {"type": "array", "items": {"type": "string"}}}, "required": ["facts"]}`)
	if err != nil {
		t.Fatal(err)
	}
	return factsModel{jsonschema.FromRaw("_Facts", raw.(*pyjson.OrderedMap))}
}

// candidates answers each request with the next scripted reply text and finish reason.
type candidates struct {
	replies [][2]string
	n       int
}

func (c *candidates) RoundTrip(req *http.Request) (*http.Response, error) {
	r := c.replies[min(c.n, len(c.replies)-1)]
	c.n++
	b, _ := json.Marshal(map[string]any{"candidates": []any{map[string]any{
		"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": r[0]}}}, "finishReason": r[1]}}})
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(string(b))), Request: req}, nil
}

func candidateLLM(t *testing.T, replies ...[2]string) (*LLM, *candidates, *[]llm.CallRecord) {
	t.Helper()
	l, err := New(Options{APIKey: "fake-api-key", Model: "gemini-2.5-flash"})
	if err != nil {
		t.Fatal(err)
	}
	up := &candidates{replies: replies}
	l.Client = &http.Client{Transport: up}
	l.Sleep = func(context.Context, time.Duration) error { return nil }
	l.Rand = func() float64 { return 0.5 }
	var records []llm.CallRecord
	l.Recorder = recorderFunc(func(r llm.CallRecord) { records = append(records, r) })
	return l, up, &records
}

type recorderFunc func(llm.CallRecord)

func (f recorderFunc) RecordLLMCall(_ context.Context, r llm.CallRecord) { f(r) }

// test_gemini_json_repair.py (#7231): a trailing comma in a finished reply is repaired without a
// retry; a reply cut at MAX_TOKENS is parsed strictly.
func TestJSONReplyRepair(t *testing.T) {
	format := newFactsModel(t)
	p := llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "hi"}}, ResponseFormat: format, MaxRetries: 2,
		MaxBackoff: 60, Scope: "memory"}
	l, up, _ := candidateLLM(t, [2]string{`{"facts": ["alpha",]}`, "STOP"})
	res, err := l.Call(context.Background(), p)
	if err != nil || !slices.Equal(res.Content.([]any), []any{"alpha"}) || up.n != 1 {
		t.Errorf("%v %v after %d requests", res.Content, err, up.n)
	}

	p.MaxRetries = 0
	l, up, _ = candidateLLM(t, [2]string{`{"facts": ["alpha", "be`, "MAX_TOKENS"})
	if _, err := l.Call(context.Background(), p); llm.PyClassOf(err) != "JSONDecodeError" || up.n != 1 {
		t.Errorf("cut reply: %v after %d requests", err, up.n)
	}
}
