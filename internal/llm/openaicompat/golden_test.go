package openaicompat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
)

var repoRoot = filepath.Join("..", "..", "..")

const (
	traceCacheKey = "<sha256(str(trace_id))[:32]>"
	goldenTraceID = "00000000-0000-4000-8000-000000000001"
	inputsCase    = "openrouter-reasoning-strict"
)

var extractSteps = []string{"01-extract", "02-reask-envelope", "03-reask-shape"}

type goldenRequest struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    json.RawMessage   `json:"body"`
}

type goldenCase struct {
	Kind string            `json:"kind"`
	Case string            `json:"case"`
	Env  map[string]string `json:"env"`
}

// recorder answers every chat request like the P2.4 generator's fake upstream and keeps it.
type recorder struct {
	mu    sync.Mutex
	reqs  []goldenRequest
	reply string
}

var dropHeaders = []string{"content-length", "accept-encoding", "connection", "host"}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	h := map[string]string{}
	for k, v := range req.Header {
		k = strings.ToLower(k)
		switch {
		case slices.Contains(dropHeaders, k), strings.HasPrefix(k, "x-stainless-"):
		case strings.HasSuffix(req.URL.Path, "/api/chat") && k != "authorization": // those goldens hold no session headers
		case k == "authorization":
			h[k] = "Bearer <key>"
		default:
			h[k] = v[0]
		}
	}
	r.mu.Lock()
	r.reqs = append(r.reqs, goldenRequest{Method: req.Method, URL: req.URL.String(), Headers: h, Body: body})
	reply := r.reply
	r.mu.Unlock()
	if reply == "" {
		reply = `{"facts": []}`
	}
	content, _ := json.Marshal(reply)
	out := `{"id":"chatcmpl-golden","object":"chat.completion","created":0,"model":"m","choices":[{"index":0,` +
		`"message":{"role":"assistant","content":` + string(content) + `},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
	if strings.HasSuffix(req.URL.Path, "/api/chat") {
		out = `{"message":{"role":"assistant","content":` + string(content) + `},"done_reason":"stop","prompt_eval_count":1,"eval_count":1}`
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(out)), Request: req}, nil
}

func (r *recorder) take() []goldenRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.reqs
	r.reqs = nil
	return out
}

func readGolden(t *testing.T, caseName, step string) goldenRequest {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, "testdata", "requests", "chat", caseName, step+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var g goldenRequest
	if err := json.Unmarshal(data, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

// chatCases are the P2.4 chat cases this provider serves.
func chatCases(t *testing.T) []goldenCase {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, "testdata", "requests", "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var all []goldenCase
	if err := json.Unmarshal(data, &all); err != nil {
		t.Fatal(err)
	}
	var out []goldenCase
	for _, c := range all {
		if c.Kind == "chat" && slices.Contains(Providers, c.Env["HINDSIGHT_API_LLM_PROVIDER"]) {
			out = append(out, c)
		}
	}
	if len(out) != 18 {
		t.Fatalf("%d openai-compatible chat cases in index.json, want 18", len(out))
	}
	return out
}

func newGoldenLLM(t *testing.T, c goldenCase) (*LLM, *config.Config, *recorder) {
	t.Helper()
	env := []string{"HINDSIGHT_API_LLM_API_KEY=dummy"}
	for k, v := range c.Env {
		env = append(env, k+"="+v)
	}
	slices.Sort(env)
	cfg, err := config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	l, err := FromConfig(&cfg.Static)
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	l.Client = &http.Client{Transport: rec}
	return l, cfg, rec
}

func messagesOf(t *testing.T, g goldenRequest) []llm.Message {
	t.Helper()
	var b struct{ Messages []llm.Message }
	if err := json.Unmarshal(g.Body, &b); err != nil {
		t.Fatal(err)
	}
	return b.Messages
}

// compare checks method, URL, headers and the JCS form of the body against the golden.
func compare(t *testing.T, name string, got, want goldenRequest) {
	t.Helper()
	if got.Method != want.Method || got.URL != want.URL {
		t.Errorf("%s: %s %s, want %s %s", name, got.Method, got.URL, want.Method, want.URL)
	}
	gh, _ := json.Marshal(got.Headers)
	wh, _ := json.Marshal(want.Headers)
	if string(gh) != string(wh) {
		t.Errorf("%s: headers\n got %s\nwant %s", name, gh, wh)
	}
	gb, err := jcs.Canonicalize(got.Body)
	if err != nil {
		t.Fatal(err)
	}
	wb, err := jcs.Canonicalize(want.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(gb) != string(wb) {
		t.Errorf("%s: body differs\n got %.3000s\nwant %.3000s", name, gb, wb)
	}
}

// retainSchema is the response model of the generator's extraction (default bank config).
func retainSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	s, err := jsonschema.Retain(jsonschema.RetainConfig{Mode: "concise", CausalLinks: true, EntitiesAllowFreeForm: true})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The extraction and both re-asks of one _extract_facts_from_chunk call (the caller's messages,
// the retain schema, retain_max_completion_tokens and the retain temperature) produce the
// requests of the P2.4 goldens for every openai-compatible case: soft and strict, reasoning and
// not, json mode on and off, enforce-schema, OpenRouter routing, groq seed/tier, prompt_cache_key.
func TestRequestGolden(t *testing.T) {
	schema := retainSchema(t)
	for _, gc := range chatCases(t) {
		t.Run(gc.Case, func(t *testing.T) {
			l, cfg, rec := newGoldenLLM(t, gc)
			ctx := llm.WithTraceContext(context.Background(), &llm.TraceContext{TraceID: goldenTraceID})
			for _, step := range extractSteps {
				in := messagesOf(t, readGolden(t, inputsCase, step))
				n := cfg.Static.RetainMaxCompletionTokens
				_, err := l.Call(ctx, llm.CallParams{
					Messages: in, ResponseFormat: schema, MaxCompletionTokens: &n,
					Temperature: cfg.Static.LLMTemperatureRetain, Scope: "retain_extract_facts",
					MaxRetries: 0, InitialBackoff: 1, MaxBackoff: 60,
					StrictSchema: cfg.Static.LLMStrictSchemaRetain, SkipValidation: true,
				})
				if err != nil {
					t.Fatalf("%s: %v", step, err)
				}
				reqs := rec.take()
				if len(reqs) != 1 {
					t.Fatalf("%s: %d requests", step, len(reqs))
				}
				got := reqs[0]
				got.Body = maskCacheKey(t, got.Body, hash32(goldenTraceID))
				compare(t, step, got, readGolden(t, gc.Case, step))
			}
		})
	}
}

// The startup probe ("Say 'ok'", 512 tokens) equals the golden probe of every case; with no
// trace bound, api.openai.com gets the hash of the first message as prompt_cache_key.
func TestProbeGolden(t *testing.T) {
	for _, gc := range chatCases(t) {
		t.Run(gc.Case, func(t *testing.T) {
			l, _, rec := newGoldenLLM(t, gc)
			rec.reply = `{"ok": true}`
			if err := l.VerifyConnection(context.Background()); err != nil {
				t.Fatal(err)
			}
			reqs := rec.take()
			if len(reqs) != 1 {
				t.Fatalf("%d requests", len(reqs))
			}
			compare(t, "04-probe", reqs[0], readGolden(t, gc.Case, "04-probe"))
		})
	}
}

func maskCacheKey(t *testing.T, body json.RawMessage, want string) json.RawMessage {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	k, ok := m["prompt_cache_key"]
	if !ok {
		return body
	}
	if k != want {
		t.Errorf("prompt_cache_key %v, want sha256(trace_id)[:32] = %s", k, want)
	}
	out := strings.Replace(string(body), fmt.Sprintf(`"prompt_cache_key":%q`, want), fmt.Sprintf(`"prompt_cache_key":%q`, traceCacheKey), 1)
	return json.RawMessage(out)
}
