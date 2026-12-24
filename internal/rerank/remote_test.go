package rerank

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"maps"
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
	"github.com/nkopylov/hindsight-go-port/internal/harness/hosted"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
)

var updateGoldens = flag.Bool("update", false, "rewrite testdata/recall/rerank_remote.json from the oracle (HS_ORACLE=1)")

var goldenPath = filepath.Join("..", "..", "testdata", "recall", "rerank_remote.json")

// remoteReply is one scripted answer; see tools/pyoracle/recall/rerank_remote.py.
type remoteReply struct {
	Status  int               `json:"status,omitempty"`
	Body    string            `json:"body"`
	Headers map[string]string `json:"headers,omitempty"`
	Close   bool              `json:"close,omitempty"`
	Hang    bool              `json:"hang,omitempty"`
}

type remoteCall struct {
	Pairs   [][2]string `json:"pairs"`
	Advance float64     `json:"advance"`
}

type remoteArgs struct {
	Env     map[string]string `json:"env"`
	Replies []remoteReply     `json:"replies"`
	Calls   []remoteCall      `json:"calls"`
	BankID  *string           `json:"bank_id"`
	// Hosted reports the errors of unreadable answers without their text; see scripted.py.
	Hosted bool `json:"hosted,omitempty"`
}

type traceRows struct {
	hosted bool
	mu     sync.Mutex
	rows   []any
}

