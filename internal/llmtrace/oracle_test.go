//go:build oracle

package llmtrace

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Go writes to the first two schemas, the Python statements are replayed into the other two.
var (
	goSchemas = []string{"llmtrace_a", "LlmTrace_B"}
	pySchemas = []string{"llmtrace_py_a", "llmtrace_py_b"}
)

const tableDDL = `(
    id uuid DEFAULT gen_random_uuid() NOT NULL PRIMARY KEY,
    bank_id text, operation text, scope text, trace_id text, span_id text, parent_span_id text,
    provider text, model text, status text NOT NULL,
    started_at timestamp with time zone DEFAULT now() NOT NULL, ended_at timestamp with time zone,
    duration_ms integer, input_tokens integer, output_tokens integer, cached_tokens integer, total_tokens integer,
    input jsonb, output jsonb, error text, llm_info jsonb DEFAULT '{}'::jsonb, metadata jsonb DEFAULT '{}'::jsonb,
    thoughts_tokens integer)`

type statement struct {
	Kind  string  `json:"kind"`
	Query string  `json:"query"`
	Rows  [][]any `json:"rows,omitempty"`
	Args  []any   `json:"args,omitempty"`
}

type capture struct {
	mu    sync.Mutex
	stmts []statement
}

func (c *capture) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.Contains(d.SQL, "llm_requests") && strings.Contains(d.SQL, "UPDATE") {
		c.mu.Lock()
		c.stmts = append(c.stmts, statement{Kind: "execute", Query: d.SQL, Args: d.Args})
		c.mu.Unlock()
	}
	return ctx
}

func (c *capture) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *capture) TraceBatchStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceBatchStartData) context.Context {
	s := statement{Kind: "executemany", Query: d.Batch.QueuedQueries[0].SQL}
	for _, q := range d.Batch.QueuedQueries {
		s.Rows = append(s.Rows, q.Arguments)
	}
	c.mu.Lock()
	c.stmts = append(c.stmts, s)
	c.mu.Unlock()
	return ctx
}

func (c *capture) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (c *capture) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func (c *capture) take() []statement {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.stmts
	c.stmts = nil
	return out
}

func plain(v any) any {
	switch x := v.(type) {
	case uuid.UUID:
		return x.String()
	case *string:
		if x == nil {
			return nil
		}
		return *x
	case *int64:
		if x == nil {
			return nil
		}
		return *x
	case time.Time:
		return pyfmt.Isoformat(x.UTC())
	}
	return v
}

