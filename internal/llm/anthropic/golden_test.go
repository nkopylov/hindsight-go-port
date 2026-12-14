package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var chatDir = filepath.Join("..", "..", "..", "testdata", "requests", "chat")

// upstream answers the i-th request with replies[i] (the last one from then on) and keeps the requests.
type upstream struct {
	replies  []map[string]any
	requests []json.RawMessage
	headers  []map[string]string
	urls     []string
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func (u *upstream) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	h := map[string]string{}
	for k, v := range req.Header {
		h[strings.ToLower(k)] = v[0]
	}
	u.requests, u.headers, u.urls = append(u.requests, body), append(u.headers, h), append(u.urls, req.Method+" "+req.URL.String())
	r := u.replies[min(len(u.requests), len(u.replies))-1]
	switch r["fail"] {
	case "timeout":
		<-req.Context().Done()
		return nil, req.Context().Err()
	case "read_timeout":
		return nil, &net.OpError{Op: "read", Err: timeoutError{}}
	case "conn":
		return nil, errors.New("dial tcp: connection refused")
	}
	status, _ := r["status"].(float64)
	text, _ := r["body"].(string)
	if status == 0 {
		status = 200
		or := func(k string, def any) any {
			if v, ok := r[k]; ok {
				return v
			}
			return def
		}
		blocks := or("blocks", []any{map[string]any{"type": "text", "text": or("content", "")}})
		b, _ := json.Marshal(map[string]any{"type": "message", "content": blocks, "stop_reason": or("stop", "end_turn"),
			"usage": or("usage", map[string]any{"input_tokens": 7, "output_tokens": 3})})
		text = string(b)
	}
	header := http.Header{"Content-Type": {"application/json"}}
	if hs, ok := r["headers"].(map[string]any); ok {
		for k, v := range hs {
			header.Set(k, v.(string))
		}
	}
	return &http.Response{StatusCode: int(status), Header: header, Body: io.NopCloser(strings.NewReader(text)), Request: req}, nil
}

type spans struct{ records []llm.CallRecord }

func (s *spans) RecordLLMCall(_ context.Context, r llm.CallRecord) { s.records = append(s.records, r) }

func scripted(o Options, replies ...map[string]any) (*LLM, *upstream, *[]float64, *spans) {
	l := New(o)
	up := &upstream{replies: replies}
	l.client = &http.Client{Transport: up}
	slept := []float64{}
	l.Sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d.Seconds()); return nil }
	l.Rand = func() float64 { return 0.5 }
	rec := &spans{}
	l.Recorder = rec
	return l, up, &slept, rec
}

func canonical(t *testing.T, raw []byte) string {
	t.Helper()
	c, err := jcs.Canonicalize(raw)
	if err != nil {
		t.Fatal(err)
	}
	return string(c)
}

type golden struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    json.RawMessage   `json:"body"`
}

