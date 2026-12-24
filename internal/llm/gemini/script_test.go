package gemini

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// scripted answers each request with the next scripted reply, the last one repeated, like the
// oracle's HTTP server.
type scripted struct {
	replies  []any
	requests []any
}

func (s *scripted) RoundTrip(req *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	body, err := pyjson.Loads(raw)
	if err != nil {
		return nil, err
	}
	if text, _ := pyjson.Dumps(body, pyjson.Options{EnsureASCII: true}); text != string(raw) {
		return nil, fmt.Errorf("the body is not json.dumps output: %s", raw)
	}
	s.requests = append(s.requests, object("method", req.Method, "path", req.URL.Path, "key", req.Header.Get("x-goog-api-key"),
		"content_type", req.Header.Get("content-type"), "body", body))
	r := s.replies[min(len(s.requests), len(s.replies))-1]
	switch get(r, "fail") {
	case "timeout":
		<-req.Context().Done()
		return nil, req.Context().Err()
	case "disconnect":
		return nil, io.EOF
	}
	status := 200
	if n, ok := get(r, "status").(int64); ok {
		status = int(n)
	}
	ct, ok := get(r, "content_type").(string)
	if !ok {
		ct = "application/json; charset=UTF-8"
	}
	text, ok := get(r, "body").(string)
	if !ok {
		v := get(r, "body")
		if v == nil {
			v = pyjson.NewOrderedMap()
		}
		if text, err = pyjson.Dumps(v, pyjson.Options{}); err != nil {
			return nil, err
		}
	}
	return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header: http.Header{"Content-Type": {ct}}, Body: io.NopCloser(strings.NewReader(text)), Request: req}, nil
}

type recorded struct{ records []any }

func (r *recorded) RecordLLMCall(_ context.Context, c llm.CallRecord) {
	var msgs []any
	for _, m := range c.Messages {
		msgs = append(msgs, object("role", m.Role, "content", m.Content))
	}
	var finish, class any
	if c.FinishReason != "" {
		finish = c.FinishReason
	}
	if c.Err != nil {
		class = llm.PyClassOf(c.Err)
	}
	r.records = append(r.records, object("provider", c.Provider, "model", c.Model, "scope", c.Scope, "messages", msgs,
		"response_content", c.ResponseContent, "finish_reason", finish, "input_tokens", c.Usage.InputTokens,
		"output_tokens", c.Usage.OutputTokens, "cached_tokens", c.Usage.CachedTokens, "thoughts_tokens", c.Usage.ThoughtsTokens,
		"error", class))
}

func strOf(v any) string { s, _ := v.(string); return s }

func intPtr(v any) *int {
	n, ok := v.(int64)
	if !ok {
		return nil
	}
	i := int(n)
	return &i
}

func floatPtr(v any) *float64 {
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case int64:
		f = float64(x)
	default:
		return nil
	}
	return &f
}

func boolOr(v any, def bool) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return def
}

