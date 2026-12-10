//go:build integration

package consolidation_test

import (
	"context"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	consolidationruntime "github.com/nkopylov/hindsight-go-port/internal/consolidation/runtime"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entities"
	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/mock"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/tools"
	"github.com/nkopylov/hindsight-go-port/internal/rerank"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	retainpipeline "github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	retainruntime "github.com/nkopylov/hindsight-go-port/internal/retain/runtime"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
	"github.com/nkopylov/hindsight-go-port/internal/temporal/dateparse"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

const stackSchema = "consolidation_p422b_it"

// scripted is the consolidation model of a stack: fn answers a call (an error raises it, a nil
// answer falls through to the MockLLM); every call's scope and messages are logged.
type scripted struct {
	*mock.LLM
	mu    sync.Mutex
	fn    func(msgs []llm.Message, scope string) (any, error)
	calls []mock.Call
}

func (s *scripted) Call(ctx context.Context, p llm.CallParams) (llm.Result, error) {
	s.mu.Lock()
	s.calls = append(s.calls, mock.Call{Messages: p.Messages, Scope: p.Scope})
	fn := s.fn
	s.mu.Unlock()
	if fn != nil {
		v, err := fn(p.Messages, p.Scope)
		if err != nil {
			return llm.Result{}, err
		}
		if v != nil {
			return llm.Result{Content: v}, nil
		}
	}
	return s.LLM.Call(ctx, p)
}

func (s *scripted) scopeCalls(scope string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if c.Scope == scope {
			n++
		}
	}
	return n
}

// stack is the engine the upstream `memory` fixture is: MockLLM retain and consolidation, fake
// embeddings, rrf reranking, observations on. Retain queues consolidation as Python's does; sync
// runs the queued consolidation in place, as Python's SyncTaskBackend runs it.
type stack struct {
	t      *testing.T
	e      *engine.Engine
	emb    *embeddings.Client
	bs     *banks.Service
	store  *pg.Store
	runner *consolidation.Runner
	retain *entry.Service
	recall *pipeline.Service
	tools  *tools.Tools
	mm     *mentalmodels.Service
	rc     *engine.RequestContext

	mu       sync.Mutex
	llm      *scripted
	onRecall func(ctx context.Context, r pipeline.Request) error
	onEmbed  func(texts []string) error
	embedQ   int
}

func newStack(t *testing.T, env ...string) *stack {
	t.Helper()
	ctx := context.Background()
	fake, err := fakellm.New(fakellm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(fake.Handler())
	t.Cleanup(srv.Close)
	environ := append([]string{
		"HINDSIGHT_API_DATABASE_SCHEMA=" + stackSchema,
		"HINDSIGHT_API_LLM_PROVIDER=mock",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=" + srv.URL,
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=test",
		"HINDSIGHT_API_RERANKER_PROVIDER=rrf",
		"HINDSIGHT_API_ENABLE_OBSERVATIONS=true",
	}, env...)
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{stackSchema}, Configured: stackSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(environ)
	if err != nil {
		t.Fatal(err)
	}
	opts := pool.OptionsFromConfig(&cfg.Static, url, "test-model")
	opts.MinSize, opts.MaxSize = 1, 12
	p, err := pool.Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, p, nil, clock.Real{})
	t.Cleanup(e.Close)
	emb, err := embeddings.Open(ctx, &cfg.Static, environ)
	if err != nil {
		t.Fatal(err)
	}
	s := &stack{t: t, e: e, emb: emb, bs: banks.New(e), store: pg.New(e.Names), rc: &engine.RequestContext{Internal: true}}
	rec := llmtrace.NewRecorder(&cfg.Static, func() *pool.Pool { return e.Pool }, e.Names, e.Clock)
	rt, err := retainruntime.New(e, clock.Real{}, emb, rec)
	if err != nil {
		t.Fatal(err)
	}
	if s.retain, err = rt.Entry(); err != nil {
		t.Fatal(err)
	}
	if s.runner, err = consolidationruntime.New(e, emb, rec, s.bs); err != nil {
		t.Fatal(err)
	}
	s.recall = s.recallService()
	s.mm = mentalmodels.New(e, s.bs, func(ctx context.Context, texts []string) ([][]float64, error) {
		return emb.Embed(ctx, texts, embeddings.Document)
	})
	enc, err := tokenizer.Get(cfg.Static.TokenizerEncoding)
	if err != nil {
		t.Fatal(err)
	}
	s.tools = &tools.Tools{Names: e.Names, Store: s.store, MentalModels: s.mm, Recaller: s.recall, Encoding: enc}

	newPass := s.runner.NewPass
	s.runner.NewPass = func(ctx context.Context, bankID string, rc *engine.RequestContext, cfg *consolidation.Config) (*consolidation.Pass, error) {
		pass, err := newPass(ctx, bankID, rc, cfg)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		l := s.llm
		s.mu.Unlock()
		if l != nil {
			prov := &llm.Provider{Name: "mock", Model: "mock-model", Impl: l}
			pass.LLM = consolidation.WithConfig(ctx, prov, bankID, "consolidation")
			pass.DedupLLM = consolidation.WithConfig(ctx, prov, bankID, "consolidation_dedup")
		}
		recallFn := pass.Recall
		pass.Recall = func(ctx context.Context, r pipeline.Request) (*pipeline.Result, error) {
			if s.onRecall != nil {
				if err := s.onRecall(ctx, r); err != nil {
					return nil, err
				}
			}
			return recallFn(ctx, r)
		}
		pass.Embed = embedHook{s: s, inner: pass.Embed}
		pass.Sleep = func(context.Context, time.Duration) error { return nil }
		return pass, nil
	}
	return s
}

