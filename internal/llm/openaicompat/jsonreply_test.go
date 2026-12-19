package openaicompat

import (
	"context"
	"slices"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// okModel is SimpleJsonResponse: ok: bool.
type okModel struct{}

func (okModel) FormatName() string { return "SimpleJsonResponse" }

func (okModel) Validate(v any) (any, error) {
	m, _ := v.(*pyjson.OrderedMap)
	x, found := m.Get("ok")
	if m == nil || !found {
		return nil, &pyerrors.ValidationError{Title: "SimpleJsonResponse", Errors: []pyerrors.LineError{
			{Loc: []any{"ok"}, Type: "missing", Msg: "Field required", Input: v}}}
	}
	b, isBool := x.(bool)
	if !isBool {
		return nil, &pyerrors.ValidationError{Title: "SimpleJsonResponse", Errors: []pyerrors.LineError{
			{Loc: []any{"ok"}, Type: "bool_parsing", Msg: "Input should be a valid boolean, unable to interpret input", Input: x}}}
	}
	return b, nil
}

// test_openai_compatible_response_hardening.py (#7231): a slip in a finished reply is repaired on
// the first attempt; prose, and a repaired reply that fails the schema, keep the retry ladder;
// strict JSON that fails the schema raises ValidationError at once; a reply without a finish
// reason is never repaired.
func TestJSONReplyRepair(t *testing.T) {
	ok := reply{content: text(`{"ok": true}`), finish: "stop"}
	for _, c := range []struct {
		name     string
		replies  []reply
		requests int
		sleeps   []float64
		class    string
	}{
		{"repaired at once", []reply{{content: text(`{"ok": true,}`), finish: "stop"}}, 1, nil, ""},
		{"prose retried", []reply{{content: text("not json at all"), finish: "stop"}, {content: text("not json at all"), finish: "stop"}, ok},
			3, []float64{1, 2}, ""},
		{"repaired misfit retried", []reply{{content: text("not json at all"), finish: "stop"}, {content: text(`{"ok": `), finish: "stop"}, ok},
			3, []float64{1, 2}, ""},
		{"strict misfit raises", []reply{{content: text(`{"ok": "maybe"}`), finish: "stop"}}, 1, nil, "ValidationError"},
		{"no finish reason not repaired", []reply{{content: text(`{"ok": true,}`), finish: "-"}}, 4, []float64{1, 2, 4}, "JSONDecodeError"},
	} {
		t.Run(c.name, func(t *testing.T) {
			l, s, slept, _ := newScripted(t, c.replies...)
			p := params(okModel{})
			p.SkipValidation = false
			res, err := l.Call(context.Background(), p)
			if s.n != c.requests || !slices.Equal(*slept, c.sleeps) {
				t.Errorf("%d requests, sleeps %v; want %d, %v", s.n, *slept, c.requests, c.sleeps)
			}
			if c.class != "" {
				if got := llm.PyClassOf(err); got != c.class {
					t.Errorf("error %v (%s), want %s", err, got, c.class)
				}
				return
			}
			if err != nil || res.Content != true {
				t.Errorf("%v %v", res.Content, err)
			}
		})
	}
}

func TestRepairedMisfitIsADecodeError(t *testing.T) {
	_, err := ParseJSONReply(`{"ok": `, llm.CallParams{ResponseFormat: okModel{}}, true)
	want := "repaired reply does not fit the schema: 1 validation error for SimpleJsonResponse\nok\n" +
		"  Input should be a valid boolean, unable to interpret input [type=bool_parsing, input_value='', input_type=str]\n" +
		"    For further information visit https://errors.pydantic.dev/2.14/v/bool_parsing: line 1 column 1 (char 0)"
	if llm.PyClassOf(err) != "JSONDecodeError" || err.Error() != want {
		t.Errorf("%v\nwant %s", err, want)
	}
}