// formatOf is the response format an operation passes, as the oracle's "format" names it.
func formatOf(t *testing.T, spec any) llm.ResponseFormat {
	t.Helper()
	switch strOf(get(spec, "kind")) {
	case "":
		return nil
	case "retain":
		c := get(spec, "config")
		labels, err := entitylabels.Parse(get(c, "entity_labels"))
		if err != nil {
			t.Fatal(err)
		}
		rc := jsonschema.RetainConfig{Mode: "concise", CausalLinks: boolOr(get(c, "causal"), true),
			EntitiesAllowFreeForm: boolOr(get(c, "free_form"), true), StringPattern: boolOr(get(c, "pattern"), false),
			OptionalDimensions: boolOr(get(c, "optdims"), false), EntityLabels: labels}
		if m := strOf(get(c, "mode")); m != "" {
			rc.Mode = m
		}
		s, err := jsonschema.Retain(rc)
		if err != nil {
			t.Fatal(err)
		}
		return s
	case "consolidation":
		var ids []string
		for _, id := range get(spec, "fact_ids").([]any) {
			ids = append(ids, id.(string))
		}
		return consolidation.FactsFormat(ids, false)
	case "dedup":
		return consolidation.DedupFormat()
	case "delta":
		return jsonschema.DeltaOperations()
	case "structured":
		s, err := jsonschema.StructuredResponse(get(spec, "schema").(*pyjson.OrderedMap))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	t.Fatalf("unknown format %v", spec)
	return nil
}

// runCall makes the call the oracle's gemini.call makes of args and reports it the same way.
func runCall(t *testing.T, args *pyjson.OrderedMap) *pyjson.OrderedMap {
	t.Helper()
	up := &scripted{replies: get(args, "replies").([]any)}
	rec := &recorded{}
	sleeps := []any{}
	o := Options{APIKey: "k", BaseURL: "http://127.0.0.1:1" + strOf(get(args, "base_path")), Model: "gemini-2.5-flash", Timeout: 0.05,
		SafetySettings: get(args, "safety"), PromptCache: boolOr(get(args, "prompt_cache"), false)}
	if m := strOf(get(args, "model")); m != "" {
		o.Model = m
	}
	if tier := strOf(get(args, "service_tier")); tier != "" {
		o.ServiceTier = &tier
	}
	o.ExtraBody, _ = get(args, "extra_body").(*pyjson.OrderedMap)
	l, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	l.Client = &http.Client{Transport: up}
	l.Recorder = rec
	l.Rand = func() float64 { return 0.5 }
	l.Sleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d.Seconds())
		return nil
	}
	p := &llm.Provider{Name: "gemini", Model: o.Model, Impl: l, Recorder: rec}
	ctx := context.Background()
	if v, ok := args.Get("bank_safety"); ok {
		ctx = llm.WithSafetySettings(ctx, v)
	}
	retries, initial, maxBackoff := 2, 1.0, 60.0
	if n := intPtr(get(args, "max_retries")); n != nil {
		retries = *n
	}
	if f := floatPtr(get(args, "initial_backoff")); f != nil {
		initial = *f
	}
	if f := floatPtr(get(args, "max_backoff")); f != nil {
		maxBackoff = *f
	}

	out := object("content", nil, "usage", nil, "error", nil)
	if boolOr(get(args, "verify"), false) {
		err = l.VerifyConnection(ctx)
	} else {
		var msgs []llm.Message
		for _, m := range get(args, "messages").([]any) {
			msgs = append(msgs, llm.Message{Role: strOf(get(m, "role")), Content: strOf(get(m, "content"))})
		}
		var res llm.Result
		calls := 1
		if n := intPtr(get(args, "calls")); n != nil {
			calls = *n
		}
		for range calls {
			res, err = p.Call(ctx, llm.Request{Messages: msgs, ResponseFormat: formatOf(t, get(args, "format")),
				MaxCompletionTokens: intPtr(get(args, "max_completion_tokens")), Temperature: floatPtr(get(args, "temperature")),
				Scope: strOf(get(args, "scope")), MaxRetries: &retries, InitialBackoff: &initial, MaxBackoff: &maxBackoff, SkipValidation: true, CacheSystem: true})
		}
		if err == nil {
			out.Set("content", res.Content)
			u := res.Usage
			out.Set("usage", object("input_tokens", u.InputTokens, "output_tokens", u.OutputTokens, "total_tokens", u.TotalTokens,
				"cached_tokens", u.CachedTokens, "thoughts_tokens", u.ThoughtsTokens))
		}
	}
	if err != nil {
		var status any
		if c, ok := llm.StatusCodeOf(err); ok {
			status = int64(c)
		}
		out.Set("error", object("class", llm.PyClassOf(err), "message", err.Error(), "transient", llm.IsTransientRemoteError(err), "status", status))
	}
	if up.requests == nil {
		up.requests = []any{}
	}
	if rec.records == nil {
		rec.records = []any{}
	}
	out.Set("requests", up.requests)
	out.Set("sleeps", sleeps)
	out.Set("records", rec.records)
	return out
}

func dumps(t *testing.T, v any) string {
	t.Helper()
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// differences compares a run with the oracle's report part by part, request bodies key order
// included.
func differences(t *testing.T, got *pyjson.OrderedMap, want any) []string {
	t.Helper()
	var out []string
	for k, g := range got.All() {
		w := get(want, k)
		if k == "sleeps" {
			floats := []any{}
			for _, s := range w.([]any) {
				floats = append(floats, *floatPtr(s))
			}
			w = floats
		}
		if a, b := dumps(t, g), dumps(t, w); a != b {
			i := 0
			for i < len(a) && i < len(b) && a[i] == b[i] {
				i++
			}
			from := max(0, i-200)
			out = append(out, fmt.Sprintf("%s:\n    go %.900s\npython %.900s", k, a[from:], b[from:]))
		}
	}
	return out
}

func decode(t *testing.T, raw []byte) any {
	t.Helper()
	v, err := pyjson.Loads(bytes.TrimSpace(raw))
	if err != nil {
		t.Fatal(err)
	}
	return v
}