type embedHook struct {
	s     *stack
	inner consolidation.Embedder
}

func (h embedHook) Embed(ctx context.Context, texts []string, typ embeddings.InputType) ([][]float64, error) {
	if h.s.onEmbed != nil {
		if err := h.s.onEmbed(texts); err != nil {
			return nil, err
		}
	}
	return h.inner.Embed(ctx, texts, typ)
}

func (s *stack) recallService() *pipeline.Service {
	t, e := s.t, s.e
	st := &e.Config.Static
	ce, err := rerank.FromConfig(st, e.Config.Bank.EnableReranking)
	if err != nil {
		t.Fatal(err)
	}
	an, err := temporal.NewAnalyzer([]string{"en", "ru", "de"}, dateparse.Searcher{})
	if err != nil {
		t.Fatal(err)
	}
	enc, err := tokenizer.Get(st.TokenizerEncoding)
	if err != nil {
		t.Fatal(err)
	}
	return pipeline.New(pipeline.Deps{
		Static: st, Clock: e.Clock, Authenticate: e.Authenticate, Banks: s.bs,
		BankConfig: func(ctx context.Context, bankID string) (*pyjson.OrderedMap, error) {
			return e.Resolver.BankConfig(ctx, bankID, true)
		},
		Pool: e.Pool, Memories: s.store, Graph: pg.NewLinkExpansion(s.store, st),
		EmbedQuery: func(ctx context.Context, q string) ([]float64, error) {
			s.mu.Lock()
			s.embedQ++
			s.mu.Unlock()
			v, err := s.emb.Embed(ctx, []string{q}, embeddings.Query)
			if err != nil {
				return nil, err
			}
			return v[0], nil
		},
		Analyzer: an, Reranker: ce, Encoding: enc, Enrich: s.store,
		ResolveTagGroups: entities.New(e, s.bs).ResolveFuzzyTagGroups,
	})
}

func (s *stack) setLLM(fn func(msgs []llm.Message, scope string) (any, error)) *scripted {
	l := &scripted{LLM: mock.New("mock", "mock-model"), fn: fn}
	s.mu.Lock()
	s.llm = l
	s.mu.Unlock()
	return l
}

func (s *stack) conn() (*pool.Conn, func()) {
	s.t.Helper()
	c, err := s.e.Pool.Acquire(context.Background())
	if err != nil {
		s.t.Fatal(err)
	}
	return c, c.Release
}

func (s *stack) exec(sql string, args ...any) {
	s.t.Helper()
	c, release := s.conn()
	defer release()
	if _, err := c.Exec(context.Background(), sql, args...); err != nil {
		s.t.Fatalf("%v\n%s", err, sql)
	}
}

func (s *stack) count(sql string, args ...any) int {
	s.t.Helper()
	c, release := s.conn()
	defer release()
	var n int
	if err := c.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		s.t.Fatalf("%v\n%s", err, sql)
	}
	return n
}

func (s *stack) table(name string) string { return stackSchema + "." + name }