func (r *traceRows) RecordModelCall(_ context.Context, c llm.ModelCallRecord) {
	var class any
	if c.Err != nil {
		class = errorClass(c.Err)
		if r.hosted && malformed(c.Err) {
			class = "malformed"
		}
	}
	in, _ := pyjson.Dumps(c.StructuredInput, pyjson.Options{})
	var out any
	if m, ok := c.ResponseContent.(*pyjson.OrderedMap); ok {
		scores, _ := m.Get("scores")
		bits := []any{}
		for _, s := range scores.([]any) {
			bits = append(bits, oracletest.Bits(s.(float64)))
		}
		out = map[string]any{"scores": bits}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows = append(r.rows, map[string]any{"provider": c.Provider, "model": c.Model, "scope": c.Scope,
		"input": json.RawMessage(in), "output": out, "input_count": c.InputCount, "error": class})
}

func (r *hostedModel) setTransport(t http.RoundTripper) { r.client.SetTransport(t) }

func malformed(err error) bool { return errors.As(err, new(*remote.AnswerError)) }

func errorClass(err error) string {
	if c, ok := err.(llm.PyClasser); ok {
		return c.PyClass()
	}
	return "RuntimeError"
}

// run plays args on the Go chain and returns what recall.rerank_remote returns.
func (a remoteArgs) run(t testing.TB) any {
	var mu sync.Mutex
	requests := []any{}
	tokens := []any{}
	hang := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tok := hosted.Token(w, r); tok != nil {
			mu.Lock()
			defer mu.Unlock()
			tokens = append(tokens, tok)
			return
		}
		body, _ := io.ReadAll(r.Body)
		headers := map[string]string{}
		for _, h := range []string{"authorization", "content-type", "user-agent", "x-hindsight-bank-id"} {
			if v := r.Header.Get(h); v != "" {
				headers[h] = v
			}
		}
		got := map[string]any{"method": r.Method, "path": r.URL.Path, "headers": headers, "body": string(body)}
		hosted.Origin(r, got)
		mu.Lock()
		reply := a.Replies[min(len(requests), len(a.Replies)-1)]
		requests = append(requests, got)
		mu.Unlock()
		switch {
		case reply.Hang:
			<-hang
		case reply.Close:
			c, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = c.Close()
			}
		default:
			w.Header().Set("Content-Type", "application/json")
			for k, v := range reply.Headers {
				w.Header().Set(k, v)
			}
			if reply.Status != 0 {
				w.WriteHeader(reply.Status)
			}
			_, _ = io.WriteString(w, reply.Body)
		}
	}))
	defer srv.Close()
	defer close(hang)

	environ := hosted.Env(t, a.Env, srv.URL)
	for _, kv := range environ {
		if v, ok := strings.CutPrefix(kv, "GOOGLE_APPLICATION_CREDENTIALS="); ok {
			t.(*testing.T).Setenv("GOOGLE_APPLICATION_CREDENTIALS", v)
			hosted.RedirectSignIn(t, srv)
		}
	}
	cfg, err := config.Parse(environ)
	if err != nil {
		t.Fatal(err)
	}
	ce, err := FromConfig(&cfg.Static, true)
	if err != nil {
		return map[string]any{"create_error": []string{"ValueError", err.Error()}}
	}
	now := time.Unix(0, 0)
	clk := func() time.Time { return now }
	sleeps := []float64{}
	traces := &traceRows{rows: []any{}, hosted: a.Hosted}
	pyError := func(err error) []string {
		if a.Hosted && malformed(err) {
			return []string{"malformed", ""}
		}
		return []string{errorClass(err), strings.ReplaceAll(err.Error(), srv.URL, "{url}")}
	}
	ce.SetRecorder(traces)
	record := func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d.Round(time.Microsecond).Seconds())
		return nil
	}
	for _, m := range ce.members() {
		if m.retry != nil {
			m.retry.Now, m.retry.Jitter, m.retry.Sleep = clk, func() float64 { return 1 }, record
		}
		if h, ok := m.Model.(interface{ setTransport(http.RoundTripper) }); ok && a.Hosted {
			h.setTransport(hosted.Redirect{URL: srv.URL})
		}
		if t, ok := m.Model.(*TEI); ok {
			t.client.Sleep = record
			t.client.Uniform = func(lo, hi float64) float64 { return lo + (hi-lo)*0.5 }
		}
	}
	if f, ok := ce.Model.(*Failover); ok {
		f.now = clk
	}
	ctx := context.Background()
	calls := []any{}
	initErr := ce.Initialize(ctx)
	if initErr != nil {
		a.Calls = nil
	}
	if a.BankID != nil {
		ctx = llm.WithTraceContext(ctx, llm.NewTraceContext(a.BankID, nil, nil))
	}
	for _, c := range a.Calls {
		now = now.Add(time.Duration(c.Advance * float64(time.Second)))
		var served string
		scores, err := ce.Model.Predict(context.WithValue(ctx, servedKey{}, &served), c.Pairs)
		res := map[string]any{"provider": ce.Model.ProviderName(), "served": nil}
		if served != "" {
			res["served"] = served
		}
		if err != nil {
			res["error"] = pyError(err)
		} else {
			bits := make([]any, len(scores))
			for i, s := range scores {
				bits[i] = oracletest.Bits(s)
			}
			res["scores"] = bits
		}
		calls = append(calls, res)
	}
	mu.Lock()
	defer mu.Unlock()
	out := map[string]any{"primary": ce.ProviderName(), "calls": calls, "requests": requests, "sleeps": sleeps, "traces": traces.rows}
	if len(tokens) > 0 {
		out["tokens"] = tokens
	}
	if initErr != nil {
		out["init_error"] = pyError(initErr)
	}
	return out
}

func siliconflowEnv(extra ...string) map[string]string {
	env := map[string]string{"HINDSIGHT_API_RERANKER_PROVIDER": "siliconflow", "HINDSIGHT_API_RERANKER_SILICONFLOW_API_KEY": "stub-key",
		"HINDSIGHT_API_RERANKER_SILICONFLOW_BASE_URL": "{url}/", "HINDSIGHT_API_RERANKER_SILICONFLOW_MODEL": "stub-rerank"}
	for i := 0; i < len(extra); i += 2 {
		env["HINDSIGHT_API_RERANKER_"+extra[i]] = extra[i+1]
	}
	return env
}

func pairs(query string, docs ...string) [][2]string {
	out := make([][2]string, len(docs))
	for i, d := range docs {
		out[i] = [2]string{query, d}
	}
	return out
}

const twoScores = `{"results": [{"index": 1, "relevance_score": 0.25}, {"index": 0, "relevance_score": 1}]}`

func teiEnv(extra ...string) map[string]string {
	env := map[string]string{"HINDSIGHT_API_RERANKER_PROVIDER": "tei", "HINDSIGHT_API_RERANKER_TEI_URL": "{url}"}
	for i := 0; i < len(extra); i += 2 {
		env["HINDSIGHT_API_RERANKER_"+extra[i]] = extra[i+1]
	}
	return env
}

