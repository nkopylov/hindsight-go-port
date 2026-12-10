//go:build integration

package consolidation

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
)

// jobRig is a runner on the test database whose LLM answers one observation per fact, whose
// recall finds nothing, and which records its LLM calls, recalls, fetched rounds and re-queues.
type jobRig struct {
	a        *applyEnv
	settings func(*Settings)
	onRecall func(tags []string)

	mu       sync.Mutex
	calls    [][]string
	rounds   [][]jobMemory
	requeues []submit.ConsolidationOptions
}

func (g *jobRig) runner() *Runner {
	a := g.a
	r := &Runner{Engine: a.e, Store: a.store}
	r.resolve = func(ctx context.Context, bankID string) (*Config, Settings, error) {
		resolved, err := a.e.Resolver.Resolve(ctx, bankID, true)
		if err != nil {
			return nil, Settings{}, err
		}
		cfg, err := ConfigFromResolved(resolved)
		if err != nil {
			return nil, Settings{}, err
		}
		s, err := SettingsFromResolved(resolved)
		if err != nil {
			return nil, Settings{}, err
		}
		s.EnableObservations, s.EnableAutoConsolidation = true, true
		if g.settings != nil {
			g.settings(&s)
		}
		return cfg, s, nil
	}
	st := &a.e.Config.Static
	r.NewPass = func(_ context.Context, bankID string, rc *engine.RequestContext, cfg *Config) (*Pass, error) {
		return &Pass{BankID: bankID, RC: rc, Config: cfg, LLM: &fakeLLM{}, DedupLLM: &fakeLLM{}, Embed: wideEmbed{},
			Recall: func(ctx context.Context, req pipeline.Request) (*pipeline.Result, error) {
				if g.onRecall != nil {
					g.onRecall(req.Tags)
				}
				return &pipeline.Result{}, nil
			},
			Probe: func(context.Context, recall.UnifiedQuery) ([]*recall.RetrievalResult, error) { return nil, nil },
			Store: a.store, Writes: a.store, Clock: clock.Real{},
			Acquire: func(ctx context.Context) (*tx.Conn, func(), error) {
				c, err := a.e.Pool.AcquireWithRetry(ctx, time.Duration(st.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
				if err != nil {
					return nil, nil, err
				}
				return c.Conn, c.Release, nil
			},
			consolidate: func(_ context.Context, _ *Batcher, mems []BatchMemory) (*BatchLLMResult, error) {
				texts := make([]string, len(mems))
				out := emptyResult()
				for i, m := range mems {
					texts[i] = m.Text
					out.Creates = append(out.Creates, &core.CreateAction{Text: "Observation about " + m.Text, SourceFactIDs: []string{m.ID}})
				}
				g.mu.Lock()
				g.calls = append(g.calls, texts)
				g.mu.Unlock()
				return out, nil
			},
		}, nil
	}
	r.requeue = func(_ context.Context, _ *engine.RequestContext, _ string, o submit.ConsolidationOptions) error {
		g.mu.Lock()
		g.requeues = append(g.requeues, o)
		g.mu.Unlock()
		return nil
	}
	r.fetched = func(rows []jobMemory) {
		g.mu.Lock()
		g.rounds = append(g.rounds, rows)
		g.mu.Unlock()
	}
	return r
}

func (g *jobRig) run(t *testing.T, bankID string) *pyjson.OrderedMap {
	t.Helper()
	out, err := g.runner().Run(context.Background(), Request{BankID: bankID, RC: g.a.rc})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func rigWith(a *applyEnv, parallelism, llmBatchSize int) *jobRig {
	return &jobRig{a: a, settings: func(s *Settings) { s.LLMParallelism, s.LLMBatchSize = parallelism, llmBatchSize }}
}

// insertScoped inserts an experience fact with its observation_scopes column; nil is SQL NULL.
func (a *applyEnv) insertScoped(bankID, text string, tagList []string, scopes any) string {
	a.t.Helper()
	var raw *string
	if scopes != nil {
		s, err := pyjson.Dumps(scopes, pyjson.Options{})
		if err != nil {
			a.t.Fatal(err)
		}
		raw = &s
	}
	id := ids.NewUUID().String()
	a.exec(`INSERT INTO `+a.table("memory_units")+` (id, bank_id, text, fact_type, tags, observation_scopes, created_at)
        VALUES ($1, $2, $3, 'experience', $4, $5::jsonb, now())`, id, bankID, text, tagList, raw)
	return id
}

func (a *applyEnv) insertAt(bankID, text string, tagList []string, at time.Time) {
	a.exec(`INSERT INTO `+a.table("memory_units")+` (id, bank_id, text, fact_type, tags, created_at)
        VALUES ($1, $2, $3, 'experience', $4, $5)`, ids.NewUUID().String(), bankID, text, tagList, at)
}

// observationTagSets is every observation's tag set, sorted, as "a,b" strings.
func (a *applyEnv) observationTagSets(bankID string) []string {
	return a.strings(`SELECT array_to_string(ARRAY(SELECT DISTINCT unnest(tags) ORDER BY 1), ',') FROM `+
		a.table("memory_units")+` WHERE bank_id = $1 AND fact_type = 'observation' ORDER BY 1`, bankID)
}

func sortedSets(sets ...string) []string {
	out := slices.Clone(sets)
	sort.Strings(out)
	return out
}

func status(t *testing.T, out *pyjson.OrderedMap) string {
	t.Helper()
	v, _ := out.Get("status")
	s, _ := v.(string)
	return s
}

func statOf(out *pyjson.OrderedMap, k string) int64 {
	v, _ := out.Get(k)
	n, _ := v.(int64)
	return n
}

// captureLogs collects the log records at level and above while f runs.
func captureLogs(level slog.Level, f func()) []string {
	var mu sync.Mutex
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&lockedWriter{mu: &mu, w: &buf}, &slog.HandlerOptions{Level: level,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey || a.Key == slog.LevelKey {
				return slog.Attr{}
			}
			return a
		}})))
	defer slog.SetDefault(prev)
	f()
	mu.Lock()
	defer mu.Unlock()
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if msg, ok := strings.CutPrefix(line, "msg="); ok {
			if u, err := strconv.Unquote(msg); err == nil {
				msg = u
			}
			out = append(out, msg)
		}
	}
	return out
}

type lockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func testCombinedModeParallelWritesToMemoryTagSet(t *testing.T, a *applyEnv) {
	bank := a.bank("test-combined")
	a.insertScoped(bank, "Alice likes tea", []string{"user:alice"}, nil)
	a.insertScoped(bank, "Bob bikes daily", []string{"user:bob"}, nil)
	a.insertScoped(bank, "Carol reads books", []string{"user:carol"}, nil)
	out := rigWith(a, 3, 1).run(t, bank)
	if status(t, out) != "completed" {
		t.Fatal(out)
	}
	if got, want := a.observationTagSets(bank), sortedSets("user:alice", "user:bob", "user:carol"); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func testSharedModeParallelWritesOnlyUntaggedScope(t *testing.T, a *applyEnv) {
	bank := a.bank("test-shared")
	a.insertScoped(bank, "Alice likes tea", []string{"session:s1"}, "shared")
	a.insertScoped(bank, "Bob bikes daily", []string{"session:s2"}, "shared")
	a.insertScoped(bank, "Carol reads books", []string{"session:s3"}, "shared")
	out := rigWith(a, 3, 1).run(t, bank)
	if status(t, out) != "completed" {
		t.Fatal(out)
	}
	got := a.observationTagSets(bank)
	if len(got) == 0 || slices.ContainsFunc(got, func(s string) bool { return s != "" }) {
		t.Fatalf("got %q, want only untagged observations", got)
	}
}

func testSharedModePoolsDifferentNativeTagsIntoOneLLMBatch(t *testing.T, a *applyEnv) {
	bank := a.bank("test-shared-pool")
	a.insertScoped(bank, "Terraform Cloud is our IaC tool", []string{"suggested_tool:terraform-cloud"}, "shared")
	a.insertScoped(bank, "Gardea helps with garden planning", []string{"suggested_tool:gardea"}, "shared")
	g := rigWith(a, 2, 2)
	if out := g.run(t, bank); status(t, out) != "completed" {
		t.Fatal(out)
	}
	if len(g.calls) != 1 {
		t.Fatalf("expected exactly one LLM consolidation call, got %d: %q", len(g.calls), g.calls)
	}
	if got := sortedSets(g.calls[0]...); !reflect.DeepEqual(got, sortedSets("Terraform Cloud is our IaC tool", "Gardea helps with garden planning")) {
		t.Fatalf("got %q", got)
	}
}

func testCombinedAndPerTagSameTagsDoNotShareABatch(t *testing.T, a *applyEnv) {
	bank := a.bank("test-combined-per-tag-collision")
	a.insertScoped(bank, "Alice likes tea and coffee", []string{"a", "b"}, nil)
	a.insertScoped(bank, "Bob likes tea and coffee too", []string{"a", "b"}, "per_tag")
	out := rigWith(a, 2, 2).run(t, bank)
	if status(t, out) != "completed" {
		t.Fatal(out)
	}
	if got, want := a.observationTagSets(bank), sortedSets("a,b", "a", "b"); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func testPerTagModeParallelWritesOneObservationPerTag(t *testing.T, a *applyEnv) {
	bank := a.bank("test-pertag")
	a.insertScoped(bank, "Alice likes tea", []string{"alice"}, "per_tag")
	a.insertScoped(bank, "Alice session detail", []string{"alice", "session"}, "per_tag")
	out := rigWith(a, 4, 1).run(t, bank)
	if status(t, out) != "completed" {
		t.Fatal(out)
	}
	if got, want := a.observationTagSets(bank), sortedSets("alice", "alice", "session"); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func testAllCombinationsModeParallelWritesEverySubset(t *testing.T, a *applyEnv) {
	bank := a.bank("test-allcombo")
	a.insertScoped(bank, "Alice session detail", []string{"alice", "session"}, "all_combinations")
	out := rigWith(a, 4, 1).run(t, bank)
	if status(t, out) != "completed" {
		t.Fatal(out)
	}
	got := slices.Compact(a.observationTagSets(bank))
	if want := sortedSets("alice", "session", "alice,session"); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func testExplicitScopeListParallelWritesDeclaredScopes(t *testing.T, a *applyEnv) {
	bank := a.bank("test-explicit")
	a.insertScoped(bank, "Memory with explicit scopes", []string{"tag_ignored"}, []any{[]any{"scope_a"}, []any{"scope_b", "scope_c"}})
	out := rigWith(a, 4, 1).run(t, bank)
	if status(t, out) != "completed" {
		t.Fatal(out)
	}
	got := slices.Compact(a.observationTagSets(bank))
	if want := sortedSets("scope_a", "scope_b,scope_c"); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func testEmptyExplicitScopeListDoesNotPoolAcrossTags(t *testing.T, a *applyEnv) {
	bank := a.bank("test-empty-scope-list")
	a.insertScoped(bank, "Alice likes tea", []string{"user:alice"}, []any{})
	a.insertScoped(bank, "Bob bikes daily", []string{"user:bob"}, []any{})
	out := rigWith(a, 2, 2).run(t, bank)
	if status(t, out) != "completed" {
		t.Fatal(out)
	}
	if got, want := a.observationTagSets(bank), sortedSets("user:alice", "user:bob"); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func testHeterogeneousBatchIsSplitNotLeaked(t *testing.T, a *applyEnv) {
	bank := a.bank("test-hetero-split")
	a.insertScoped(bank, "A session note", []string{"user:alice"}, "shared")
	a.insertScoped(bank, "Alice's salary is private", []string{"user:alice"}, nil)
	a.insertScoped(bank, "Bob bikes daily", []string{"user:bob"}, nil)
	a.insertScoped(bank, "Carol reads books", []string{"user:carol", "team:x"}, "per_tag")
	g := rigWith(a, 1, 4)
	r := g.runner()
	r.batchKey = func(jobMemory) ([]string, error) { return []string{"everything-collides"}, nil }
	var out *pyjson.OrderedMap
	logs := captureLogs(slog.LevelError, func() {
		var err error
		if out, err = r.Run(context.Background(), Request{BankID: bank, RC: a.rc}); err != nil {
			t.Fatal(err)
		}
	})
	if status(t, out) != "completed" {
		t.Fatal(out)
	}
	if !slices.ContainsFunc(logs, func(l string) bool { return strings.Contains(l, "scope-homogeneous") }) {
		t.Fatalf("the broken grouping should have been reported: %q", logs)
	}
	if got, want := a.observationTagSets(bank), sortedSets("", "user:alice", "user:bob", "user:carol", "team:x"); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func testOverlappingScopesSerialiseUnderParallelism(t *testing.T, a *applyEnv) {
	bank := a.bank("test-locks")
	a.insertScoped(bank, "Memory one alice only", []string{"a"}, "per_tag")
	a.insertScoped(bank, "Memory two alice and beta", []string{"a", "b"}, "per_tag")
	var mu sync.Mutex
	inFlight, peak := map[string]int{}, map[string]int{}
	g := rigWith(a, 4, 1)
	g.onRecall = func(tagList []string) {
		k := strings.Join(sortedSets(tagList...), ",")
		mu.Lock()
		inFlight[k]++
		peak[k] = max(peak[k], inFlight[k])
		mu.Unlock()
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		inFlight[k]--
		mu.Unlock()
	}
	if out := g.run(t, bank); status(t, out) != "completed" {
		t.Fatal(out)
	}
	if len(peak) == 0 {
		t.Fatal("tracker saw no recalls")
	}
	for scope, n := range peak {
		if n > 1 {
			t.Fatalf("scope %q had %d concurrent in-flight recalls", scope, n)
		}
	}
	if _, ok := peak["a"]; !ok {
		t.Fatalf("no recall on the shared scope: %v", peak)
	}
}

func testPerBatchLogLineAttributesOnlyOwnWork(t *testing.T, a *applyEnv) {
	bank := a.bank("test-perbatch-log")
	a.insertScoped(bank, "Alice fact", []string{"alice"}, nil)
	a.insertScoped(bank, "Bob fact", []string{"bob"}, nil)
	a.insertScoped(bank, "Carol fact", []string{"carol"}, nil)
	g := rigWith(a, 3, 1)
	logs := captureLogs(slog.LevelInfo, func() { g.run(t, bank) })
	var perBatch []string
	for _, l := range logs {
		if strings.Contains(l, "llm_batch #") {
			perBatch = append(perBatch, l)
		}
	}
	if len(perBatch) != 3 {
		t.Fatalf("expected 3 per-batch log lines, got %q", perBatch)
	}
	num := func(re, line string) int {
		m := regexp.MustCompile(re).FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("%s not in %q", re, line)
		}
		n, _ := strconv.Atoi(m[1])
		return n
	}
	var processed []int
	for _, l := range perBatch {
		if num(`(\d+) llm calls`, l) != 1 || num(`\((\d+) memories,`, l) != 1 || num(`created=(\d+)`, l) != 1 {
			t.Fatalf("batch attributes: %q", l)
		}
		processed = append(processed, num(`processed=(\d+)/3`, l))
		m := regexp.MustCompile(`llm=(\d+\.\d+)s`).FindStringSubmatch(l)
		if m == nil {
			t.Fatalf("expected llm=Xs timing, got %q", l)
		}
		if f, _ := strconv.ParseFloat(m[1], 64); f >= 5.0 {
			t.Fatalf("llm timing implausibly large: %q", l)
		}
	}
	if !slices.IsSorted(processed) || !reflect.DeepEqual(sortedInts(processed), []int{1, 2, 3}) {
		t.Fatalf("processed counters %v", processed)
	}
}

func sortedInts(xs []int) []int {
	out := slices.Clone(xs)
	slices.Sort(out)
	return out
}

func testDisjointScopesRunConcurrently(t *testing.T, a *applyEnv) {
	bank := a.bank("test-disjoint")
	a.insertScoped(bank, "Alice memory", []string{"alice"}, nil)
	a.insertScoped(bank, "Bob memory", []string{"bob"}, nil)
	a.insertScoped(bank, "Carol memory", []string{"carol"}, nil)
	var mu sync.Mutex
	inFlight := map[string]bool{}
	seen := 0
	g := rigWith(a, 3, 1)
	g.onRecall = func(tagList []string) {
		k := strings.Join(sortedSets(tagList...), ",")
		mu.Lock()
		inFlight[k] = true
		seen = max(seen, len(inFlight))
		mu.Unlock()
		time.Sleep(100 * time.Millisecond)
		mu.Lock()
		delete(inFlight, k)
		mu.Unlock()
	}
	if out := g.run(t, bank); status(t, out) != "completed" {
		t.Fatal(out)
	}
	if seen < 2 {
		t.Fatalf("expected concurrent in-flight recalls across disjoint scopes, max observed = %d", seen)
	}
}

func testRoundHoldsEveryWaitingGroupNotJustTheOldest(t *testing.T, a *applyEnv) {
	bank := a.bank("test-fair-fetch")
	base := clock.Real{}.Now().UTC().Add(-2 * time.Hour)
	for i := range 8 {
		a.insertAt(bank, "untagged fact "+strconv.Itoa(i), []string{}, base.Add(time.Duration(i)*time.Second))
	}
	for i, name := range []string{"alice", "bob", "carol"} {
		a.insertAt(bank, name+" likes tea", []string{"user:" + name}, base.Add(time.Minute+time.Duration(i)*time.Second))
	}
	g := &jobRig{a: a, settings: func(s *Settings) { s.BatchSize, s.LLMBatchSize, s.LLMParallelism = 4, 1, 4 }}
	out := g.run(t, bank)
	if status(t, out) != "completed" {
		t.Fatal(out)
	}
	keys := map[string]bool{}
	for _, m := range g.rounds[0] {
		k, err := core.BatchKey(m.Tags, m.ObservationScopes)
		if err != nil {
			t.Fatal(err)
		}
		keys[strings.Join(k, "\x00")] = true
	}
	if len(keys) != 4 {
		t.Fatalf("first round should hold all four groups, held %d", len(keys))
	}
	if n := statOf(out, "memories_processed"); n != 11 {
		t.Fatalf("memories_processed = %d, want 11", n)
	}
}

// TestJobUpstream runs the ported job-loop tests on one database.
func TestJobUpstream(t *testing.T) {
	a := newApplyEnv(t)
	for _, c := range []struct {
		name string
		f    func(*testing.T, *applyEnv)
	}{
		{"CombinedModeParallelWritesToMemoryTagSet", testCombinedModeParallelWritesToMemoryTagSet},
		{"SharedModeParallelWritesOnlyUntaggedScope", testSharedModeParallelWritesOnlyUntaggedScope},
		{"SharedModePoolsDifferentNativeTagsIntoOneLLMBatch", testSharedModePoolsDifferentNativeTagsIntoOneLLMBatch},
		{"CombinedAndPerTagSameTagsDoNotShareABatch", testCombinedAndPerTagSameTagsDoNotShareABatch},
		{"PerTagModeParallelWritesOneObservationPerTag", testPerTagModeParallelWritesOneObservationPerTag},
		{"AllCombinationsModeParallelWritesEverySubset", testAllCombinationsModeParallelWritesEverySubset},
		{"ExplicitScopeListParallelWritesDeclaredScopes", testExplicitScopeListParallelWritesDeclaredScopes},
		{"EmptyExplicitScopeListDoesNotPoolAcrossTags", testEmptyExplicitScopeListDoesNotPoolAcrossTags},
		{"HeterogeneousBatchIsSplitNotLeaked", testHeterogeneousBatchIsSplitNotLeaked},
		{"OverlappingScopesSerialiseUnderParallelism", testOverlappingScopesSerialiseUnderParallelism},
		{"PerBatchLogLineAttributesOnlyOwnWork", testPerBatchLogLineAttributesOnlyOwnWork},
		{"DisjointScopesRunConcurrently", testDisjointScopesRunConcurrently},
		{"RoundLimitCapsProcessedMemories", testRoundLimitCapsProcessedMemories},
		{"UnlimitedRoundProcessesAll", testUnlimitedRoundProcessesAll},
		{"RoundHoldsEveryWaitingGroupNotJustTheOldest", testRoundHoldsEveryWaitingGroupNotJustTheOldest},
		{"ConsolidationStopsEarlyWhenOpCancelled", testConsolidationStopsEarlyWhenOpCancelled},
	} {
		t.Run(c.name, func(t *testing.T) {
			a.t = t
			c.f(t, a)
		})
	}
}

func testRoundLimitCapsProcessedMemories(t *testing.T, a *applyEnv) {
	bank := a.bank("test-round-limit")
	for i := range 6 {
		a.insertFact(bank, "Fact number "+strconv.Itoa(i)+": The user enjoys activity "+strconv.Itoa(i)+" on weekends.", nil)
	}
	g := &jobRig{a: a, settings: func(s *Settings) { s.MaxMemoriesPerRound = 3 }}
	out := g.run(t, bank)
	if status(t, out) != "completed" || statOf(out, "memories_processed") > 3 {
		t.Fatal(out)
	}
	if want := []submit.ConsolidationOptions{{}}; !reflect.DeepEqual(g.requeues, want) {
		t.Fatalf("re-queues %+v, want %+v", g.requeues, want)
	}
	if statOf(out, "mental_models_refreshed") != 0 {
		t.Fatal(out)
	}
	if len(a.pending(bank)) == 0 {
		t.Fatal("some memories should still be unconsolidated after hitting the round limit")
	}
}

func testUnlimitedRoundProcessesAll(t *testing.T, a *applyEnv) {
	bank := a.bank("test-unlimited")
	for i := range 4 {
		a.insertFact(bank, "Fact "+strconv.Itoa(i)+": The user visited city "+strconv.Itoa(i)+" last year.", nil)
	}
	g := &jobRig{a: a, settings: func(s *Settings) { s.MaxMemoriesPerRound = 0 }}
	if out := g.run(t, bank); status(t, out) != "completed" {
		t.Fatal(out)
	}
	if len(g.requeues) != 0 {
		t.Fatalf("re-queued %+v", g.requeues)
	}
	if p := a.pending(bank); len(p) != 0 {
		t.Fatalf("pending %q", p)
	}
}

func testConsolidationStopsEarlyWhenOpCancelled(t *testing.T, a *applyEnv) {
	bank := a.bank("test-cancel")
	for i := range 3 {
		a.exec(`INSERT INTO `+a.table("memory_units")+` (id, bank_id, text, fact_type, created_at, updated_at)
            VALUES (gen_random_uuid(), $1, $2, 'experience', NOW(), NOW())`, bank, "Test memory "+strconv.Itoa(i)+" for cancellation test")
	}
	calls := 0
	r := (&jobRig{a: a}).runner()
	r.opAlive = func(context.Context, string) bool { calls++; return false }
	out, err := r.Run(context.Background(), Request{BankID: bank, RC: a.rc, OperationID: ids.NewUUID().String()})
	if err != nil {
		t.Fatal(err)
	}
	if status(t, out) != "cancelled" || calls < 1 {
		t.Fatalf("%v after %d checks", out, calls)
	}
}
