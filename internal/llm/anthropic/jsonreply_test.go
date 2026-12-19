package anthropic

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// decision is the test's _Decision: action and reason, both strings.
type decision struct{ Action, Reason string }

type decisionModel struct{}

func (decisionModel) FormatName() string { return "_Decision" }

func (decisionModel) Validate(v any) (any, error) {
	m, _ := v.(*pyjson.OrderedMap)
	var d decision
	var errs []pyerrors.LineError
	for _, f := range []struct {
		key string
		dst *string
	}{{"action", &d.Action}, {"reason", &d.Reason}} {
		x, _ := m.Get(f.key)
		s, ok := x.(string)
		if !ok {
			errs = append(errs, pyerrors.LineError{Loc: []any{f.key}, Type: "string_type", Msg: "Input should be a valid string", Input: x})
		}
		*f.dst = s
	}
	if errs != nil {
		return nil, &pyerrors.ValidationError{Title: "_Decision", Errors: errs}
	}
	return d, nil
}

type callRecords struct{ records []llm.CallRecord }

func (r *callRecords) RecordLLMCall(_ context.Context, c llm.CallRecord) {
	r.records = append(r.records, c)
}

// textServer answers each request with the next scripted text reply and stop reason.
func textServer(t *testing.T, replies ...[2]string) (*httptest.Server, *int) {
	t.Helper()
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		r := replies[min(n, len(replies)-1)]
		n++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": r[0]}},
			"stop_reason": r[1], "usage": map[string]any{"input_tokens": 5, "output_tokens": 2}})
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func scriptedLLM(srv *httptest.Server) (*LLM, *callRecords) {
	l := New(Options{APIKey: "k", BaseURL: srv.URL, Model: "claude-x"})
	rec := &callRecords{}
	l.Recorder = rec
	l.Sleep = func(context.Context, time.Duration) error { return nil }
	l.Rand = func() float64 { return 0.5 }
	return l, rec
}

func decisionParams(retries int) llm.CallParams {
	return llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "x"}}, ResponseFormat: decisionModel{},
		MaxRetries: retries, MaxBackoff: 60, Scope: "memory"}
}

// test_anthropic_structured_output.py (#7231): a trailing comma in a finished reply is repaired
// without a retry; a reply cut at max_tokens is not repaired.
func TestJSONReplyRepair(t *testing.T) {
	srv, n := textServer(t, [2]string{`{"action": "keep", "reason": "same",}`, "end_turn"})
	l, _ := scriptedLLM(srv)
	res, err := l.Call(context.Background(), decisionParams(2))
	if err != nil || res.Content != (decision{"keep", "same"}) || *n != 1 {
		t.Errorf("%v %v after %d requests", res.Content, err, *n)
	}

	srv, n = textServer(t, [2]string{`{"action": "keep", "reason": "sa`, "max_tokens"})
	l, _ = scriptedLLM(srv)
	if _, err := l.Call(context.Background(), decisionParams(0)); llm.PyClassOf(err) != "JSONDecodeError" || *n != 1 {
		t.Errorf("cut reply: %v after %d requests", err, *n)
	}
}

// test_provider_span_parity.py: an unparsable reply that is retried leaves a trace record with
// its error and usage before the success record.
func TestRetriedJSONLeavesARecord(t *testing.T) {
	srv, n := textServer(t, [2]string{"not json at all", "end_turn"}, [2]string{`{"action": "keep", "reason": "same"}`, "end_turn"})
	l, rec := scriptedLLM(srv)
	if _, err := l.Call(context.Background(), decisionParams(2)); err != nil || *n != 2 {
		t.Fatalf("%v after %d requests", err, *n)
	}
	if len(rec.records) != 2 || llm.PyClassOf(rec.records[0].Err) != "JSONDecodeError" || rec.records[0].Usage.InputTokens != 5 ||
		rec.records[1].Err != nil {
		t.Errorf("records %+v", rec.records)
	}
}

// The attempt an endpoint refused output_config on is traced before the schema-in-prompt call.
func TestRefusedOutputConfigLeavesARecord(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		if calls == 1 {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"type": "error", "error": {"type": "invalid_request_error", "message": "output_config: Extra inputs are not permitted"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"content": [{"type": "text", "text": "{\"action\": \"keep\", \"reason\": \"same\"}"}], "stop_reason": "end_turn"}`))
	}))
	t.Cleanup(srv.Close)
	l, rec := scriptedLLM(srv)
	schema, err := jsonschema.Retain(jsonschema.RetainConfig{Mode: "concise", CausalLinks: true, EntitiesAllowFreeForm: true})
	if err != nil {
		t.Fatal(err)
	}
	p := llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "x"}}, ResponseFormat: schema, StrictSchema: true,
		SkipValidation: true, MaxRetries: 2, MaxBackoff: 60, Scope: "memory"}
	if _, err := l.Call(context.Background(), p); err != nil || calls != 2 {
		t.Fatalf("%v after %d requests", err, calls)
	}
	if len(rec.records) != 2 || llm.PyClassOf(rec.records[0].Err) != "BadRequestError" || rec.records[1].Err != nil {
		t.Errorf("records %+v", rec.records)
	}
}
