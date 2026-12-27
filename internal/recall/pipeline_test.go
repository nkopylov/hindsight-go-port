package recall_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
	"github.com/nkopylov/hindsight-go-port/internal/rerank"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

func encoding(t *testing.T) *tokenizer.Encoding {
	t.Helper()
	enc, err := tokenizer.Get(tokenizer.Default)
	if err != nil {
		t.Fatal(err)
	}
	return enc
}

func TestPortedQueryTokenCap(t *testing.T) {
	enc := encoding(t)
	short := "What did Alice say about machine learning?"
	if got := pipeline.TruncateQuery(short, 500, enc); got != short {
		t.Errorf("short query changed: %q", got)
	}
	under := strings.Repeat("machine learning ", 40)
	if len(under) <= 500 || enc.Count(under) >= 500 {
		t.Fatalf("fixture: %d chars, %d tokens", len(under), enc.Count(under))
	}
	if got := pipeline.TruncateQuery(under, 500, enc); got != under {
		t.Error("query under the token cap changed")
	}
	long := strings.Repeat("alpha beta gamma delta ", 500)
	got := pipeline.TruncateQuery(long, 500, enc)
	if n := enc.Count(got); n != 500 {
		t.Errorf("truncated query has %d tokens, want 500", n)
	}
	if !strings.HasPrefix(long, got[:100]) {
		t.Error("truncated query is not a prefix")
	}
	if got := pipeline.TruncateQuery(long, 0, enc); got != long {
		t.Error("cap 0 truncated")
	}
	degenerate := strings.Repeat("a ", 60_000)
	if n := len(pyre.TokenizeQuery(pipeline.TruncateQuery(degenerate, 500, enc))); n > 500 {
		t.Errorf("degenerate query keeps %d terms", n)
	}
	special := strings.Repeat("<|endoftext|> ", 1000)
	if n := enc.Count(pipeline.TruncateQuery(special, 500, enc)); n != 500 {
		t.Errorf("special-token query truncated to %d tokens, want 500", n)
	}
	rt := strings.Repeat("consolidation observation recall ", 300)
	bounded := pipeline.TruncateQuery(rt, 500, enc)
	if enc.Truncate(rt, 500).Text != bounded || enc.Count(bounded) != 500 {
		t.Error("truncation does not round-trip through the encoder")
	}
}

func TestPortedInvalidFactTypes(t *testing.T) {
	_, err := pipeline.FactTypes([]string{"world", "bogus"})
	var ve *engine.ErrValidation
	if !errors.As(err, &ve) || ve.Status != 422 ||
		ve.Reason != "Invalid fact type(s): bogus. Must be one of: experience, observation, world" {
		t.Fatalf("got %v", err)
	}
	got, err := pipeline.FactTypes([]string{"opinion", "world"})
	if err != nil || len(got) != 1 || got[0] != "world" {
		t.Errorf("opinion not dropped: %v %v", got, err)
	}
	got, _ = pipeline.FactTypes(nil)
	if strings.Join(got, ",") != strings.Join(recall.DefaultFactTypes, ",") {
		t.Errorf("default types %v", got)
	}
}

func TestPortedResolveReranking(t *testing.T) {
	cfg := func(enabled bool) *pyjson.OrderedMap {
		m := pyjson.NewOrderedMap()
		m.Set("enable_reranking", enabled)
		return m
	}
	for _, c := range []struct {
		requested string
		enabled   bool
		want      string
	}{
		{"cross_encoder", true, "cross_encoder"},
		{"cross_encoder", false, "rrf"},
		{"rrf", false, "rrf"},
		{"interleave", false, "interleave"},
		{"interleave", true, "interleave"},
	} {
		if got := pipeline.ResolveReranking(cfg(c.enabled), c.requested); got != c.want {
			t.Errorf("%s/%v: got %s, want %s", c.requested, c.enabled, got, c.want)
		}
	}
	if got := pipeline.ResolveReranking(pyjson.NewOrderedMap(), "cross_encoder"); got != "cross_encoder" {
		t.Errorf("unset enable_reranking: %s", got)
	}
}

