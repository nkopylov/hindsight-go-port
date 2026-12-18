package embeddings

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/tei"
)

var updateTEI = flag.Bool("update", false, "rewrite testdata/embeddings/tei_remote.json from the oracle (HS_ORACLE=1)")

var teiGoldenPath = filepath.Join(repoRoot, "testdata", "embeddings", "tei_remote.json")

// teiReply is one scripted answer; see tools/pyoracle/ns_embeddings.py embeddings.tei_remote.
type teiReply struct {
	Status  int               `json:"status,omitempty"`
	Body    string            `json:"body"`
	Headers map[string]string `json:"headers,omitempty"`
	Close   bool              `json:"close,omitempty"`
}

type teiCall struct {
	Texts     []string `json:"texts"`
	InputType string   `json:"input_type,omitempty"`
	Ensure    bool     `json:"ensure,omitempty"`
}

type teiArgs struct {
	Env     map[string]string `json:"env"`
	Replies []teiReply        `json:"replies"`
	Calls   []teiCall         `json:"calls"`
}

type teiTraces struct {
	mu   sync.Mutex
	rows []any
}

func (r *teiTraces) RecordEmbeddingCall(_ context.Context, c CallRecord) {
	var class any
	if c.Err != nil {
		class = llm.PyClassOf(c.Err)
	}
	texts := make([]any, len(c.Texts))
	for i, t := range c.Texts {
		texts[i] = t
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows = append(r.rows, map[string]any{"provider": c.Provider, "model": c.Model, "scope": c.Scope,
		"input": map[string]any{"texts": texts}, "input_count": c.InputCount, "input_tokens": c.InputTokens, "error": class})
}

func pyError(err error, url string) []string {
	class := "RuntimeError"
	var c llm.PyClasser
	if errors.As(err, &c) {
		class = c.PyClass()
	}
	return []string{class, strings.ReplaceAll(err.Error(), url, "{url}")}
}

// run plays a on the Go client and returns what embeddings.tei_remote returns.
func (a teiArgs) run(t testing.TB) any {
	var mu sync.Mutex
	requests := []any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		headers := map[string]string{}
		for _, h := range []string{"content-type", "user-agent", "accept"} {
			if v := r.Header.Get(h); v != "" {
				headers[h] = v
			}
		}
		mu.Lock()
		reply := a.Replies[min(len(requests), len(a.Replies)-1)]
		requests = append(requests, map[string]any{"method": r.Method, "path": r.URL.Path, "headers": headers, "body": string(body)})
		mu.Unlock()
		if reply.Close {
			if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = c.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		for k, v := range reply.Headers {
			w.Header().Set(k, v)
		}
		if reply.Status != 0 {
			w.WriteHeader(reply.Status)
		}
		_, _ = io.WriteString(w, reply.Body)
	}))
	defer srv.Close()

	var environ []string
	for k, v := range a.Env {
		environ = append(environ, k+"="+strings.ReplaceAll(v, "{url}", srv.URL))
	}
	cfg, err := config.Parse(environ)
	if err != nil {
		t.Fatal(err)
	}
	c, err := FromConfig(&cfg.Static, nil)
	if err != nil {
		var ce *config.Error
		if !errors.As(err, &ce) {
			t.Fatal(err)
		}
		return map[string]any{"create_error": []string{"ValueError", err.Error()}}
	}
	sleeps := []float64{}
	c.TEI.Sleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d.Round(time.Microsecond).Seconds())
		return nil
	}
	c.TEI.Uniform = func(lo, hi float64) float64 { return lo + (hi-lo)*0.5 }
	traces := &teiTraces{rows: []any{}}
	c.Recorder = traces
	ctx := context.Background()
	out := map[string]any{}
	calls := []any{}
	if err := c.Initialize(ctx); err != nil {
		out["init_error"] = pyError(err, srv.URL)
		a.Calls = nil
	} else {
		out["model_id"] = c.ModelID()
	}
	for _, call := range a.Calls {
		res := map[string]any{}
		if call.Ensure {
			err = c.EnsureReachable(ctx)
			res["ok"] = true
		} else {
			var vecs [][]float64
			vecs, err = c.Embed(ctx, call.Texts, InputType(call.InputType))
			if vecs == nil {
				vecs = [][]float64{}
			}
			res["vectors"] = vecs
		}
		if err != nil {
			res = map[string]any{"error": pyError(err, srv.URL)}
		}
		res["down"] = c.Down()
		calls = append(calls, res)
	}
	mu.Lock()
	defer mu.Unlock()
	out["calls"], out["requests"], out["sleeps"], out["traces"] = calls, requests, sleeps, traces.rows
	return out
}