// teiArgs are the TEI cases: /info answers first, then the scripted /rerank answers.
func teiArgs(two []remoteCall) map[string]remoteArgs {
	info := remoteReply{Body: `{"model_id": "hindsight-ai/hs-rerank-1", "model_type": {"reranker": {}}}`}
	scores := remoteReply{Body: `[{"index": 1, "score": 0.25}, {"index": 0, "score": 0.9990234375}]`}
	with := func(rs ...remoteReply) []remoteReply { return append([]remoteReply{info}, rs...) }
	body := func(b string) []remoteReply { return with(remoteReply{Body: b}) }
	bank := "family"
	return map[string]remoteArgs{
		"tei":                {Env: teiEnv(), Replies: with(scores), Calls: two},
		"tei_trailing_url":   {Env: teiEnv("TEI_URL", "{url}/"), Replies: with(scores), Calls: two},
		"tei_bank":           {Env: teiEnv("SEND_BANK_AS_HEADER", "true"), Replies: with(scores), Calls: two, BankID: &bank},
		"tei_truncate":       {Env: teiEnv("MAX_TOKENS_PER_CANDIDATE", "3"), Replies: with(scores), Calls: two},
		"tei_no_pairs":       {Env: teiEnv(), Replies: with(scores), Calls: []remoteCall{{Pairs: [][2]string{}}}},
		"tei_batch_zero":     {Env: teiEnv("TEI_BATCH_SIZE", "0"), Replies: with(scores), Calls: two},
		"tei_batch_negative": {Env: teiEnv("TEI_BATCH_SIZE", "-1"), Replies: with(scores), Calls: two},
		"tei_batches": {Env: teiEnv("TEI_BATCH_SIZE", "2", "TEI_MAX_CONCURRENT", "1"), Replies: body(`[{"index": 0, "score": 0.5}, {"index": -1, "score": 0.125}]`),
			Calls: []remoteCall{{Pairs: append(append(pairs("a", "1", "2", "3"), pairs("b", "4")...), pairs("a", "5", "6")...)}}},
		"tei_retry_after": {Env: teiEnv(), Replies: with(remoteReply{Status: 429, Body: `{"error": "Model is overloaded"}`, Headers: map[string]string{"Retry-After": "2"}},
			remoteReply{Status: 503, Body: "busy"}, remoteReply{Status: 429, Body: "x", Headers: map[string]string{"Retry-After": "1000"}}, scores), Calls: two},
		"tei_retries_exhausted":  {Env: teiEnv(), Replies: with(remoteReply{Status: 500, Body: strings.Repeat("ü", 600)}), Calls: two},
		"tei_short_timeout_cap":  {Env: teiEnv("TEI_HTTP_TIMEOUT", "0.8"), Replies: with(remoteReply{Status: 502, Body: "x"}), Calls: two},
		"tei_permanent":          {Env: teiEnv(), Replies: with(remoteReply{Status: 413, Body: `{"error": "batch too large"}`}), Calls: two},
		"tei_408_not_retried":    {Env: teiEnv(), Replies: with(remoteReply{Status: 408, Body: "slow"}), Calls: two},
		"tei_disconnected":       {Env: teiEnv(), Replies: with(remoteReply{Close: true}), Calls: two},
		"tei_read_timeout":       {Env: teiEnv("TEI_HTTP_TIMEOUT", "0.2"), Replies: with(remoteReply{Hang: true}), Calls: two},
		"tei_blank_body":         {Env: teiEnv(), Replies: body(" "), Calls: two},
		"tei_bad_json":           {Env: teiEnv(), Replies: body(`[{"index": 0,`), Calls: two},
		"tei_object_body":        {Env: teiEnv(), Replies: body(`{"error": "x"}`), Calls: two},
		"tei_string_body":        {Env: teiEnv(), Replies: body(`"ab"`), Calls: two},
		"tei_number_body":        {Env: teiEnv(), Replies: body(`3`), Calls: two},
		"tei_list_item":          {Env: teiEnv(), Replies: body(`[[0, 1]]`), Calls: two},
		"tei_no_score":           {Env: teiEnv(), Replies: body(`[{"index": 0}]`), Calls: two},
		"tei_no_index":           {Env: teiEnv(), Replies: body(`[{"score": 1}]`), Calls: two},
		"tei_index_too_big":      {Env: teiEnv(), Replies: body(`[{"index": 2, "score": 1}]`), Calls: two},
		"tei_index_from_end":     {Env: teiEnv(), Replies: body(`[{"index": -2, "score": -3.5}, {"index": -1, "score": 7}]`), Calls: two},
		"tei_partial":            {Env: teiEnv(), Replies: body(`[{"index": 1, "score": 0.5}]`), Calls: two},
		"tei_init_down":          {Env: teiEnv(), Replies: []remoteReply{{Status: 500, Body: "down"}}, Calls: two},
		"tei_init_404":           {Env: teiEnv(), Replies: []remoteReply{{Status: 404, Body: ""}}, Calls: two},
		"tei_init_not_object":    {Env: teiEnv(), Replies: []remoteReply{{Body: "[]"}}, Calls: two},
		"tei_init_no_model_id":   {Env: teiEnv(), Replies: []remoteReply{{Body: "{}"}, scores}, Calls: two},
		"tei_init_disconnected":  {Env: teiEnv(), Replies: []remoteReply{{Close: true}}, Calls: two},
		"tei_missing_url":        {Env: map[string]string{"HINDSIGHT_API_RERANKER_PROVIDER": "TEI"}, Replies: with(scores), Calls: two},
		"tei_missing_url_member": {Env: siliconflowEnv("1_PROVIDER", "tei"), Replies: with(scores), Calls: two},
		"tei_failover_rrf":       {Env: teiEnv("1_PROVIDER", "rrf"), Replies: with(remoteReply{Status: 500, Body: "down"}), Calls: two},
		"tei_failover_init_down": {Env: teiEnv("1_PROVIDER", "rrf"), Replies: []remoteReply{{Status: 503, Body: "loading"}, {Status: 400, Body: "no"}, info, scores},
			Calls: []remoteCall{two[0], {Pairs: two[0].Pairs, Advance: 31}, {Pairs: two[0].Pairs, Advance: 31}}},
		"tei_member": {Env: siliconflowEnv("1_PROVIDER", "tei", "1_TEI_URL", "{url}/tei", "MAX_RETRIES", "0"),
			Replies: []remoteReply{info, {Status: 500, Body: "one"}, scores}, Calls: two},
	}
}

