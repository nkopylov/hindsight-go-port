//go:build integration

package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/mock"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const traceTimerSchema = "trace_timer_it"

type traceRig struct {
	t    *testing.T
	s    *Server
	pool *pool.Pool
	base string
}

// newTraceRig serves the API with MockLLM, embeddings from hsfakellm and the given trace flush interval.
func newTraceRig(t *testing.T, interval time.Duration, extraEnv ...string) *traceRig {
	t.Helper()
	ctx := context.Background()
	fake, err := fakellm.New(fakellm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	up := httptest.NewServer(fake.Handler())
	t.Cleanup(up.Close)
	env := append([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + traceTimerSchema, "HINDSIGHT_API_LLM_PROVIDER=mock",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=" + up.URL,
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=test", "HINDSIGHT_API_RERANKER_PROVIDER=rrf",
		"HINDSIGHT_API_LLM_TRACE_ENABLED=true", "HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false"}, extraEnv...)
	cfg, err := config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{traceTimerSchema}, Configured: traceTimerSchema,
		Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	p, err := pool.Open(ctx, pool.OptionsFromConfig(&cfg.Static, url, "trace-timer-it"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	emb, err := embeddings.Open(ctx, &cfg.Static, env)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Deps{Engine: engine.New(cfg, p, apikey.None{Schema: traceTimerSchema}, clock.Real{}), Config: cfg,
		Metrics: metrics.New(), Started: clock.MonoNow(), Embeddings: emb})
	if err != nil {
		t.Fatal(err)
	}
	s.llmTrace().FlushInterval = interval
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	t.Cleanup(s.Drain)
	return &traceRig{t: t, s: s, pool: p, base: srv.URL + "/v1/default/banks/"}
}

func (r *traceRig) do(method, path string, body any) int {
	r.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, r.base+path, bytes.NewReader(b))
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if errors.Is(err, context.DeadlineExceeded) {
		r.t.Fatalf("%s %s: no answer in 30s, the request waits for the trace flush timer", method, path)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, _ := io.ReadAll(resp.Body)
	r.t.Logf("%s %s: %d %.200s", method, path, resp.StatusCode, got)
	return resp.StatusCode
}

func (r *traceRig) count(query string, args ...any) int {
	r.t.Helper()
	ctx := context.Background()
	c, err := r.pool.Acquire(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	defer c.Release()
	var n int
	if err := c.QueryRow(ctx, "SELECT count(*) FROM "+traceTimerSchema+"."+query, args...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *traceRig) llm() *mock.LLM {
	r.t.Helper()
	impl, ok := r.s.retain.rt.LLM.Impl.(*mock.LLM)
	if !ok {
		r.t.Fatalf("retain LLM is %T", r.s.retain.rt.LLM.Impl)
	}
	return impl
}

func oneItem(doc string) any {
	return map[string]any{"items": []any{map[string]any{"content": "Alice works at Acme in Berlin.", "document_id": doc}}}
}

// With an hour-long flush timer a request that waits for it never answers; the rows and their memory ids
// still arrive at shutdown.
func TestRequestsDoNotWaitForTheTraceTimer(t *testing.T) {
	r := newTraceRig(t, time.Hour)
	if c := r.do("POST", "kept/memories", oneItem("d1")); c != 200 {
		t.Fatalf("retain: %d", c)
	}
	if c := r.do("POST", "kept/reflect", map[string]any{"query": "Where does Alice work?"}); c != 200 {
		t.Fatalf("reflect: %d", c)
	}
	if c := r.do("POST", "dry/memories/dry-run-extract", map[string]any{"content": "Alice works at Acme."}); c != 200 {
		t.Fatalf("dry-run-extract: %d", c)
	}
	r.llm().SetMockException(errors.New("boom"))
	if c := r.do("POST", "failed/memories", oneItem("d2")); c != 500 {
		t.Fatalf("failing retain: %d", c)
	}

	r.s.Drain()
	units := r.count("memory_units WHERE bank_id = 'kept'")
	rows := r.count("llm_requests WHERE bank_id = 'kept' AND operation = 'retain'")
	patched := r.count("llm_requests WHERE bank_id = 'kept' AND operation = 'retain' AND jsonb_array_length(metadata->'memory_ids') = $1", units)
	if units == 0 || rows == 0 || patched != rows {
		t.Errorf("%d of %d retain rows carry the %d memory ids", patched, rows, units)
	}
	for bank, op := range map[string]string{"kept": "reflect", "dry": "retain", "failed": "retain"} {
		if r.count("llm_requests WHERE bank_id = $1 AND operation = $2", bank, op) == 0 {
			t.Errorf("no %s row of bank %s after shutdown", op, bank)
		}
	}
}

// A retain without facts has no memory-id patch that would write its rows early: they are still buffered
// when the delete comes.
func TestDocumentDeleteTakesTheBufferedTraceRows(t *testing.T) {
	r := newTraceRig(t, 500*time.Millisecond, "HINDSIGHT_API_LLM_TRACE_DELETE_WITH_DOCUMENT=true")
	noFacts := pyjson.NewOrderedMap()
	noFacts.Set("facts", []any{})
	r.llm().SetMockResponse(noFacts)
	if c := r.do("POST", "b/memories", oneItem("d1")); c != 200 {
		t.Fatalf("retain: %d", c)
	}
	if c := r.do("DELETE", "b/documents/d1", nil); c != 200 {
		t.Fatalf("delete: %d", c)
	}
	r.s.Drain()
	if n := r.count("llm_requests WHERE bank_id = 'b' AND metadata->>'document_id' = 'd1'"); n != 0 {
		t.Errorf("%d trace rows outlive their document", n)
	}
}

// test_dry_run_ignores_deprecated_agent_name (upstream c494ba4d2).
func TestDryRunIgnoresDeprecatedAgentName(t *testing.T) {
	r := newTraceRig(t, time.Hour)
	if c := r.do("POST", "dry-agent/memories/dry-run-extract",
		map[string]any{"content": "I fixed the deploy script today.", "agent_name": "Hermes Agent"}); c != 200 {
		t.Fatalf("dry-run-extract: %d", c)
	}
	calls := r.llm().MockCalls()
	if len(calls) == 0 {
		t.Fatal("no extraction prompt was built")
	}
	for _, c := range calls {
		for _, m := range c.Messages {
			if strings.Contains(m.Content, "Narrator:") {
				t.Fatalf("dry run primed a narrator: %s", m.Content)
			}
		}
	}
}