func teiEnv(extra ...string) map[string]string {
	env := map[string]string{"HINDSIGHT_API_EMBEDDINGS_PROVIDER": "tei", "HINDSIGHT_API_EMBEDDINGS_TEI_URL": "{url}",
		"HINDSIGHT_API_EMBEDDINGS_MAX_CONCURRENT_REQUESTS": "1"}
	for i := 0; i < len(extra); i += 2 {
		env["HINDSIGHT_API_EMBEDDINGS_"+extra[i]] = extra[i+1]
	}
	return env
}

func teiGoldenArgs() map[string]teiArgs {
	info := teiReply{Body: `{"model_id": "BAAI/bge-small-en-v1.5", "max_input_length": 512}`}
	vec := teiReply{Body: `[[0.5, -0.25, 1]]`}
	with := func(rs ...teiReply) []teiReply { return append([]teiReply{info, vec}, rs...) }
	doc := func(texts ...string) teiCall {
		return teiCall{Texts: append([]string{}, texts...), InputType: "document"}
	}
	query := func(texts ...string) teiCall { return teiCall{Texts: append([]string{}, texts...), InputType: "query"} }
	one := []teiCall{doc("Anna started at Siemens in Munich.")}
	three := `[[0.5, -0.25, 1], [0, 0, 0.125], [1e-3, 2, -3]]`
	status := func(code int, body string, h ...string) teiReply {
		r := teiReply{Status: code, Body: body}
		if len(h) > 0 {
			r.Headers = map[string]string{"Retry-After": h[0]}
		}
		return r
	}
	return map[string]teiArgs{
		"tei":             {Env: teiEnv(), Replies: with(vec), Calls: one},
		"tei_upper":       {Env: teiEnv("PROVIDER", "TEI", "TEI_URL", "{url}/"), Replies: with(vec), Calls: one},
		"tei_unicode":     {Env: teiEnv(), Replies: with(teiReply{Body: three}), Calls: []teiCall{doc("Привет 🧠 \"x\"\n", "", "日本語")}},
		"tei_prefixes":    {Env: teiEnv("QUERY_PREFIX", "query: ", "PASSAGE_PREFIX", "passage: "), Replies: with(vec), Calls: []teiCall{query("where?"), doc("there")}},
		"tei_truncate":    {Env: teiEnv("MAX_INPUT_TOKENS", "4", "QUERY_PREFIX", "query: "), Replies: with(vec), Calls: []teiCall{query("one two three four five six seven")}},
		"tei_batches":     {Env: teiEnv("TEI_BATCH_SIZE", "2"), Replies: with(teiReply{Body: `[[1, 2, 3], [4, 5, 6]]`}, teiReply{Body: `[[7, 8, 9]]`}), Calls: []teiCall{doc("a", "b", "c")}},
		"tei_empty_texts": {Env: teiEnv(), Replies: with(vec), Calls: []teiCall{doc()}},
		"tei_retry_after": {Env: teiEnv(), Replies: with(status(429, `{"error": "Model is overloaded"}`, "2"), status(503, "busy"),
			status(429, "x", "1000"), vec), Calls: one},
		"tei_retries_exhausted": {Env: teiEnv(), Replies: with(status(500, strings.Repeat("ü", 600))), Calls: one},
		"tei_permanent":         {Env: teiEnv(), Replies: with(status(413, `{"error": "batch too large"}`)), Calls: one},
		"tei_disconnected":      {Env: teiEnv(), Replies: with(teiReply{Close: true}), Calls: one},
		"tei_down_then_ensure": {Env: teiEnv(), Replies: with(status(503, "a"), status(503, "b"), status(503, "c"), status(503, "d"), status(503, "e"),
			status(503, "f"), status(503, "g"), status(503, "h"), vec), Calls: []teiCall{doc("x"), {Ensure: true}, {Ensure: true}, doc("y")}},
		"tei_ensure_permanent": {Env: teiEnv(), Replies: with(status(500, "a"), status(500, "b"), status(500, "c"), status(500, "d"), status(400, "bad")),
			Calls: []teiCall{doc("x"), {Ensure: true}, {Ensure: true}}},
		"tei_ensure_healthy":    {Env: teiEnv(), Replies: with(vec), Calls: []teiCall{{Ensure: true}}},
		"tei_short":             {Env: teiEnv(), Replies: with(vec), Calls: []teiCall{doc("a", "b")}},
		"tei_wrong_dimension":   {Env: teiEnv(), Replies: with(teiReply{Body: `[[0.5, 1]]`}), Calls: one},
		"tei_empty_vector":      {Env: teiEnv(), Replies: with(teiReply{Body: `[[]]`}), Calls: one},
		"tei_init_down":         {Env: teiEnv(), Replies: []teiReply{status(502, "down")}, Calls: one},
		"tei_init_403":          {Env: teiEnv(), Replies: []teiReply{status(403, `{"error": "forbidden"}`)}, Calls: one},
		"tei_init_probe_fails":  {Env: teiEnv(), Replies: []teiReply{info, status(422, "probe")}, Calls: one},
		"tei_init_no_vectors":   {Env: teiEnv(), Replies: []teiReply{info, {Body: "[]"}}, Calls: one},
		"tei_init_no_model_id":  {Env: teiEnv(), Replies: []teiReply{{Body: "{}"}, vec, vec}, Calls: one},
		"tei_init_not_object":   {Env: teiEnv(), Replies: []teiReply{{Body: "[1]"}}, Calls: one},
		"tei_init_disconnected": {Env: teiEnv(), Replies: []teiReply{{Close: true}}, Calls: one},
		"tei_missing_url":       {Env: map[string]string{"HINDSIGHT_API_EMBEDDINGS_PROVIDER": "tei"}, Replies: with(vec), Calls: one},
		"tei_empty_url":         {Env: teiEnv("TEI_URL", ""), Replies: with(vec), Calls: one},
	}
}