// bank is ensure_bank_profile on a fresh id.
func (s *stack) bank(prefix string) string {
	s.t.Helper()
	id := prefix + "-" + ids.NewUUID().String()[:8]
	c, release := s.conn()
	defer release()
	if _, err := s.bs.EnsureBankExists(context.Background(), s.rc, id, c.Conn); err != nil {
		s.t.Fatal(err)
	}
	return id
}

func (s *stack) setBankConfig(bankID string, kv ...any) {
	s.t.Helper()
	u := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		u.Set(kv[i].(string), kv[i+1])
	}
	if _, err := s.bs.UpdateConfig(context.Background(), s.rc, bankID, u); err != nil {
		s.t.Fatal(err)
	}
}

// item is one retain content: tags and observation_scopes are set when non-nil.
func item(content string, tagList []string, scopes any) retainpipeline.Item {
	it := pyjson.NewOrderedMap()
	it.Set("content", content)
	if tagList != nil {
		l := make([]any, len(tagList))
		for i, x := range tagList {
			l[i] = x
		}
		it.Set("tags", l)
	}
	if scopes != nil {
		it.Set("observation_scopes", scopes)
	}
	return it
}

// retainOnly retains without running the consolidation it queues.
func (s *stack) retainOnly(bankID string, docTags []string, items ...retainpipeline.Item) {
	s.t.Helper()
	if _, err := s.retain.RetainBatchAsync(context.Background(), entry.Request{BankID: bankID, Items: items, RC: s.rc,
		DocumentTags: docTags}); err != nil {
		s.t.Fatal(err)
	}
}

// retainSync is retain_async under SyncTaskBackend: the retain, then every consolidation it queued.
func (s *stack) retainSync(bankID, content string) {
	s.t.Helper()
	s.retainItemsSync(bankID, nil, item(content, nil, nil))
}

func (s *stack) retainItemsSync(bankID string, docTags []string, items ...retainpipeline.Item) {
	s.t.Helper()
	s.retainOnly(bankID, docTags, items...)
	s.sync(bankID)
}

// sync runs the bank's queued consolidations in place.
func (s *stack) sync(bankID string) {
	s.t.Helper()
	queued := s.count(`SELECT count(*) FROM `+s.table("async_operations")+
		` WHERE bank_id = $1 AND operation_type = 'consolidation' AND status = 'pending'`, bankID)
	if queued == 0 {
		return
	}
	s.exec(`DELETE FROM `+s.table("async_operations")+` WHERE bank_id = $1 AND operation_type = 'consolidation'`, bankID)
	s.run(bankID, nil)
}

func (s *stack) run(bankID string, scopes [][]string) *pyjson.OrderedMap {
	s.t.Helper()
	out, err := s.runErr(bankID, scopes)
	if err != nil {
		s.t.Fatal(err)
	}
	return out
}

func (s *stack) runErr(bankID string, scopes [][]string) (*pyjson.OrderedMap, error) {
	return s.runner.Run(context.Background(), consolidation.Request{BankID: bankID, RC: s.rc, ObservationScopes: scopes})
}

func get(m *pyjson.OrderedMap, k string) any {
	v, _ := m.Get(k)
	return v
}

func num(m *pyjson.OrderedMap, k string) int64 {
	switch v := get(m, k).(type) {
	case int64:
		return v
	case int:
		return int64(v)
	}
	return -1
}

type obsRow struct {
	ID, Text   string
	Tags       []string
	ProofCount int
	Sources    []string
	OccStart   *time.Time
	OccEnd     *time.Time
	EventDate  *time.Time
	Mentioned  *time.Time
}