func TestPortedRerankerConfig(t *testing.T) {
	st := &config.StaticConfig{RerankerProvider: "flashrank"}
	if _, err := rerank.FromConfig(st, false); err != nil {
		t.Errorf("disabled flashrank refused: %v", err)
	}
	if _, err := rerank.FromConfig(st, true); err == nil {
		t.Error("enabled flashrank accepted")
	}
	st.RerankerProvider = "rrf"
	if ce, err := rerank.FromConfig(st, true); err != nil || ce.ProviderName() != "rrf" {
		t.Errorf("rrf: %v", err)
	}
	st.RerankerProvider = "nope"
	if _, err := rerank.FromConfig(st, false); err == nil || !strings.HasPrefix(err.Error(), "Unknown reranker provider: nope.") {
		t.Errorf("unknown provider: %v", err)
	}
}

func TestPortedRecallConfig(t *testing.T) {
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Bank.RecallIncludeChunks || cfg.Bank.RecallMaxTokens != 2048 || cfg.Bank.RecallChunksMaxTokens != 1000 || cfg.Static.Bm25MaxQueryTerms != 16 {
		t.Errorf("defaults: %v %d %d %d", cfg.Bank.RecallIncludeChunks, cfg.Bank.RecallMaxTokens, cfg.Bank.RecallChunksMaxTokens, cfg.Static.Bm25MaxQueryTerms)
	}
	cfg, err = config.Load([]string{"HINDSIGHT_API_RECALL_INCLUDE_CHUNKS=false", "HINDSIGHT_API_RECALL_MAX_TOKENS=1234",
		"HINDSIGHT_API_RECALL_CHUNKS_MAX_TOKENS=99", "HINDSIGHT_API_BM25_MAX_QUERY_TERMS=4"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Bank.RecallIncludeChunks || cfg.Bank.RecallMaxTokens != 1234 || cfg.Bank.RecallChunksMaxTokens != 99 || cfg.Static.Bm25MaxQueryTerms != 4 {
		t.Error("env overrides not read")
	}
	if _, err := config.Load([]string{"HINDSIGHT_API_BM25_MAX_QUERY_TERMS=-1"}); err == nil ||
		!strings.Contains(err.Error(), "HINDSIGHT_API_BM25_MAX_QUERY_TERMS must be >= 0") {
		t.Errorf("negative bm25 terms: %v", err)
	}
}

// fakeMemories records each recall's query and graph retriever and answers with rows.
type fakeMemories struct {
	mu     sync.Mutex
	calls  []recall.UnifiedQuery
	graphs []recall.GraphRetriever
	rows   map[string]*recall.Arms
	err    error
}

func (f *fakeMemories) RecallUnified(_ context.Context, _ recall.Conns, _ *config.StaticConfig, q recall.UnifiedQuery, g recall.GraphRetriever) (map[string]*recall.Arms, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q.TemporalWindow = q.LateWindow()
	f.calls = append(f.calls, q)
	f.graphs = append(f.graphs, g)
	return f.rows, f.err
}

type fakeBanks struct {
	exists     bool
	missing    bool
	deleteRuns int
}

func (b *fakeBanks) RequireBankExists(_ context.Context, bankID string) error {
	if b.missing {
		return engine.BankNotFound(bankID)
	}
	return nil
}

func (b *fakeBanks) RaiseIfBankDeleted(_ context.Context, bankID string) error {
	b.deleteRuns++
	if !b.exists {
		return engine.BankNotFound(bankID)
	}
	return nil
}

type countingModel struct {
	calls int
	err   error
}

func (m *countingModel) ProviderName() string { return "counting" }

func (m *countingModel) Predict(_ context.Context, pairs [][2]string) ([]float64, error) {
	m.calls++
	if m.err != nil {
		return nil, m.err
	}
	out := make([]float64, len(pairs))
	for i := range out {
		out[i] = 1 - float64(i)/float64(len(pairs)+1)
	}
	return out, nil
}

type noGraph struct{}

func (noGraph) Retrieve(context.Context, recall.Conns, recall.GraphQuery) ([]*recall.RetrievalResult, error) {
	return nil, nil
}

func f64(v float64) *float64 { return &v }

type harness struct {
	mem    *fakeMemories
	banks  *fakeBanks
	model  *countingModel
	cfg    *pyjson.OrderedMap
	svc    *pipeline.Service
	embeds int
}

func newHarness(t *testing.T, change ...func(*pipeline.Deps)) *harness {
	t.Helper()
	an, err := temporal.NewAnalyzer([]string{"en"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{
		mem:   &fakeMemories{rows: map[string]*recall.Arms{}},
		banks: &fakeBanks{exists: true},
		model: &countingModel{},
		cfg:   pyjson.NewOrderedMap(),
	}
	deps := pipeline.Deps{
		Static: &config.StaticConfig{RecallMaxConcurrent: 32, RecallMaxQueryTokens: 500, RerankerMaxCandidates: 300,
			RecencyDecayFunction: "linear", RecencyDecayLinearWindowDays: 365, RecencyDecayHalflifeDays: 90, RecencyAlpha: 0.2},
		Clock: clock.NewFixed(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)),
		Scoped: func(ctx context.Context, _ *engine.RequestContext, _ string, _ engine.Op) (context.Context, engine.Scope, error) {
			return ctx, engine.Scope{}, nil
		},
		Banks:      h.banks,
		BankConfig: func(context.Context, string) (*pyjson.OrderedMap, error) { return h.cfg, nil },
		Memories:   h.mem,
		Graph:      noGraph{},
		EmbedQuery: func(context.Context, string) ([]float64, error) {
			h.embeds++
			return []float64{0.25, -0.5}, nil
		},
		Analyzer: an,
		Reranker: &rerank.CrossEncoder{Model: h.model},
		Encoding: encoding(t),
	}
	for _, f := range change {
		f(&deps)
	}
	h.svc = pipeline.New(deps)
	return h
}

func (h *harness) run(t *testing.T, query string) (*pipeline.Result, error) {
	t.Helper()
	return h.svc.Recall(context.Background(), pipeline.Request{BankID: "b", Query: query, Budget: "mid", MaxTokens: 4096,
		FactTypes: []string{"world"}})
}

func TestPipelineStagesRunByDefault(t *testing.T) {
	h := newHarness(t)
	if _, err := h.run(t, "what happened last week"); err != nil {
		t.Fatal(err)
	}
	q := h.mem.calls[0]
	if !q.EnableTextSearch || !q.EnableGraph || q.TemporalWindow == nil || h.mem.graphs[0] == nil {
		t.Errorf("default stages: text=%v graph=%v window=%v", q.EnableTextSearch, q.EnableGraph, q.TemporalWindow)
	}
	if q.QueryEmbedding != "[0.25, -0.5]" || q.Limit != 300 {
		t.Errorf("embedding %q limit %d", q.QueryEmbedding, q.Limit)
	}
}

func TestPipelineToggles(t *testing.T) {
	h := newHarness(t)
	h.cfg.Set("enable_temporal_retrieval", false)
	h.cfg.Set("enable_graph_retrieval", false)
	h.cfg.Set("enable_text_search", false)
	if _, err := h.run(t, "what happened last week"); err != nil {
		t.Fatal(err)
	}
	q := h.mem.calls[0]
	if q.TemporalWindow != nil || q.EnableGraph || h.mem.graphs[0] != nil || q.EnableTextSearch {
		t.Errorf("toggles off: window=%v graph=%v retriever=%v text=%v", q.TemporalWindow, q.EnableGraph, h.mem.graphs[0], q.EnableTextSearch)
	}
}

func rows(ids ...string) map[string]*recall.Arms {
	a := &recall.Arms{}
	for i, id := range ids {
		a.Semantic = append(a.Semantic, &recall.RetrievalResult{ID: id, Text: "fact " + id, FactType: "world",
			Similarity: f64(0.9 - float64(i)/10)})
	}
	return map[string]*recall.Arms{"world": a}
}

func TestPipelineRerankerSkippedWhenDisabled(t *testing.T) {
	h := newHarness(t)
	h.mem.rows = rows("a", "b", "c")
	h.cfg.Set("enable_reranking", false)
	res, err := h.run(t, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if h.model.calls != 0 {
		t.Error("reranker called with reranking off")
	}
	if len(res.Facts) != 3 || res.Facts[0].ID != "a" || res.Facts[0].Scores.Reranker != nil {
		t.Errorf("passthrough facts: %+v", res.Facts)
	}
	h.cfg.Set("enable_reranking", true)
	res, err = h.run(t, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if h.model.calls != 1 || res.Facts[0].Scores.Reranker == nil {
		t.Error("reranker not used when enabled")
	}
}

func TestPipelineFactBudget(t *testing.T) {
	h := newHarness(t)
	h.mem.rows = rows("a", "b", "c")
	res, err := h.svc.Recall(context.Background(), pipeline.Request{BankID: "b", Query: "alpha", Budget: "mid", MaxTokens: 2,
		FactTypes: []string{"world"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Facts) != 1 || res.Facts[0].ID != "a" {
		t.Errorf("budget of 2 tokens kept %d facts", len(res.Facts))
	}
}

func TestPortedErrorPropagation(t *testing.T) {
	h := newHarness(t)
	h.mem.err = &pgconn.PgError{Code: "53300", Message: "sorry, too many clients already"}
	_, err := h.run(t, "alpha")
	var se *pipeline.SearchError
	if !errors.As(err, &se) || !strings.Contains(err.Error(), "Failed to search memories") || !strings.Contains(err.Error(), "(PostgresError)") {
		t.Fatalf("got %v", err)
	}
	if len(h.mem.calls) != 1 {
		t.Errorf("a wrapped connection error was retried %d times", len(h.mem.calls)-1)
	}
	if h.banks.deleteRuns != 1 {
		t.Errorf("bank deletion checked %d times", h.banks.deleteRuns)
	}
	h.banks.exists = false
	if _, err = h.run(t, "alpha"); err == nil || err.Error() != engine.BankNotFound("b").Error() {
		t.Errorf("deleted bank: %v", err)
	}
}

func TestSearchErrorKeepsItsCause(t *testing.T) {
	h := newHarness(t)
	h.mem.rows = rows("a")
	for _, c := range []struct {
		err       error
		transient bool
	}{
		{&remote.StatusError{Code: 503}, true},
		{&remote.StatusError{Code: 401}, false},
		{context.DeadlineExceeded, true},
		{errors.New("bad scores"), false},
	} {
		h.model.err = c.err
		_, err := h.run(t, "alpha")
		var se *pipeline.SearchError
		if !errors.As(err, &se) {
			t.Fatalf("%v: got %v", c.err, err)
		}
		if got := llm.IsTransientRemoteError(err); got != c.transient {
			t.Errorf("%v: transient %v", c.err, got)
		}
		if errors.Is(err, c.err) {
			t.Errorf("%v: the cause is matched as the error itself", c.err)
		}
	}
}

func TestPipelineEmptyResultRechecksBank(t *testing.T) {
	h := newHarness(t)
	h.banks.exists = false
	_, err := h.run(t, "alpha")
	if err == nil || err.Error() != engine.BankNotFound("b").Error() || h.banks.deleteRuns != 1 {
		t.Fatalf("empty result: err=%v checks=%d", err, h.banks.deleteRuns)
	}
}

// Port of tests/test_recall_wordless_query.py (e82ed1eec): a query with no words finds nothing,
// after the bank check.
func TestPipelineWordlessQueryFindsNothing(t *testing.T) {
	for _, q := range []string{"?", "...", "\U0001F44D", "?!  \u2014"} {
		h := newHarness(t)
		h.mem.rows = rows("a")
		res, err := h.run(t, q)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		if !res.NoTypes || len(res.Facts) != 0 || len(h.mem.calls) != 0 || h.embeds != 0 {
			t.Errorf("%q: result %+v, %d searches, %d embeds", q, res, len(h.mem.calls), h.embeds)
		}
	}
	h := newHarness(t)
	h.banks.missing = true
	if _, err := h.run(t, "?"); err == nil {
		t.Error("wordless query on a missing bank: no error")
	}
	h = newHarness(t)
	h.mem.rows = rows("a")
	if res, err := h.run(t, "Alice?"); err != nil || len(res.Facts) != 1 {
		t.Errorf("query with a word: %v, %v", res, err)
	}
}