func normalizeJSON(t testing.TB, v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestGoldenTEI: requests (path, body bytes, headers), vectors, errors, backoff sleeps, health note,
// model id and trace rows equal the answers recorded from 1.3.0's RemoteTEIEmbeddings.
func TestGoldenTEI(t *testing.T) {
	cases := teiGoldenArgs()
	if *updateTEI {
		oracletest.Cases(t)
		pool := oracletest.Pool(t, oracle.Options{})
		want := map[string]json.RawMessage{}
		for name, a := range cases {
			var raw json.RawMessage
			if err := pool.CallInto(context.Background(), "embeddings.tei_remote", a, &raw); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			want[name] = raw
		}
		b, err := json.MarshalIndent(want, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(teiGoldenPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(teiGoldenPath, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(teiGoldenPath)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	if len(want) != len(cases) {
		t.Errorf("%d goldens for %d cases", len(want), len(cases))
	}
	for name, a := range cases {
		t.Run(name, func(t *testing.T) {
			if got := normalizeJSON(t, a.run(t)); !reflect.DeepEqual(got, want[name]) {
				g, _ := json.MarshalIndent(got, "", " ")
				w, _ := json.MarshalIndent(want[name], "", " ")
				t.Errorf("go\n%s\npython\n%s", g, w)
			}
		})
	}
}

var teiWords = []string{"Anna", "Siemens", "café", "🧠", "日本語", "Привет", "\n", "  ", "\"", "\\", "x", "1999"}

func genTEIText(r *rand.Rand) string {
	var b strings.Builder
	for i := range r.IntN(8) {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(teiWords[r.IntN(len(teiWords))])
	}
	return b.String()
}

func genTEIArgs(r *rand.Rand) teiArgs {
	dim := 1 + r.IntN(4)
	vector := func() string {
		d := dim
		if r.IntN(12) == 0 {
			d = r.IntN(dim + 2)
		}
		xs := make([]string, d)
		for i := range xs {
			xs[i] = strconv.FormatFloat((r.Float64()-0.5)*4, 'g', -1, 64)
			if r.IntN(8) == 0 {
				xs[i] = strconv.Itoa(r.IntN(5) - 2)
			}
		}
		return "[" + strings.Join(xs, ", ") + "]"
	}
	env := teiEnv()
	if r.IntN(2) == 0 {
		env["HINDSIGHT_API_EMBEDDINGS_TEI_BATCH_SIZE"] = strconv.Itoa(1 + r.IntN(3))
	}
	if r.IntN(3) == 0 {
		env["HINDSIGHT_API_EMBEDDINGS_QUERY_PREFIX"] = "query: "
	}
	if r.IntN(3) == 0 {
		env["HINDSIGHT_API_EMBEDDINGS_MAX_INPUT_TOKENS"] = strconv.Itoa(r.IntN(6))
	}
	// The probe's vector has the full dimension: 1.3.0 accepts a zero-length one as dimension 0, the port refuses it.
	probe := make([]string, dim)
	for i := range probe {
		probe[i] = "0.5"
	}
	a := teiArgs{Env: env, Replies: []teiReply{{Body: `{"model_id": "m"}`}, {Body: "[[" + strings.Join(probe, ", ") + "]]"}}}
	if r.IntN(10) == 0 {
		a.Replies[0] = teiReply{Status: []int{404, 500, 503}[r.IntN(3)], Body: "x"}
	}
	for range 1 + r.IntN(4) {
		if r.IntN(5) == 0 {
			a.Calls = append(a.Calls, teiCall{Ensure: true})
			continue
		}
		texts := make([]string, r.IntN(5))
		for i := range texts {
			texts[i] = genTEIText(r)
		}
		a.Calls = append(a.Calls, teiCall{Texts: texts, InputType: []string{"document", "query"}[r.IntN(2)]})
	}
	for range 1 + r.IntN(10) {
		switch r.IntN(6) {
		case 0:
			reply := teiReply{Status: []int{400, 408, 413, 422, 424, 429, 500, 502, 503}[r.IntN(9)], Body: genTEIText(r)}
			if r.IntN(3) == 0 {
				reply.Headers = map[string]string{"Retry-After": []string{"0", "1", "3", "1000", "x", "Infinity"}[r.IntN(6)]}
			}
			a.Replies = append(a.Replies, reply)
		case 1:
			a.Replies = append(a.Replies, teiReply{Close: true})
		default:
			vs := make([]string, 1+r.IntN(4))
			for i := range vs {
				vs[i] = vector()
			}
			a.Replies = append(a.Replies, teiReply{Body: "[" + strings.Join(vs, ", ") + "]"})
		}
	}
	return a
}

// TestOracleTEI plays random configurations, answers and calls on both sides.
func TestOracleTEI(t *testing.T) {
	n := min(oracletest.Cases(t), 1500)
	r := oracletest.Rand(t)
	pool := oracletest.Pool(t, oracle.Options{})
	cases := make([]oracletest.Case, n)
	for i := range cases {
		a := genTEIArgs(r)
		cases[i] = oracletest.Case{Fn: "embeddings.tei_remote", Args: a, Want: func() any { return a.run(t) }}
	}
	oracletest.Run(t, pool, cases)
}

func TestTEIRetryDelay(t *testing.T) {
	zero := func(lo, hi float64) float64 { return 0 }
	h := func(v string) http.Header { return http.Header{"Retry-After": {v}} }
	now := func() time.Time { return time.Date(2026, 7, 28, 0, 0, 0, 0, time.UTC) }
	for _, c := range []struct {
		name     string
		h        http.Header
		fallback float64
		timeout  float64
		uniform  func(lo, hi float64) float64
		want     float64
	}{
		{"retry-after wins", h("3"), 0.5, 30, zero, 3},
		{"http date", h("Tue, 28 Jul 2026 00:00:03 GMT"), 0.5, 30, zero, 3},
		{"jitter spans half", http.Header{}, 2, 30, func(lo, hi float64) float64 { return 0.25 }, 2.25},
		{"infinity falls back", h("Infinity"), 0.5, 30, zero, 0.5},
		{"nan falls back", h("NaN"), 0.5, 30, zero, 0.5},
		{"malformed falls back", h("not-a-delay"), 0.5, 30, zero, 0.5},
		{"capped", h("1000000"), 0.5, 30, zero, tei.MaxRetryDelaySeconds},
		{"short timeout lowers the cap", h("1000000"), 0.5, 1, zero, 1},
		{"capped jitters downward", h("1000000"), 0.5, 30, func(lo, hi float64) float64 { return 0.75 }, tei.MaxRetryDelaySeconds - 0.75},
		{"zero", http.Header{}, 0, 30, func(lo, hi float64) float64 { t.Fatal("uniform called"); return 0 }, 0},
	} {
		if got := tei.RetryDelay(c.h, c.fallback, c.timeout, c.uniform, now); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	var lo, hi float64
	tei.RetryDelay(http.Header{}, 2, 30, func(l, h float64) float64 { lo, hi = l, h; return 0 }, now)
	if lo != 0 || hi != 1 {
		t.Errorf("fallback jitter window [%v, %v], want [0, 1]", lo, hi)
	}
	tei.RetryDelay(h("1000000"), 0.5, 30, func(l, h float64) float64 { lo, hi = l, h; return 0 }, now)
	if lo != 0 || hi != tei.MaxRetryDelaySeconds*0.5 {
		t.Errorf("capped jitter window [%v, %v], want [0, 2.5]", lo, hi)
	}
}