func normalize(t *testing.T, v any) any {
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

type namedErr struct{ class, msg string }

func (e *namedErr) Error() string   { return e.msg }
func (e *namedErr) PyClass() string { return e.class }

type format string

func (f format) FormatName() string { return string(f) }

// fixedDuration stands in for the measured time of a call.
type fixedDuration struct {
	r *Recorder
	d time.Duration
}

func (f *fixedDuration) RecordLLMCall(ctx context.Context, c llm.CallRecord) {
	c.Duration = f.d
	f.r.RecordLLMCall(ctx, c)
}

func (f *fixedDuration) RecordModelCall(ctx context.Context, c llm.ModelCallRecord) {
	c.Duration = f.d
	f.r.RecordModelCall(ctx, c)
}

type fakeImpl struct {
	rec  llm.Recorder
	goal stepGo
}

func (f *fakeImpl) Call(ctx context.Context, p llm.CallParams) (llm.Result, error) {
	g := f.goal
	if g.err != nil {
		llm.SetResponseUsage(ctx, g.usage)
		return llm.Result{}, g.err
	}
	f.rec.RecordLLMCall(ctx, llm.CallRecord{
		Provider: g.provider, Model: g.model, Scope: p.Scope, Messages: p.Messages, ResponseContent: g.response,
		Usage: g.usage, FinishReason: g.finish, ToolCalls: g.tools,
	})
	return llm.Result{Content: g.response, Usage: g.usage}, nil
}
func (f *fakeImpl) VerifyConnection(context.Context) error { return nil }
func (f *fakeImpl) SupportsAttemptScopedConcurrency() bool { return false }
func (f *fakeImpl) Cleanup() error                         { return nil }

type stepGo struct {
	provider, model, finish string
	response                any
	usage                   llm.TokenUsage
	tools                   []llm.ToolCall
	err                     error
}

type traceSpec struct {
	args map[string]any
}

var (
	contents  = []string{"hi", "Привет, мир", "naïve café 🧠", "", "tab\tnew\nline", `quote " back \ slash`, "東京"}
	scopes    = []string{"memory", "retain_extract_facts", "verification", "embedding_document", "embedding_query", "rerank", "decision_recall", "retain"}
	jsonTexts = []string{`{"facts": [{"what": "ü", "n": 1.5}], "x": null}`, `[1, 2, 3]`, `"plain"`, `null`, `{"b": 1, "a": [true, false]}`,
		`{"big": 123456789012345678901234567890, "f": 1e-07, "nan": NaN}`, `{}`, `[]`, `{"z": "` + strings.Repeat("y", 80) + `"}`}
)

func pick[T any](r *rand.Rand, l []T) T { return l[r.IntN(len(l))] }

func optStrPtr(r *rand.Rand, vals ...string) *string {
	if r.IntN(3) == 0 {
		return nil
	}
	v := pick(r, vals)
	return &v
}

func strOrNil(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func loads(t *testing.T, s *string) any {
	if s == nil {
		return nil
	}
	v, err := pyjson.LoadsString(*s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func jsonOpt(r *rand.Rand, nilWeight int) *string {
	if r.IntN(nilWeight+1) == 0 {
		return nil
	}
	s := pick(r, jsonTexts)
	return &s
}

type scenario struct {
	args  map[string]any
	steps []func(t *testing.T, env *goEnv)
}

type goEnv struct {
	r      *Recorder
	clk    *clock.Fixed
	traces map[string]*llm.TraceContext
}

func genTraces(r *rand.Rand, n int) []*traceSpec {
	out := make([]*traceSpec, n)
	for i := range out {
		bank := optStrPtr(r, "bank-1", "", "банк")
		op := optStrPtr(r, "retain", "consolidation")
		var meta *string
		if r.IntN(2) == 0 {
			s := pick(r, []string{`{"k": "v", "document_id": "d0"}`, `{}`, `{"n": 1}`})
			meta = &s
		}
		span := optStrPtr(r, fmt.Sprintf("op-span-%d", i))
		created := []any{}
		for range r.IntN(3) {
			created = append(created, pick(r, []string{"m1", "m2", "m3"}))
		}
		source := []any{}
		for range r.IntN(2) {
			source = append(source, pick(r, []string{"s1", "m1"}))
		}
		traceID := fmt.Sprintf("trace-%d", i)
		args := map[string]any{"trace_id": traceID, "bank_id": strOrNil(bank), "operation": strOrNil(op),
			"metadata_json": strOrNil(meta), "operation_span_id": strOrNil(span), "created": created, "source": source}
		out[i] = &traceSpec{args: args}
	}
	return out
}

func (s *traceSpec) goContext(t *testing.T, env *goEnv) *llm.TraceContext {
	id := s.args["trace_id"].(string)
	if tc := env.traces[id]; tc != nil {
		return tc
	}
	ptr := func(k string) *string {
		if v, ok := s.args[k].(string); ok {
			return &v
		}
		return nil
	}
	meta := pyjson.NewOrderedMap()
	if m := loads(t, ptr("metadata_json")); m != nil {
		meta = m.(*pyjson.OrderedMap)
	}
	span := ""
	if p := ptr("operation_span_id"); p != nil {
		span = *p
	}
	tc := &llm.TraceContext{BankID: ptr("bank_id"), Operation: ptr("operation"), Metadata: meta, TraceID: id, OperationSpanID: span}
	ctx := llm.WithTraceContext(context.Background(), tc)
	llm.RecordCreatedMemoryIDs(ctx, toStrings(s.args["created"].([]any)))
	llm.RecordSourceMemoryIDs(ctx, toStrings(s.args["source"].([]any)))
	env.traces[id] = tc
	return tc
}

func toStrings(l []any) []string {
	out := make([]string, len(l))
	for i, v := range l {
		out[i] = v.(string)
	}
	return out
}

var t0 = time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)

func genDuration(r *rand.Rand) time.Duration {
	switch r.IntN(6) {
	case 0:
		return 0
	case 1:
		return time.Duration(r.IntN(10)*1000 + 500)
	case 2:
		return -time.Duration(r.IntN(1e9))
	case 3:
		return time.Duration(r.Int64N(100)) * time.Second
	}
	return time.Duration(r.Int64N(int64(20 * time.Second)))
}

func genScenario(t *testing.T, r *rand.Rand, nSteps int, flushes bool) scenario {
	sc := scenario{args: map[string]any{
		"enabled": r.IntN(10) != 0, "max_chars": pick(r, []int{50000, 50000, 0, 40, 200, 1}),
		"scopes":         pick(r, [][]any{{}, {}, {"memory", "embedding_*"}, {"retain*"}}),
		"exclude_scopes": pick(r, [][]any{{}, {}, {"verification"}, {"decision_*", "rerank"}}),
	}}
	traces := genTraces(r, 1+r.IntN(3))
	var steps []any
	for range nSteps {
		schemaIdx := r.IntN(2)
		step := map[string]any{"schema": goSchemas[schemaIdx]}
		var trace *traceSpec
		if r.IntN(10) < 7 {
			trace = pick(r, traces)
			step["trace"] = trace.args
		}
		kind := r.IntN(20)
		if !flushes {
			kind, schemaIdx = 4+r.IntN(16), 0
			step["schema"] = goSchemas[0]
		}
		switch {
		case kind < 2:
			step["op"] = "flush"
			sc.steps = append(sc.steps, func(t *testing.T, env *goEnv) { env.r.Flush() })
		case kind < 4:
			step["op"] = "attach"
			var created, source []any
			for range r.IntN(3) {
				created = append(created, pick(r, []string{"m1", "m4", "m5"}))
			}
			for range r.IntN(2) {
				source = append(source, pick(r, []string{"s2", "s1"}))
			}
			step["created"], step["source"] = created, source
			if created == nil {
				step["created"] = nil
			}
			if source == nil {
				step["source"] = nil
			}
			sc.steps = append(sc.steps, func(t *testing.T, env *goEnv) {
				ctx := fq.WithSchema(context.Background(), goSchemas[schemaIdx])
				var tc *llm.TraceContext
				if trace != nil {
					tc = trace.goContext(t, env)
				}
				env.r.AttachMemoryIDs(ctx, tc, toStrings(created), toStrings(source))
				env.r.memoryIDWrites.drain()
			})
		default:
			sc.steps = append(sc.steps, genCall(t, r, step, trace, schemaIdx, kind < 9))
		}
		steps = append(steps, step)
	}
	sc.args["steps"] = steps
	return sc
}

func genCall(t *testing.T, r *rand.Rand, step map[string]any, trace *traceSpec, schemaIdx int, model bool) func(*testing.T, *goEnv) {
	ended := t0.Add(time.Duration(r.Int64N(int64(time.Hour))) / 1000 * 1000)
	if r.IntN(4) == 0 {
		ended = ended.Truncate(time.Second)
	}
	dur := genDuration(r)
	step["ended_at"] = pyfmt.Isoformat(ended)
	step["duration"] = oracletest.Bits(float64(dur) / 1e9)
	curBank := optStrPtr(r, "cur-bank")
	step["current_bank_id"] = strOrNil(curBank)
	var callMeta *string
	if r.IntN(3) == 0 {
		s := pick(r, []string{`{"document_id": "doc-ü", "k": "override"}`, `{}`})
		callMeta = &s
	}
	step["call_metadata_json"] = strOrNil(callMeta)
	provider := pick(r, []string{"openai", "openrouter", "mock"})
	modelName := pick(r, []string{"gpt-x", "", "text-embedding-3-small"})
	scope := pick(r, scopes)
	step["provider"], step["model"], step["scope"] = provider, modelName, scope
	var callErr error
	if r.IntN(4) == 0 {
		cls, msg := pick(r, []string{"ProviderResponseError", "RateLimitError", "OutputTooLongError"}), pick(r, []string{"bad ü", "", "x: y"})
		step["error"] = map[string]any{"class": cls, "msg": msg}
		callErr = &namedErr{cls, msg}
	}
	response := jsonOpt(r, 3)
	if response != nil && r.IntN(4) == 0 {
		s := `{"long": "` + strings.Repeat("é", 50) + `"}`
		response = &s
	}
	env0 := func(env *goEnv) context.Context {
		env.clk.Set(ended)
		ctx := fq.WithSchema(context.Background(), goSchemas[schemaIdx])
		if trace != nil {
			ctx = llm.WithTraceContext(ctx, trace.goContext(t, env))
		}
		if callMeta != nil {
			ctx = llm.WithCallMetadata(ctx, loads(t, callMeta).(*pyjson.OrderedMap))
		}
		return llm.WithBankID(ctx, curBank)
	}
	if model {
		step["op"] = "model"
		n := r.IntN(5)
		step["input_count"] = n
		var add []any
		var addGo []int64
		for range r.IntN(3) {
			k := int64(r.IntN(3) * 7)
			add, addGo = append(add, k), append(addGo, k)
		}
		step["add_tokens"] = add
		req := jsonOpt(r, 2)
		step["request_input_json"] = strOrNil(req)
		hasOut := r.IntN(2) == 0
		step["has_output_of"] = hasOut
		step["response_json"] = strOrNil(response)
		return func(t *testing.T, env *goEnv) {
			ctx := env0(env)
			var outputOf func(any) any
			if hasOut {
				outputOf = func(v any) any { return v }
			}
			_, _ = llm.TraceModelCall(ctx, &fixedDuration{env.r, dur}, llm.ModelOwner{Provider: provider, Model: modelName}, scope, n,
				loads(t, req), func(ctx context.Context) (any, error) {
					for _, k := range addGo {
						llm.AddProviderInputTokens(ctx, k)
					}
					if callErr != nil {
						return nil, callErr
					}
					return loads(t, response), nil
				}, outputOf)
			env.r.writes.drain()
		}
	}
	step["op"] = "llm"
	var msgs []llm.Message
	var msgArgs []any
	for range r.IntN(4) {
		m := llm.Message{Role: pick(r, []string{"system", "user", "assistant"}), Content: pick(r, contents)}
		if r.IntN(5) == 0 {
			m.Content = strings.Repeat("ж", 30+r.IntN(40))
		}
		msgs = append(msgs, m)
		msgArgs = append(msgArgs, m)
	}
	if msgArgs == nil {
		msgArgs = []any{}
	}
	step["messages"] = msgArgs
	usage := llm.TokenUsage{InputTokens: int64(r.IntN(3) * 11), OutputTokens: int64(r.IntN(3) * 5),
		CachedTokens: int64(r.IntN(2) * 3), ThoughtsTokens: int64(r.IntN(2) * 2)}
	step["input_tokens"], step["output_tokens"] = usage.InputTokens, usage.OutputTokens
	step["cached_tokens"], step["thoughts_tokens"] = usage.CachedTokens, usage.ThoughtsTokens
	req := llm.Request{Scope: scope}
	reqBag := pyjson.NewOrderedMap()
	if r.IntN(2) == 0 {
		v := 16000
		req.MaxCompletionTokens = &v
		reqBag.Set("max_completion_tokens", int64(v))
	}
	if r.IntN(2) == 0 {
		v := 0.1
		req.Temperature = &v
		reqBag.Set("temperature", v)
	}
	if r.IntN(2) == 0 {
		req.ResponseFormat = format("FactExtractionResponse")
		reqBag.Set("response_schema", "FactExtractionResponse")
	}
	if reqBag.Len() > 0 {
		s, _ := pyjson.Dumps(reqBag, pyjson.Options{})
		step["request_json"] = s
	}
	goal := stepGo{provider: provider, model: modelName, usage: usage, err: callErr}
	if callErr == nil {
		goal.response = loads(t, response)
		step["response_json"] = strOrNil(response)
		goal.finish = pick(r, []string{"", "stop", "length"})
		if goal.finish != "" {
			step["finish_reason"] = goal.finish
		}
		var names []any
		for range r.IntN(3) {
			n := pick(r, []string{"recall", "done", ""})
			goal.tools = append(goal.tools, llm.ToolCall{Name: n})
			names = append(names, n)
		}
		step["tool_calls"] = names
	}
	return func(t *testing.T, env *goEnv) {
		ctx := env0(env)
		rec := &fixedDuration{env.r, dur}
		p := &llm.Provider{Name: provider, Model: modelName, Impl: &fakeImpl{rec: rec, goal: goal}, Recorder: rec}
		req.Messages = msgs
		_, _ = p.Call(ctx, req)
		env.r.writes.drain()
	}
}

func pythonQuery(q string) string {
	for _, s := range goSchemas {
		q = strings.ReplaceAll(q, fq.Quote(s)+".", s+".")
	}
	return q
}

func replayQuery(q string) string {
	for i, s := range goSchemas {
		q = strings.ReplaceAll(q, s+".", fq.Quote(pySchemas[i])+".")
	}
	return q
}

func TestOracleRecord(t *testing.T) {
	orc := oracletest.Pool(t, oracle.Options{})
	cap := &capture{}
	ctx := context.Background()
	db, err := pool.Open(ctx, pool.Options{URL: dbtest.URL(t), MinSize: 1, MaxSize: 4, Tracer: cap})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	exec := func(q string, args ...any) {
		t.Helper()
		c, err := db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		if _, err := c.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, s := range append(append([]string{}, goSchemas...), pySchemas...) {
		exec(`DROP SCHEMA IF EXISTS ` + fq.Quote(s) + ` CASCADE`)
		exec(`CREATE SCHEMA ` + fq.Quote(s))
		exec(`CREATE TABLE ` + fq.Quote(s) + `.llm_requests ` + tableDDL)
	}
	t.Cleanup(func() {
		for _, s := range append(append([]string{}, goSchemas...), pySchemas...) {
			exec(`DROP SCHEMA IF EXISTS ` + fq.Quote(s) + ` CASCADE`)
		}
	})

	n := oracletest.N()
	r := oracletest.Rand(t)
	rows, stmts, attaches, truncated, batches500 := 0, 0, 0, 0, 0
	for i := range n {
		nSteps := 1 + r.IntN(12)
		if i == 0 {
			nSteps = 1100
		}
		sc := genScenario(t, r, nSteps, i != 0)
		if i == 0 {
			sc.args["enabled"], sc.args["scopes"], sc.args["exclude_scopes"] = true, []any{}, []any{}
		}
		seq := ids.New(ids.NewSequence())
		uuids := make([]any, 2*nSteps+8)
		for k := range uuids {
			uuids[k] = seq.NewUUID().String()
		}
		sc.args["uuids"] = uuids
		var py struct {
			Log []statement `json:"log"`
		}
		if err := orc.CallInto(ctx, "llmtrace.record", sc.args, &py); err != nil {
			t.Fatalf("case %d: %v", i, err)
		}

		s := &config.StaticConfig{LLMTraceEnabled: sc.args["enabled"].(bool), LLMTraceMaxChars: sc.args["max_chars"].(int),
			LLMTraceScopes: toStrings(sc.args["scopes"].([]any)), LLMTraceExcludeScopes: toStrings(sc.args["exclude_scopes"].([]any)),
			DatabaseBackend: "postgresql"}
		env := &goEnv{clk: clock.NewFixed(t0), traces: map[string]*llm.TraceContext{}}
		env.r = NewRecorder(s, func() *pool.Pool { return db }, fq.Names{Configured: "public"}, env.clk)
		env.r.IDs = ids.New(ids.NewSequence())
		env.r.flushScheduled = true // no timer, as in llmtrace.record
		cap.take()
		for _, step := range sc.steps {
			step(t, env)
		}
		env.r.Flush()
		env.r.memoryIDWrites.drain()
		got := append([]statement{}, cap.take()...)

		for k := range got {
			got[k].Query = pythonQuery(got[k].Query)
			for j, row := range got[k].Rows {
				for c := range row {
					got[k].Rows[j][c] = plain(row[c])
				}
			}
			for c := range got[k].Args {
				got[k].Args[c] = plain(got[k].Args[c])
			}
		}
		if g, w := normalize(t, got), normalize(t, py.Log); !reflect.DeepEqual(g, w) {
			t.Fatalf("case %d (%d steps): statements differ at %s", i, nSteps, firstDiff("log", g, w))
		}
		for _, st := range py.Log {
			stmts++
			if st.Kind == "execute" {
				attaches++
			}
			if len(st.Rows) >= 500 {
				batches500++
			}
			if strings.Contains(mustJSON(st.Rows), `_truncated`) {
				truncated++
			}
			if st.Kind == "executemany" {
				rows += len(st.Rows)
				replayMany(t, db, replayQuery(st.Query), st.Rows)
			} else {
				exec(replayQuery(st.Query), st.Args...)
			}
		}
		for k, g := range goSchemas {
			if a, b := dumpTable(t, db, g), dumpTable(t, db, pySchemas[k]); a != b {
				t.Fatalf("case %d: %s rows differ from the Python golden\ngo:\n%s\npython:\n%s", i, g, a, b)
			}
			exec(`TRUNCATE ` + fq.Quote(g) + `.llm_requests`)
			exec(`TRUNCATE ` + fq.Quote(pySchemas[k]) + `.llm_requests`)
		}
	}
	t.Logf("llmtrace.record: %d scenarios, %d statements (%d memory-id patches, %d batches of 500+, %d with a truncated value), %d rows, 0 mismatches",
		n, stmts, attaches, batches500, truncated, rows)
	if attaches == 0 || batches500 == 0 || truncated == 0 {
		t.Errorf("scenarios missed a path: patches %d, full batches %d, truncations %d", attaches, batches500, truncated)
	}
}

// replayMany runs the rows as one atomic batch, as executemany does, and when that fails
// each row on its own, dropping the rows Postgres refuses.
func replayMany(t *testing.T, db *pool.Pool, query string, rows [][]any) {
	ctx := context.Background()
	c, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	b := &pgx.Batch{}
	for _, row := range rows {
		b.Queue(query, replayRow(t, row)...)
	}
	if c.Raw().SendBatch(ctx, b).Close() == nil {
		return
	}
	for _, row := range rows {
		_, _ = c.Exec(ctx, query, replayRow(t, row)...)
	}
}

func replayRow(t *testing.T, row []any) []any {
	out := append([]any(nil), row...)
	for _, k := range []int{10, 11} {
		ts, err := time.Parse(time.RFC3339Nano, out[k].(string))
		if err != nil {
			t.Fatal(err)
		}
		out[k] = ts
	}
	for k := 12; k <= 17; k++ {
		if f, ok := out[k].(float64); ok {
			out[k] = int64(f)
		}
	}
	return out
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func firstDiff(path string, g, w any) string {
	switch gv := g.(type) {
	case []any:
		wv, ok := w.([]any)
		if !ok || len(gv) != len(wv) {
			return fmt.Sprintf("%s: go %s, python %s", path, short(g), short(w))
		}
		for i := range gv {
			if !reflect.DeepEqual(gv[i], wv[i]) {
				return firstDiff(fmt.Sprintf("%s[%d]", path, i), gv[i], wv[i])
			}
		}
	case map[string]any:
		wv, ok := w.(map[string]any)
		if !ok {
			break
		}
		for k := range gv {
			if !reflect.DeepEqual(gv[k], wv[k]) {
				return firstDiff(path+"."+k, gv[k], wv[k])
			}
		}
		for k := range wv {
			if _, ok := gv[k]; !ok {
				return firstDiff(path+"."+k, nil, wv[k])
			}
		}
	}
	return fmt.Sprintf("%s: go %s, python %s", path, short(g), short(w))
}

func short(v any) string {
	b, _ := json.Marshal(v)
	if len(b) > 600 {
		b = append(b[:600], "..."...)
	}
	return string(b)
}

func dumpTable(t *testing.T, db *pool.Pool, schema string) string {
	ctx := context.Background()
	c, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	rows, err := c.Query(ctx, `SELECT row_to_json(r)::text FROM (SELECT * FROM `+fq.Quote(schema)+`.llm_requests ORDER BY id) r`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		b.WriteString(s + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestOracleSafeJSON(t *testing.T) {
	orc := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	var cases []oracletest.Case
	for range oracletest.N() {
		text := genJSON(r, 0)
		maxChars := pick(r, []int{0, 50000, 1, 10, 30, 64, -5})
		cases = append(cases, oracletest.Case{
			Fn:   "llmtrace.safe_json",
			Args: map[string]any{"json_text": text, "max_chars": maxChars},
			Want: func() any {
				v, err := pyjson.LoadsString(text)
				if err != nil {
					t.Fatal(err)
				}
				if s := SafeJSON(v, maxChars); s != nil {
					return *s
				}
				return nil
			},
		})
		scope := pick(r, scopes)
		patterns := []string{}
		for range r.IntN(4) {
			patterns = append(patterns, pick(r, []string{"memory", "embedding_*", "*", "retain", "retain*", "rerank", "decision_", ""}))
		}
		cases = append(cases, oracletest.Case{
			Fn:   "llmtrace.scope_matches",
			Args: map[string]any{"scope": scope, "patterns": patterns},
			Want: func() any { return ScopeMatches(scope, patterns) },
		})
	}
	oracletest.Run(t, orc, cases)
}

var pieces = []string{"a", "Z", " ", "ü", "Привет", "東京", "🧠", `\n`, `\"`, `\\`, `\u0000`, `\u001f`, " ", "x y"}

func genJSON(r *rand.Rand, depth int) string {
	str := func() string {
		var b strings.Builder
		b.WriteByte('"')
		for range r.IntN(12) {
			b.WriteString(pick(r, pieces))
		}
		b.WriteByte('"')
		return b.String()
	}
	k := r.IntN(10)
	if depth > 3 {
		k = r.IntN(6)
	}
	switch {
	case k < 4:
		return str()
	case k == 4:
		return pick(r, []string{"null", "true", "false", "0", "-12", "1.5", "1e-05", "123456789012345678901234567890", "NaN", "-Infinity"})
	case k == 5:
		return fmt.Sprint(r.Float64() * math.Pow(10, float64(r.IntN(30)-15)))
	case k < 8:
		parts := make([]string, r.IntN(5))
		for i := range parts {
			parts[i] = genJSON(r, depth+1)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	default:
		parts := make([]string, r.IntN(5))
		for i := range parts {
			parts[i] = str() + ": " + genJSON(r, depth+1)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
}