func goldenArgs() map[string]remoteArgs {
	two := []remoteCall{{Pairs: pairs("Where does Alice live?", "[Date: May 08, 2023 (2023-05-08)] chat: Berlin", "Привет 🧠 \"x\"\n")}}
	ok := []remoteReply{{Body: twoScores}}
	status := func(codes ...int) []remoteReply {
		out := []remoteReply{}
		for _, c := range codes {
			out = append(out, remoteReply{Status: c, Body: `{"message": "busy"}`})
		}
		return append(out, ok...)
	}
	body := func(s string) []remoteReply { return []remoteReply{{Body: s}} }
	rrf := siliconflowEnv("1_PROVIDER", "rrf", "MAX_RETRIES", "0")
	bank := "family"
	cases := teiArgs(two)
	maps.Copy(cases, hostedGoldenArgs())
	maps.Copy(cases, map[string]remoteArgs{
		"siliconflow":          {Env: siliconflowEnv(), Replies: ok, Calls: two},
		"siliconflow_bank":     {Env: siliconflowEnv("SEND_BANK_AS_HEADER", "true"), Replies: ok, Calls: two, BankID: &bank},
		"siliconflow_truncate": {Env: siliconflowEnv("MAX_TOKENS_PER_CANDIDATE", "3"), Replies: ok, Calls: two},
		"cohere_base_url": {Env: map[string]string{"HINDSIGHT_API_RERANKER_PROVIDER": "Cohere", "HINDSIGHT_API_COHERE_API_KEY": "c",
			"HINDSIGHT_API_RERANKER_COHERE_BASE_URL": "{url}/models/rerank"}, Replies: ok, Calls: two},
		"openrouter": {Env: map[string]string{"HINDSIGHT_API_RERANKER_PROVIDER": "openrouter", "HINDSIGHT_API_LLM_API_KEY": "o",
			"HINDSIGHT_API_RERANKER_OPENROUTER_BASE_URL": "{url}/api/v1/rerank"}, Replies: ok, Calls: two},
		"openrouter_extra_body": {Env: map[string]string{"HINDSIGHT_API_RERANKER_PROVIDER": "openrouter", "HINDSIGHT_API_LLM_API_KEY": "o",
			"HINDSIGHT_API_RERANKER_OPENROUTER_BASE_URL":   "{url}/api/v1/rerank",
			"HINDSIGHT_API_RERANKER_OPENROUTER_EXTRA_BODY": `{"provider": {"zdr": true, "data_collection": "deny"}, "model": "m2"}`},
			Replies: ok, Calls: two},
		"openrouter_extra_body_member": {Env: siliconflowEnv("MAX_RETRIES", "0", "1_PROVIDER", "openrouter", "1_OPENROUTER_API_KEY", "o",
			"1_OPENROUTER_BASE_URL", "{url}/api/v1/rerank", "1_OPENROUTER_EXTRA_BODY", `{"provider": {"order": ["a"]}}`,
			"OPENROUTER_EXTRA_BODY", "{}"), Replies: status(503), Calls: two},
		"zeroentropy": {Env: map[string]string{"HINDSIGHT_API_RERANKER_PROVIDER": "zeroentropy", "HINDSIGHT_API_RERANKER_ZEROENTROPY_API_KEY": "z",
			"HINDSIGHT_API_RERANKER_ZEROENTROPY_BASE_URL": "{url}/"}, Replies: ok, Calls: two},
		"no_pairs":          {Env: siliconflowEnv(), Replies: ok, Calls: []remoteCall{{Pairs: [][2]string{}}}},
		"two_queries":       {Env: siliconflowEnv(), Replies: ok, Calls: []remoteCall{{Pairs: append(append(pairs("a", "1"), pairs("b", "2", "3")...), pairs("a", "4")...)}}},
		"retry_then_ok":     {Env: siliconflowEnv(), Replies: status(503, 429), Calls: two},
		"retries_exhausted": {Env: siliconflowEnv(), Replies: []remoteReply{{Status: 500, Body: strings.Repeat("ü", 600)}}, Calls: two},
		"retry_budget":      {Env: siliconflowEnv("RETRY_BUDGET", "1.2", "MAX_RETRIES", "9"), Replies: []remoteReply{{Status: 408, Body: ""}}, Calls: two},
		"max_backoff":       {Env: siliconflowEnv("MAX_BACKOFF", "0.75", "INITIAL_BACKOFF", "0.3"), Replies: []remoteReply{{Status: 425, Body: "x"}}, Calls: two},
		"permanent_status":  {Env: siliconflowEnv(), Replies: status(401), Calls: two},
		"disconnected":      {Env: siliconflowEnv("MAX_RETRIES", "1"), Replies: []remoteReply{{Close: true}}, Calls: two},
		"read_timeout":      {Env: siliconflowEnv("SILICONFLOW_TIMEOUT", "0.3", "MAX_RETRIES", "0"), Replies: []remoteReply{{Hang: true}}, Calls: two},
		"empty_body":        {Env: siliconflowEnv(), Replies: body(" "), Calls: two},
		"list_body":         {Env: siliconflowEnv(), Replies: body("[]"), Calls: two},
		"bad_json":          {Env: siliconflowEnv(), Replies: body(`{"results": [`), Calls: two},
		"no_results":        {Env: siliconflowEnv(), Replies: body(`{"id": 1}`), Calls: two},
		"null_results":      {Env: siliconflowEnv(), Replies: body(`{"results": null}`), Calls: two},
		"scalar_item":       {Env: siliconflowEnv(), Replies: body(`{"results": [3]}`), Calls: two},
		"no_index":          {Env: siliconflowEnv(), Replies: body(`{"results": [{"relevance_score": 1}]}`), Calls: two},
		"no_score":          {Env: siliconflowEnv(), Replies: body(`{"results": [{"index": 1}]}`), Calls: two},
		"text_index":        {Env: siliconflowEnv(), Replies: body(`{"results": [{"index": "1", "relevance_score": 1}]}`), Calls: two},
		"index_too_big":     {Env: siliconflowEnv(), Replies: body(`{"results": [{"index": 2, "relevance_score": 1}]}`), Calls: two},
		"index_from_end":    {Env: siliconflowEnv(), Replies: body(`{"results": [{"index": -1, "relevance_score": -2.5}, {"index": -2, "relevance_score": Infinity}]}`), Calls: two},
		"failover_rrf":      {Env: rrf, Replies: []remoteReply{{Status: 500, Body: "down"}}, Calls: two},
		"failover_cooldown": {Env: rrf, Replies: []remoteReply{{Status: 500, Body: "down"}, {Body: twoScores}}, Calls: []remoteCall{two[0], {Pairs: two[0].Pairs, Advance: 29}, {Pairs: two[0].Pairs, Advance: 2}}},
		"failover_all_down": {Env: siliconflowEnv("1_PROVIDER", "cohere", "1_COHERE_API_KEY", "c1", "1_COHERE_BASE_URL", "{url}/second", "MAX_RETRIES", "0"),
			Replies: []remoteReply{{Status: 500, Body: "one"}, {Status: 400, Body: "two"}, {Status: 400, Body: "three"}}, Calls: []remoteCall{two[0], two[0]}},
		"failover_member_truncates": {Env: siliconflowEnv("1_PROVIDER", "siliconflow", "1_SILICONFLOW_API_KEY", "s1", "1_SILICONFLOW_BASE_URL", "{url}/b",
			"1_MAX_TOKENS_PER_CANDIDATE", "2"), Replies: status(422), Calls: two},
		"missing_key":            {Env: map[string]string{"HINDSIGHT_API_RERANKER_PROVIDER": "siliconflow"}, Replies: ok, Calls: two},
		"missing_key_member":     {Env: siliconflowEnv("1_PROVIDER", "cohere"), Replies: ok, Calls: two},
		"missing_key_openrouter": {Env: map[string]string{"HINDSIGHT_API_RERANKER_PROVIDER": "openrouter"}, Replies: ok, Calls: two},
		"missing_key_openrouter_member": {Env: map[string]string{"HINDSIGHT_API_RERANKER_PROVIDER": "rrf", "HINDSIGHT_API_RERANKER_1_PROVIDER": "openrouter"},
			Replies: ok, Calls: two},
		"missing_key_zeroentropy": {Env: map[string]string{"HINDSIGHT_API_RERANKER_PROVIDER": "zeroentropy"}, Replies: ok, Calls: two},
		"unknown_provider":        {Env: map[string]string{"HINDSIGHT_API_RERANKER_PROVIDER": "Nope"}, Replies: ok, Calls: two},
	})
	return cases
}