func readGolden(t *testing.T, name, step string) golden {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(chatDir, name, step+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	if err := json.Unmarshal(data, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func compare(t *testing.T, step string, up *upstream, want golden) {
	t.Helper()
	if len(up.requests) != 1 {
		t.Fatalf("%s: %d requests", step, len(up.requests))
	}
	if got := up.urls[0]; got != want.Method+" "+want.URL {
		t.Errorf("%s: %s, want %s %s", step, got, want.Method, want.URL)
	}
	h := up.headers[0]
	if h["authorization"] != "Bearer dummy" {
		t.Errorf("%s: authorization %q", step, h["authorization"])
	}
	h["authorization"] = "Bearer <key>"
	gh, _ := json.Marshal(h)
	wh, _ := json.Marshal(want.Headers)
	if string(gh) != string(wh) {
		t.Errorf("%s: headers\n got %s\nwant %s", step, gh, wh)
	}
	if g, w := canonical(t, up.requests[0]), canonical(t, want.Body); g != w {
		t.Errorf("%s: body differs\n got %.3000s\nwant %.3000s", step, g, w)
	}
}

// The extraction, both re-asks and the startup probe send the requests of the Python goldens, with
// the schema in the prompt and as output_config.
func TestRequestGolden(t *testing.T) {
	schema, err := jsonschema.Retain(jsonschema.RetainConfig{Mode: "concise", CausalLinks: true, EntitiesAllowFreeForm: true})
	if err != nil {
		t.Fatal(err)
	}
	for name, strict := range map[string]string{"anthropic-soft": "false", "anthropic-strict": "true"} {
		t.Run(name, func(t *testing.T) {
			cfg, err := config.Load([]string{"HINDSIGHT_API_LLM_API_KEY=dummy", "HINDSIGHT_API_LLM_PROVIDER=anthropic",
				"HINDSIGHT_API_LLM_MODEL=claude-sonnet-4-5", "HINDSIGHT_API_LLM_STRICT_SCHEMA=" + strict})
			if err != nil {
				t.Fatal(err)
			}
			s := &cfg.Static
			o, err := OptionsFromConfig(s)
			if err != nil {
				t.Fatal(err)
			}
			for _, step := range []string{"01-extract", "02-reask-envelope", "03-reask-shape"} {
				var in struct{ Messages []llm.Message }
				if err := json.Unmarshal(readGolden(t, "openrouter-reasoning-strict", step).Body, &in); err != nil {
					t.Fatal(err)
				}
				l, up, _, _ := scripted(o, map[string]any{"content": `{"facts": []}`})
				n := s.RetainMaxCompletionTokens
				if _, err := l.Call(context.Background(), llm.CallParams{
					Messages: in.Messages, ResponseFormat: schema, MaxCompletionTokens: &n, Temperature: s.LLMTemperatureRetain,
					Scope: "retain_extract_facts", StrictSchema: s.LLMStrictSchemaRetain, SkipValidation: true,
				}); err != nil {
					t.Fatalf("%s: %v", step, err)
				}
				compare(t, step, up, readGolden(t, name, step))
			}
			l, up, _, _ := scripted(o, map[string]any{"content": "ok"})
			if err := l.VerifyConnection(context.Background()); err != nil {
				t.Fatal(err)
			}
			compare(t, "04-probe", up, readGolden(t, name, "04-probe"))
		})
	}
}

func TestVerifyConnectionFailure(t *testing.T) {
	l, _, slept, _ := scripted(Options{Model: "m"}, map[string]any{"status": 529.0, "body": `{"type": "error", "error": {"type": "overloaded_error"}}`})
	err := l.VerifyConnection(context.Background())
	want := "Failed to verify Anthropic connection: Error code: 529 - {'type': 'error', 'error': {'type': 'overloaded_error'}}"
	if err == nil || err.Error() != want || llm.PyClassOf(err) != "RuntimeError" || len(*slept) != 0 {
		t.Fatalf("%v, slept %v", err, *slept)
	}
}

// Without a key the provider is refused at startup with Python's text.
func TestKeyRequired(t *testing.T) {
	cfg, err := config.Load([]string{"HINDSIGHT_API_LLM_PROVIDER=anthropic"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = OptionsFromConfig(&cfg.Static)
	if err == nil || err.Error() != "HINDSIGHT_API_LLM_API_KEY environment variable is required for provider 'anthropic'" {
		t.Fatal(err)
	}
}

// Once an endpoint refused output_config, the running strict call and every later one put the
// schema in the prompt, and the operator's own output_config is left out too.
func TestOutputFormatRejected(t *testing.T) {
	schema := jsonschema.FromRaw("held", pyjson.NewOrderedMap())
	extra := object("output_config", object("effort", "low"), "top_k", int64(5))
	l, up, _, _ := scripted(Options{Model: "m", ExtraBody: extra},
		map[string]any{"status": 400.0, "body": `{"error": {"message": "output_config: Extra inputs are not permitted"}}`}, map[string]any{"content": "{}"})
	p := llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "q"}}, ResponseFormat: schema, StrictSchema: true, SkipValidation: true}
	for range 2 {
		if _, err := l.Call(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
	var keys []string
	for _, r := range up.requests {
		v, err := pyjson.Loads(r)
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, strings.Join(slices.Sorted(slices.Values(v.(*pyjson.OrderedMap).Keys())), " "))
	}
	soft := "max_tokens messages model system top_k"
	if want := []string{"max_tokens messages model output_config top_k", soft, soft}; !slices.Equal(keys, want) {
		t.Fatalf("%q", keys)
	}
}

// A provider that wraps the caller's cancellation would make the worker retry it.
func TestCancelled(t *testing.T) {
	l, _, _, _ := scripted(Options{Model: "m"}, map[string]any{"fail": "timeout"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := l.Call(ctx, llm.CallParams{MaxRetries: 3}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