// observations is list_memory_units(fact_type="observation"), oldest first.
func (s *stack) observations(bankID string) []obsRow {
	s.t.Helper()
	c, release := s.conn()
	defer release()
	rows, err := c.Query(context.Background(), `SELECT id::text, text, COALESCE(tags, '{}'), COALESCE(proof_count, 0),
        COALESCE(source_memory_ids::text[], '{}'), occurred_start, occurred_end, event_date, mentioned_at
        FROM `+s.table("memory_units")+` WHERE bank_id = $1 AND fact_type = 'observation' ORDER BY created_at, id`, bankID)
	if err != nil {
		s.t.Fatal(err)
	}
	defer rows.Close()
	var out []obsRow
	for rows.Next() {
		var r obsRow
		if err := rows.Scan(&r.ID, &r.Text, &r.Tags, &r.ProofCount, &r.Sources, &r.OccStart, &r.OccEnd, &r.EventDate, &r.Mentioned); err != nil {
			s.t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		s.t.Fatal(err)
	}
	return out
}

// unconsolidated is list_memory_units(consolidation_state="pending")["total"].
func (s *stack) unconsolidated(bankID string) int {
	return s.count(`SELECT count(*) FROM `+s.table("memory_units")+` WHERE bank_id = $1
        AND fact_type IN ('world', 'experience') AND consolidated_at IS NULL AND consolidation_failed_at IS NULL`, bankID)
}

// insert writes an experience fact directly, bypassing retain; tags nil is '{}'.
func (s *stack) insert(bankID, text string, tagList []string) string {
	s.t.Helper()
	if tagList == nil {
		tagList = []string{}
	}
	id := ids.NewUUID().String()
	s.exec(`INSERT INTO `+s.table("memory_units")+` (id, bank_id, text, fact_type, tags, created_at)
        VALUES ($1, $2, $3, 'experience', $4, now())`, id, bankID, text, tagList)
	return id
}

func (s *stack) countScope(bankID string, tagList []string) int {
	s.t.Helper()
	c, release := s.conn()
	defer release()
	n, err := s.store.CountObservationsWithTags(context.Background(), c.Conn, bankID, tagList)
	if err != nil {
		s.t.Fatal(err)
	}
	return int(n)
}

func (s *stack) withConn(f func(c *tx.Conn)) {
	c, release := s.conn()
	defer release()
	f(c.Conn)
}

var factLineRE = regexp.MustCompile(`(?m)^\[(F\d+)\] (.*)$`)

func userPrompt(msgs []llm.Message) string {
	var parts []string
	for _, m := range msgs {
		if m.Role == "user" {
			parts = append(parts, m.Content)
		}
	}
	return strings.Join(parts, "\n")
}

// batchFacts is batch_fact_ids and batch_fact_texts: the prompt's [F<n>] facts in order.
func batchFacts(msgs []llm.Message) (idList []string, text map[string]string) {
	text = map[string]string{}
	for _, m := range factLineRE.FindAllStringSubmatch(userPrompt(msgs), -1) {
		idList = append(idList, m[1])
		text[m[1]] = m[2]
	}
	return idList, text
}

type create struct {
	text    string
	sources []string
}

type update struct {
	text, obsID string
	sources     []string
}

// factAnswer is tests/consolidation_answers.fact_answer: each write put on its first source fact,
// the other source facts pointing at it.
func factAnswer(creates []create, updates []update, deletes []core.DeleteAction) *core.FactBatchResponse {
	var order []string
	entries := map[string]*core.FactDecision{}
	entry := func(id string) *core.FactDecision {
		if e, ok := entries[id]; ok {
			return e
		}
		e := &core.FactDecision{FactID: id, Kind: "lasting", Adds: "no", New: []string{}, Existing: []core.ObservationChange{}}
		entries[id] = e
		order = append(order, id)
		return e
	}
	for _, c := range creates {
		first := c.sources[0]
		entry(first).New = append(entry(first).New, c.text)
		entry(first).Adds = "yes"
		for _, other := range c.sources[1:] {
			f := first
			entry(other).SameAsFact = &f
		}
	}
	for _, u := range updates {
		first := u.sources[0]
		entry(first).Existing = append(entry(first).Existing, core.ObservationChange{ObservationID: u.obsID, Effect: "changes", Text: u.text})
		for _, other := range u.sources[1:] {
			entry(other).Existing = append(entry(other).Existing, core.ObservationChange{ObservationID: u.obsID, Effect: "repeats"})
		}
	}
	out := &core.FactBatchResponse{Facts: []core.FactDecision{}, Deletes: deletes}
	if out.Deletes == nil {
		out.Deletes = []core.DeleteAction{}
	}
	for _, id := range order {
		out.Facts = append(out.Facts, *entries[id])
	}
	return out
}

// onePerFact is _make_mock_llm_one_obs_per_fact.
func onePerFact(msgs []llm.Message, scope string) (any, error) {
	if scope != "consolidation" {
		return factAnswer(nil, nil, nil), nil
	}
	idList, text := batchFacts(msgs)
	var cs []create
	for _, id := range idList {
		cs = append(cs, create{text: "Observation about " + text[id], sources: []string{id}})
	}
	return factAnswer(cs, nil, nil), nil
}

func fatalIf(t *testing.T, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Fatalf(format, args...)
	}
}