func normalize(t testing.TB, v any) any {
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

// TestGoldenRemote: requests (body bytes, headers, path), scores, errors, backoff, failover and
// trace rows equal the answers recorded from 1.3.0.
func TestGoldenRemote(t *testing.T) {
	cases := goldenArgs()
	if *updateGoldens {
		oracletest.Cases(t)
		pool := oracletest.Pool(t, oracle.Options{})
		want := map[string]json.RawMessage{}
		for name, a := range cases {
			var raw json.RawMessage
			if err := pool.CallInto(context.Background(), "recall.rerank_remote", a, &raw); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			want[name] = raw
		}
		b, err := json.MarshalIndent(want, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenPath, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(goldenPath)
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
			if got := normalize(t, a.run(t)); !reflect.DeepEqual(got, want[name]) {
				g, _ := json.MarshalIndent(got, "", " ")
				w, _ := json.MarshalIndent(want[name], "", " ")
				t.Errorf("go\n%s\npython\n%s", g, w)
			}
		})
	}
}

func genRemote(r *rand.Rand) remoteArgs {
	providers := []string{"siliconflow", "cohere", "zeroentropy", "openrouter", "rrf", "tei"}
	env := map[string]string{"HINDSIGHT_API_RERANKER_MAX_RETRIES": strconv.Itoa(r.IntN(4))}
	teiUsed := false
	if r.IntN(3) == 0 {
		env["HINDSIGHT_API_RERANKER_RETRY_BUDGET"] = []string{"0", "0.4", "2", "3.3"}[r.IntN(4)]
	}
	for i := range 1 + r.IntN(3) {
		base := "HINDSIGHT_API_RERANKER_"
		if i > 0 {
			base += strconv.Itoa(i) + "_"
		}
		p := providers[r.IntN(len(providers))]
		// One tei member at most: members initialize concurrently, so two /info requests would race.
		for p == "tei" && teiUsed {
			p = providers[r.IntN(len(providers))]
		}
		env[base+"PROVIDER"] = p
		switch {
		case p == "tei":
			teiUsed = true
			env[base+"TEI_URL"] = "{url}/m" + strconv.Itoa(i) + []string{"", "/"}[r.IntN(2)]
			if r.IntN(3) == 0 {
				env[base+"TEI_HTTP_TIMEOUT"] = []string{"0.5", "2", "30"}[r.IntN(3)]
			}
		case p != "rrf":
			up := strings.ToUpper(p)
			env[base+up+"_API_KEY"] = "k" + strconv.Itoa(i)
			env[base+up+"_BASE_URL"] = "{url}/m" + strconv.Itoa(i) + []string{"", "/"}[r.IntN(2)]
		}
		if r.IntN(4) == 0 {
			env[base+"MAX_TOKENS_PER_CANDIDATE"] = strconv.Itoa(r.IntN(6))
		}
	}
	a := remoteArgs{Env: env}
	docs := 0
	for range 1 + r.IntN(4) {
		n := 1 + r.IntN(5)
		docs = max(docs, n)
		ds := make([]string, n)
		for i := range ds {
			ds[i] = genText(r)
		}
		a.Calls = append(a.Calls, remoteCall{Pairs: pairs(genText(r), ds...), Advance: []float64{0, 10, 29.5, 31}[r.IntN(4)]})
	}
	for range 1 + r.IntN(8) {
		switch r.IntN(9) {
		case 7:
			a.Replies = append(a.Replies, remoteReply{Body: []string{`{"model_id": "m"}`, "{}", "[]", `"x"`}[r.IntN(4)]})
		case 8:
			items := []string{}
			for i := range r.IntN(docs + 2) {
				items = append(items, `{"index": `+strconv.Itoa(i-r.IntN(2))+`, "score": `+strconv.FormatFloat(genScore(r, true), 'g', -1, 64)+`}`)
			}
			body := strings.NewReplacer("+Inf", "Infinity", "-Inf", "-Infinity").Replace(`[` + strings.Join(items, ", ") + `]`)
			reply := remoteReply{Body: body}
			if r.IntN(4) == 0 {
				reply.Status = []int{429, 500, 503}[r.IntN(3)]
				reply.Headers = map[string]string{"Retry-After": []string{"0", "1", "2.5", "9", "x"}[r.IntN(5)]}
			}
			a.Replies = append(a.Replies, reply)
		case 0, 1:
			code := []int{400, 401, 404, 408, 409, 413, 422, 425, 429, 500, 502, 503, 529}[r.IntN(13)]
			a.Replies = append(a.Replies, remoteReply{Status: code, Body: genText(r)})
		case 2:
			a.Replies = append(a.Replies, remoteReply{Body: []string{"", "null", "x", `{"results": {}}`, `{"results": [[1]]}`, `{"results": {"a": 1}}`}[r.IntN(6)]})
		default:
			items := []string{}
			for i := range r.IntN(docs + 2) {
				items = append(items, `{"index": `+strconv.Itoa(i-r.IntN(2))+`, "relevance_score": `+strconv.FormatFloat(genScore(r, true), 'g', -1, 64)+`}`)
			}
			body := strings.NewReplacer("+Inf", "Infinity", "-Inf", "-Infinity").Replace(`{"results": [` + strings.Join(items, ", ") + `]}`)
			a.Replies = append(a.Replies, remoteReply{Body: body})
		}
	}
	return a
}

// TestOracleRemote plays random chains, answers and call sequences on both sides.
func TestOracleRemote(t *testing.T) {
	n := min(oracleCases(t), 2000)
	r := oracletest.Rand(t)
	pool := oracletest.Pool(t, oracle.Options{})
	cases := make([]oracletest.Case, n)
	for i := range cases {
		a := genRemote(r)
		cases[i] = oracletest.Case{Fn: "recall.rerank_remote", Args: a, Want: func() any { return a.run(t) }}
	}
	oracletest.Run(t, pool, cases)
}
