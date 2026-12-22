package providers_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/bedrock"
	"github.com/nkopylov/hindsight-go-port/internal/llm/gemini"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var (
	replayDir = filepath.Join("..", "..", "..", "testdata", "llm", "providers")
	toolsDir  = filepath.Join("..", "..", "..", "testdata", "llm", "callwithtools")
	noise     = regexp.MustCompile(`^(?:(?:connection|accept|accept-encoding|content-length): .*|user-agent: (?:hindsight/gemini|[^h]).*)$`)
	signature = regexp.MustCompile(`[0-9a-f]{64}$`)
	scopeDate = regexp.MustCompile(`/\d{8}/`)
)

func get(v any, key string) any {
	if m, ok := v.(*pyjson.OrderedMap); ok {
		x, _ := m.Get(key)
		return x
	}
	return nil
}

func object(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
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

func boolPtr(v any) *bool {
	b, ok := v.(bool)
	if !ok {
		return nil
	}
	return &b
}

func dumps(t *testing.T, v any) string {
	t.Helper()
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func decode(t *testing.T, raw []byte) any {
	t.Helper()
	v, err := pyjson.Loads(bytes.TrimSpace(raw))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func readJSON(t *testing.T, path string) any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return decode(t, raw)
}

// scripted answers each request with the next scripted reply, the last one repeated, like the oracle's server.
type scripted struct {
	url      string
	replies  []any
	tokens   []any
	mu       sync.Mutex
	requests []any
	// tokenRequests are what a token endpoint or the metadata server was asked for.
	tokenRequests []any
}

// serveToken answers a token endpoint and the metadata server; false for any other path.
func (s *scripted) serveToken(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Metadata-Flavor", "Google")
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.URL.Path == "/token":
		_ = r.ParseForm()
		form := object()
		for _, k := range slices.Sorted(maps.Keys(r.PostForm)) {
			form.Set(k, strings.ReplaceAll(r.PostForm.Get(k), s.url, "{url}"))
			if k == "assertion" {
				form.Set(k, jwtClaims(r.PostForm.Get(k), s.url))
			}
		}
		s.tokenRequests = append(s.tokenRequests, form)
	case r.URL.Path == "/computeMetadata/v1/instance/service-accounts/default/token":
		s.tokenRequests = append(s.tokenRequests, object("metadata", "scopes="+r.URL.Query().Get("scopes")))
	case strings.HasPrefix(r.URL.Path, "/computeMetadata/"):
		_, _ = io.WriteString(w, "metadata-project")
		return true
	default:
		return false
	}
	token := s.tokens[min(len(s.tokenRequests), len(s.tokens))-1]
	w.Header().Set("Content-Type", "application/json")
	if n, ok := get(token, "status").(int64); ok {
		w.WriteHeader(int(n))
		token = get(token, "body")
	}
	text, _ := pyjson.Dumps(token, pyjson.Options{})
	_, _ = io.WriteString(w, text)
	return true
}

func jwtClaims(token, url string) any {
	parts := strings.Split(token, ".")
	raw, _ := base64.RawURLEncoding.DecodeString(parts[0])
	head, _ := pyjson.Loads(raw)
	raw, _ = base64.RawURLEncoding.DecodeString(parts[1])
	claims, _ := pyjson.Loads(raw)
	exp, _ := get(claims, "exp").(int64)
	iat, _ := get(claims, "iat").(int64)
	return object("alg", get(head, "alg"), "kid", get(head, "kid"), "aud", strings.ReplaceAll(strOf(get(claims, "aud")), url, "{url}"),
		"exp", exp-iat, "iss", get(claims, "iss"), "scope", get(claims, "scope"))
}

// writeFiles writes the call's "files" to a new folder.
func writeFiles(t *testing.T, args *pyjson.OrderedMap, url string) string {
	t.Helper()
	dir := t.TempDir()
	files, ok := get(args, "files").(*pyjson.OrderedMap)
	if !ok {
		return dir
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	private := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	for name, content := range files.All() {
		filled := object()
		for k, v := range content.(*pyjson.OrderedMap).All() {
			filled.Set(k, strings.NewReplacer("{url}", url, "{private_key}", private).Replace(v.(string)))
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(dumps(t, filled)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func (s *scripted) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.serveToken(w, r) {
		return
	}
	w.Header().Del("Metadata-Flavor")
	raw, _ := io.ReadAll(r.Body)
	body, err := pyjson.Loads(bytes.ReplaceAll(raw, []byte(s.url), []byte("{url}")))
	if err != nil {
		body = "not JSON: " + string(raw)
	}
	if m, ok := body.(*pyjson.OrderedMap); ok {
		sorted := object()
		for _, k := range slices.Sorted(slices.Values(m.Keys())) {
			sorted.Set(k, get(m, k))
		}
		body = sorted
	}
	var names []string
	for k, v := range r.Header {
		if k = strings.ToLower(k); !noise.MatchString(k + ": " + v[0]) {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	headers := object()
	for _, k := range names {
		headers.Set(k, r.Header.Get(k))
	}
	if get(headers, "x-amz-date") != nil {
		headers.Set("x-amz-date", "{date}")
		auth := signature.ReplaceAllString(strOf(get(headers, "authorization")), "{signature}")
		headers.Set("authorization", scopeDate.ReplaceAllString(auth, "/{date}/"))
	}
	s.mu.Lock()
	s.requests = append(s.requests, object("method", r.Method, "path", r.RequestURI, "headers", headers, "body", body))
	reply := s.replies[min(len(s.requests), len(s.replies))-1]
	s.mu.Unlock()
	switch get(reply, "fail") {
	case "timeout":
		<-r.Context().Done()
		return
	case "disconnect":
		panic(http.ErrAbortHandler)
	}
	w.Header().Set("Content-Type", "application/json")
	if h, ok := get(reply, "headers").(*pyjson.OrderedMap); ok {
		for k, v := range h.All() {
			w.Header().Set(k, v.(string))
		}
	}
	if n, ok := get(reply, "status").(int64); ok {
		w.WriteHeader(int(n))
	}
	text, ok := get(reply, "body").(string)
	if !ok {
		v := get(reply, "body")
		if v == nil {
			v = object()
		}
		text, _ = pyjson.Dumps(v, pyjson.Options{})
	}
	_, _ = io.WriteString(w, text)
}

type recorded struct{ records []any }

func (r *recorded) RecordLLMCall(_ context.Context, c llm.CallRecord) {
	msgs := []any{}
	for _, m := range c.Messages {
		msgs = append(msgs, object("role", m.Role, "content", m.ContentValue()))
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

// formatOf is the response format an operation passes, as the oracle's "format" names it.
func formatOf(t *testing.T, spec any) llm.ResponseFormat {
	t.Helper()
	switch kind := strOf(get(spec, "kind")); kind {
	case "":
		return nil
	case "retain":
		s, err := jsonschema.Retain(jsonschema.RetainConfig{Mode: "concise", CausalLinks: true, EntitiesAllowFreeForm: true})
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
	default:
		t.Fatalf("unknown format %s", kind)
		return nil
	}
}

func messagesOf(v any) []llm.Message {
	var out []llm.Message
	list, _ := v.([]any)
	for _, d := range list {
		m := llm.Message{Role: strOf(get(d, "role")), Content: strOf(get(d, "content")), ToolCallID: strOf(get(d, "tool_call_id"))}
		calls, _ := get(d, "tool_calls").([]any)
		for _, c := range calls {
			args, _ := pyjson.LoadsString(strOf(get(get(c, "function"), "arguments")))
			m.ToolCalls = append(m.ToolCalls, llm.ToolCall{ID: strOf(get(c, "id")), Name: strOf(get(get(c, "function"), "name")),
				Arguments: args.(*pyjson.OrderedMap)})
		}
		out = append(out, m)
	}
	return out
}

func toolsOf(v any) []llm.Tool {
	var out []llm.Tool
	list, _ := v.([]any)
	for _, d := range list {
		fn := get(d, "function")
		params, _ := get(fn, "parameters").(*pyjson.OrderedMap)
		out = append(out, llm.Tool{Name: strOf(get(fn, "name")), Description: strOf(get(fn, "description")), Parameters: params})
	}
	return out
}

func toolResult(r *llm.ToolCallResult) *pyjson.OrderedMap {
	var content any
	if r.Content != nil {
		content = *r.Content
	}
	calls := []any{}
	for _, c := range r.ToolCalls {
		id := c.ID
		if strings.HasPrefix(id, "call_") {
			id = id[:len(id)-12] + strings.Repeat("0", 12)
		}
		calls = append(calls, object("id", id, "name", c.Name, "arguments", c.Arguments))
	}
	return object("content", content, "tool_calls", calls, "finish_reason", r.FinishReason, "input_tokens", r.InputTokens,
		"output_tokens", r.OutputTokens, "cached_tokens", r.CachedTokens, "thoughts_tokens", r.ThoughtsTokens)
}

// setHooks makes the backoff of a provider instant and its jitter draw 0.5.
func setHooks(t *testing.T, impl llm.Interface, sleep func(context.Context, time.Duration) error) {
	t.Helper()
	half := func() float64 { return 0.5 }
	switch l := impl.(type) {
	case *openaicompat.LLM:
		l.Sleep, l.Rand = sleep, half
	case *bedrock.LLM:
		l.Sleep, l.Rand = sleep, half
	case *gemini.LLM:
		l.Sleep, l.Rand = sleep, half
	default:
		t.Fatalf("no hooks for %T", impl)
	}
}

// setEnv makes the environment exactly env for what the providers read outside the configuration.
func setEnv(t *testing.T, env []string) {
	t.Helper()
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		for _, p := range []string{"AWS_", "GOOGLE_", "OPENAI_", "GEMINI_"} {
			if strings.HasPrefix(k, p) {
				t.Setenv(k, v)
				_ = os.Unsetenv(k)
			}
		}
	}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
}

// runCall makes the call the oracle's providers.call makes of args and reports it the same way.
func runCall(t *testing.T, args *pyjson.OrderedMap) *pyjson.OrderedMap {
	t.Helper()
	up := &scripted{replies: get(args, "replies").([]any), requests: []any{}}
	srv := httptest.NewServer(up)
	up.url = srv.URL
	up.tokens, _ = get(args, "tokens").([]any)
	dir := writeFiles(t, args, srv.URL)
	fill := strings.NewReplacer("{url}", srv.URL, "{host}", strings.TrimPrefix(srv.URL, "http://"), "{dir}", dir)
	defer srv.Close()
	defer srv.CloseClientConnections()
	var env []string
	for k, v := range get(args, "env").(*pyjson.OrderedMap).All() {
		env = append(env, k+"="+fill.Replace(v.(string)))
	}
	setEnv(t, env)
	out := object("content", nil, "usage", nil, "error", nil)
	rec := &recorded{records: []any{}}
	sleeps := []any{}
	err := func() error {
		cfg, err := config.Load(env)
		if err != nil {
			return err
		}
		timeout := 30.0
		if slices.ContainsFunc(up.replies, func(r any) bool { return get(r, "fail") == "timeout" }) {
			timeout = 0.3
		}
		impl, name, model, err := providers.New(cfg, &timeout, clock.NewFixed(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)), rec)
		if err != nil {
			return openaicompat.PyError("ValueError", err.Error())
		}
		setHooks(t, impl, func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d.Seconds())
			return nil
		})
		p := &llm.Provider{Name: name, Model: model, Impl: impl, Recorder: rec}
		retries, initial, maxBackoff := 2, 1.0, 60.0
		if n := intPtr(get(args, "max_retries")); n != nil {
			retries = *n
		}
		if f := floatPtr(get(args, "max_backoff")); f != nil {
			maxBackoff = *f
		}
		ctx := context.Background()
		if tools := get(args, "tools"); tools != nil {
			choice := get(tools, "tool_choice")
			res, err := p.CallWithTools(ctx, llm.ToolCallParams{Messages: messagesOf(get(tools, "messages")), Tools: toolsOf(get(tools, "tools")),
				DeclaredTools: toolsOf(get(tools, "declared_tools")), MaxCompletionTokens: intPtr(get(tools, "max_completion_tokens")),
				Scope:      strOf(get(tools, "scope")),
				ToolChoice: llm.ToolChoice{Mode: llm.ToolChoiceMode(strOf(get(choice, "mode"))), FunctionName: strOf(get(choice, "function_name"))},
				MaxRetries: &retries, InitialBackoff: &initial, MaxBackoff: &maxBackoff, StrictSchema: boolPtr(get(args, "strict"))})
			if err == nil {
				out.Set("result", toolResult(res))
			}
			return err
		}
		if get(args, "verify") == true {
			return impl.VerifyConnection(ctx)
		}
		res, err := p.Call(ctx, llm.Request{Messages: messagesOf(get(args, "messages")), ResponseFormat: formatOf(t, get(args, "format")),
			MaxCompletionTokens: intPtr(get(args, "max_completion_tokens")), Temperature: floatPtr(get(args, "temperature")),
			Scope: strOf(get(args, "scope")), MaxRetries: &retries, InitialBackoff: &initial, MaxBackoff: &maxBackoff, SkipValidation: true,
			StrictSchema: boolPtr(get(args, "strict"))})
		if err == nil {
			out.Set("content", res.Content)
			u := res.Usage
			out.Set("usage", object("input_tokens", u.InputTokens, "output_tokens", u.OutputTokens, "total_tokens", u.TotalTokens,
				"cached_tokens", u.CachedTokens, "thoughts_tokens", u.ThoughtsTokens))
		}
		return err
	}()
	if err != nil {
		var status any
		if c, ok := llm.StatusCodeOf(err); ok {
			status = int64(c)
		}
		// The reference counts a quota deferral as transient too; here the callers know it by its type.
		out.Set("error", object("class", llm.PyClassOf(err), "message", strings.ReplaceAll(err.Error(), srv.URL, "{url}"),
			"transient", llm.IsTransientRemoteError(err) || errors.As(err, new(*llm.RateLimitResetError)), "status", status))
	}
	if up.tokenRequests != nil {
		out.Set("token_requests", up.tokenRequests)
	}
	out.Set("requests", up.requests)
	out.Set("sleeps", sleeps)
	out.Set("records", rec.records)
	return out
}

// differences compares a run with the oracle's report part by part, key order included.
func differences(t *testing.T, got *pyjson.OrderedMap, want any) []string {
	t.Helper()
	var out []string
	if asked := get(want, "token_requests"); asked != nil && get(got, "token_requests") == nil {
		out = append(out, "no token was asked for, python asked for "+dumps(t, asked))
	}
	for k, g := range got.All() {
		w := get(want, k)
		if k == "sleeps" {
			floats := []any{}
			for _, s := range w.([]any) {
				floats = append(floats, *floatPtr(s))
			}
			w = floats
		}
		// LiteLLM's text of a failed connection ends in its HTTP client's own words or a traceback.
		const dropped = "litellm.APIConnectionError: "
		if k == "error" && strings.HasPrefix(strOf(get(g, "message")), dropped) && strings.HasPrefix(strOf(get(w, "message")), dropped) {
			g.(*pyjson.OrderedMap).Set("message", dropped)
			w.(*pyjson.OrderedMap).Set("message", dropped)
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

// Each provider built from the environment sends the recorded requests of the reference and reads the scripted
// replies into the same results, errors, sleeps and trace records. The files come from tools/goldens/providers.py.
func TestGoldenProviders(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(replayDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 50 {
		t.Fatalf("%d goldens; run tools/goldens/providers.py", len(files))
	}
	for _, f := range files {
		t.Run(strings.TrimSuffix(filepath.Base(f), ".json"), func(t *testing.T) {
			g := readJSON(t, f)
			args := get(g, "args").(*pyjson.OrderedMap)
			if turn := strOf(get(args, "turn")); turn != "" {
				args.Set("tools", get(readJSON(t, filepath.Join(toolsDir, turn)), "input"))
			}
			for _, d := range differences(t, runCall(t, args), get(g, "want")) {
				t.Error(d)
			}
		})
	}
}

func decodeArgs(t *testing.T, args any) *pyjson.OrderedMap {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return decode(t, raw).(*pyjson.OrderedMap)
}
