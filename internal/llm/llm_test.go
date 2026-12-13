package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func TestTokenUsageAdd(t *testing.T) {
	a := TokenUsage{1, 2, 3, 4, 5}
	if got := a.Add(TokenUsage{10, 20, 30, 40, 50}); got != (TokenUsage{11, 22, 33, 44, 55}) {
		t.Error(got)
	}
}

func TestSanitizeText(t *testing.T) {
	for in, want := range map[string]string{
		"":                            "",
		"plain ü 🧠":                   "plain ü 🧠",
		"a\x00b\x07c\x0b\x0c\x1f\x7f": "abc",
		"keep\t\n\r":                  "keep\t\n\r",
		"x\xed\xa0\x80y\xed\xbf\xbfz": "xyz",
		"\u0085 ￾":                    "\u0085 ￾",
	} {
		if got := SanitizeText(in); got != want {
			t.Errorf("SanitizeText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSanitizeValueMergesCollidingKeys(t *testing.T) {
	v, err := pyjson.LoadsString(`{"a\u0000": 1, "b": ["\ud800x", 2.5], "a": 3}`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pyjson.Dumps(SanitizeValue(v), pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got != `{"a": 3, "b": ["x", 2.5]}` {
		t.Error(got)
	}
}

type statusErr int

func (s statusErr) Error() string   { return fmt.Sprint("status ", int(s)) }
func (s statusErr) StatusCode() int { return int(s) }

func TestErrorClassification(t *testing.T) {
	cases := []struct {
		err          error
		transient    bool
		nonRetryable bool
		class        string
	}{
		{&StatusError{Status: 429, Class: "RateLimitError"}, true, false, "RateLimitError"},
		{&StatusError{Status: 500, Class: "InternalServerError"}, true, false, "InternalServerError"},
		{&StatusError{Status: 408}, true, false, ""},
		{&StatusError{Status: 409}, true, false, ""},
		{&StatusError{Status: 425}, true, false, ""},
		{&StatusError{Status: 400, Class: "BadRequestError"}, false, false, "BadRequestError"},
		{&StatusError{Status: 401}, false, true, ""},
		{&StatusError{Status: 403}, false, true, ""},
		{&StatusError{Status: 404}, false, false, ""},
		{&AuthError{Msg: "no", Err: &StatusError{Status: 500}}, false, true, "ProviderAuthError"},
		{&ContentPolicyError{Msg: "refused"}, false, true, "ProviderContentPolicyError"},
		{&TransportError{Class: "APITimeoutError"}, true, false, "APITimeoutError"},
		{fmt.Errorf("wrapped: %w", &TransportError{Class: "APIConnectionError"}), true, false, "APIConnectionError"},
		{fmt.Errorf("ctx: %w", statusErr(503)), true, false, "Exception"},
		{&net.OpError{Op: "dial", Err: errors.New("refused")}, true, false, "Exception"},
		{context.DeadlineExceeded, true, false, "Exception"},
		{io.ErrUnexpectedEOF, true, false, "Exception"},
		{context.Canceled, false, false, "Exception"},
		{&OutputTooLongError{Msg: "long"}, false, false, "OutputTooLongError"},
		{&ResponseError{Msg: "empty", Retryable: true}, false, false, "ProviderResponseError"},
		{&RateLimitResetError{RetryAt: time.Unix(0, 0)}, false, false, "ProviderRateLimitResetError"},
		{&StatusError{Status: 99, Err: &TransportError{}}, true, false, ""},
		{&TransportError{Class: "APIConnectionError", Err: &AuthError{}}, true, false, "APIConnectionError"},
		{fmt.Errorf("ctx: %w", &AuthError{}), false, true, "ProviderAuthError"},
		{&causeError{&StatusError{Status: 503}}, true, false, "RuntimeError"},
		{&causeError{&AuthError{}}, false, false, "RuntimeError"},
		{&causeError{errors.New("x")}, false, false, "RuntimeError"},
	}
	for i, c := range cases {
		if got := IsTransientRemoteError(c.err); got != c.transient {
			t.Errorf("%d %T: transient %v", i, c.err, got)
		}
		if got := IsNonRetryable(c.err); got != c.nonRetryable {
			t.Errorf("%d %T: non-retryable %v", i, c.err, got)
		}
		if got := PyClassOf(c.err); got != c.class {
			t.Errorf("%d %T: class %q", i, c.err, got)
		}
	}
}

type causeError struct{ err error }

func (e *causeError) Error() string   { return "wrapped" }
func (e *causeError) PyClass() string { return "RuntimeError" }
func (e *causeError) Cause() error    { return e.err }

func TestJitteredBackoff(t *testing.T) {
	for _, c := range []struct {
		attempt      int
		init, max, u float64
		want         float64
	}{
		{0, 1, 60, 0, 0.8},
		{3, 1, 60, 0.5, 8},
		{10, 1, 60, 0.999, 71.976},
		{60, 1, 60, 0.25, 54},
	} {
		if got := JitteredBackoff(c.attempt, c.init, c.max, func() float64 { return c.u }); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestResolveOperationDefaults(t *testing.T) {
	c := &config.StaticConfig{LLMTimeout: 120, LLMMaxRetries: 10, LLMInitialBackoff: 1, LLMMaxBackoff: 60}
	c.RetainLLMMaxRetries = ptr(3)
	c.ReflectLLMTimeout = ptr(30.0)
	c.ReflectLLMMaxBackoff = ptr(5.0)
	c.MentalModelRefreshLLMTimeout = ptr(0.0)
	d := ResolveOperationDefaults(c)
	show := func(x CallDefaults) string {
		return fmt.Sprint(*x.Timeout, *x.MaxRetries, *x.InitialBackoff, *x.MaxBackoff)
	}
	for name, got := range map[string]string{
		"default": show(d.Default), "retain": show(d.Retain), "reflect": show(d.Reflect),
		"consolidation": show(d.Consolidation), "refresh": show(d.MentalModelRefresh),
	} {
		want := map[string]string{
			"default": "120 10 1 60", "retain": "120 3 1 60", "reflect": "30 10 1 5",
			"consolidation": "120 10 1 60", "refresh": "120 10 1 5",
		}[name]
		if got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	c.MentalModelRefreshLLMTimeout = ptr(300.0)
	if got := *ResolveOperationDefaults(c).MentalModelRefresh.Timeout; got != 300 {
		t.Errorf("refresh timeout %v", got)
	}
}

func TestReplyText(t *testing.T) {
	m := pyjson.NewOrderedMap()
	m.Set("b", "ü")
	m.Set("a", []any{1.0, nil})
	for _, c := range []struct {
		reply any
		want  string
	}{
		{nil, ""}, {"raw", "raw"}, {m, `{"b": "ü", "a": [1.0, null]}`}, {true, "True"}, {int64(7), "7"}, {2.5, "2.5"},
	} {
		if got, err := ReplyText(c.reply); err != nil || got != c.want {
			t.Errorf("%v: %q %v", c.reply, got, err)
		}
	}
	msgs, err := ReaskMessages([]Message{{Role: "user", Content: "q"}}, "bad", "fix")
	if want := []Message{{Role: "user", Content: "q"}, {Role: "assistant", Content: "bad"}, {Role: "user", Content: "fix"}}; err != nil || !reflect.DeepEqual(msgs, want) {
		t.Error(msgs, err)
	}
}

type fakeImpl struct {
	attemptScoped bool
	got           CallParams
	held          func() bool
	reply         any
}

func (f *fakeImpl) Call(ctx context.Context, p CallParams) (Result, error) {
	f.got = p
	if p.AttemptPermits != nil {
		release, err := p.AttemptPermits(ctx)
		if err != nil {
			return Result{}, err
		}
		defer release()
	}
	if !f.held() {
		return Result{}, errors.New("no permit held during the request")
	}
	return Result{Content: f.reply, Usage: TokenUsage{InputTokens: 1}}, nil
}
func (f *fakeImpl) VerifyConnection(context.Context) error { return nil }
func (f *fakeImpl) SupportsAttemptScopedConcurrency() bool { return f.attemptScoped }
func (f *fakeImpl) Cleanup() error                         { return nil }

func TestProviderCall(t *testing.T) {
	retain := 1
	perms, err := NewPermits(&config.StaticConfig{LLMMaxConcurrent: 2, RetainLLMMaxConcurrent: &retain})
	if err != nil {
		t.Fatal(err)
	}
	for _, scoped := range []bool{false, true} {
		impl := &fakeImpl{attemptScoped: scoped, reply: "ok\x00"}
		impl.held = func() bool { return perms.perOp["retain"].Locked() && !perms.global.Locked() }
		p := &Provider{Impl: impl, Defaults: CallDefaults{MaxRetries: ptr(4)}, StrictSchema: true, Permits: perms}
		res, err := p.Call(context.Background(), Request{Scope: "retain_extract_facts", MaxBackoff: ptr(5.0), StrictSchema: ptr(false)})
		if err != nil {
			t.Fatalf("scoped=%v: %v", scoped, err)
		}
		if res.Content != "ok" || res.Usage.InputTokens != 1 {
			t.Errorf("result %+v", res)
		}
		g := impl.got
		if g.MaxRetries != 4 || g.InitialBackoff != 1 || g.MaxBackoff != 5 || g.StrictSchema || (g.AttemptPermits != nil) != scoped {
			t.Errorf("scoped=%v params %+v", scoped, g)
		}
		if perms.perOp["retain"].Locked() || perms.global.Locked() {
			t.Error("permits not released")
		}
	}
	p := &Provider{Impl: &fakeImpl{held: func() bool { return true }}}
	if got := p.Params(Request{}); got.MaxRetries != 10 || got.InitialBackoff != 1 || got.MaxBackoff != 60 || got.StrictSchema {
		t.Errorf("fallbacks %+v", got)
	}
}

type namedFormat string

func (n namedFormat) FormatName() string { return string(n) }

type recorder struct{ got []CallRecord }

func (r *recorder) RecordLLMCall(_ context.Context, c CallRecord) { r.got = append(r.got, c) }

type failingImpl struct{ fakeImpl }

func (f *failingImpl) Call(ctx context.Context, p CallParams) (Result, error) {
	if rp := RequestParamsFrom(ctx); rp == nil || fmt.Sprint(rp.Keys()) != "[max_completion_tokens response_schema]" {
		return Result{}, fmt.Errorf("request params %v", rp)
	}
	SetResponseUsage(ctx, TokenUsage{InputTokens: 7, ThoughtsTokens: 2})
	return Result{}, &ResponseError{Msg: "bad json"}
}

func TestProviderTracesFailures(t *testing.T) {
	for _, c := range []struct {
		r    Request
		want string
	}{
		{Request{}, "<nil>"},
		{Request{Temperature: ptr(0.1), ResponseFormat: namedFormat("")}, `{"temperature": 0.1, "response_schema": "structured"}`},
		{Request{MaxCompletionTokens: ptr(64000), ResponseFormat: namedFormat("FactExtractionResponse")},
			`{"max_completion_tokens": 64000, "response_schema": "FactExtractionResponse"}`},
	} {
		got := "<nil>"
		if m := RequestParams(c.r); m != nil {
			got, _ = pyjson.Dumps(m, pyjson.Options{})
		}
		if got != c.want {
			t.Errorf("RequestParams = %s, want %s", got, c.want)
		}
	}
	rec := &recorder{}
	p := &Provider{Name: "openrouter", Model: "m", Impl: &failingImpl{}, Recorder: rec}
	_, err := p.Call(context.Background(), Request{Messages: []Message{{Role: "user", Content: "q"}}, MaxCompletionTokens: ptr(10),
		ResponseFormat: namedFormat("X")})
	var re *ResponseError
	if !errors.As(err, &re) || len(rec.got) != 1 {
		t.Fatalf("err %v, records %d", err, len(rec.got))
	}
	r := rec.got[0]
	if r.Provider != "openrouter" || r.Scope != "memory" || r.Usage != (TokenUsage{InputTokens: 7, ThoughtsTokens: 2}) || r.Err != err || len(r.Messages) != 1 {
		t.Errorf("record %+v", r)
	}
}

func TestPermits(t *testing.T) {
	if _, err := NewPermits(&config.StaticConfig{LLMMaxConcurrent: 1, ReflectLLMMaxConcurrent: ptr(0)}); err == nil ||
		err.Error() != "HINDSIGHT_API_REFLECT_LLM_MAX_CONCURRENT must be a positive integer, got 0" {
		t.Error(err)
	}
	p, _ := NewPermits(&config.StaticConfig{LLMMaxConcurrent: 1, MentalModelRefreshLLMMaxConcurrent: ptr(1)})
	if n := len(p.For("reflect_tool_call", "refresh_mental_model")); n != 2 {
		t.Errorf("refresh op: %d semaphores", n)
	}
	if n := len(p.For("reflect", "")); n != 1 {
		t.Errorf("reflect: %d semaphores", n)
	}
	ctx, cancel := context.WithCancel(context.Background())
	release, err := p.Acquire(ctx, "memory")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := p.Acquire(ctx, "memory"); !errors.Is(err, context.Canceled) {
		t.Errorf("acquire on a full cap with a cancelled ctx: %v", err)
	}
	release()
	if p.global.Locked() {
		t.Error("global permit stranded")
	}
}
