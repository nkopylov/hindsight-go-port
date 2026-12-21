package consolidation

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	cprompts "github.com/nkopylov/hindsight-go-port/internal/prompts/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

const (
	twinID    = "33333333-3333-4333-8333-333333333333"
	updatedID = "44444444-4444-4444-8444-444444444444"
)

func dt(y, m, d int) *pyiso.DateTime {
	return &pyiso.DateTime{Year: y, Month: m, Day: d, Aware: true}
}

var sourceBounds = core.TemporalBounds{EventDate: dt(2024, 1, 2), OccurredStart: dt(2023, 1, 2),
	OccurredEnd: dt(2024, 1, 3), MentionedAt: dt(2024, 1, 4)}

type fakeLLM struct {
	mu      sync.Mutex
	content []any
	reqs    []llm.Request
}

func (f *fakeLLM) Call(_ context.Context, r llm.Request) (llm.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, r)
	if len(f.content) == 0 {
		return llm.Result{}, nil
	}
	c := f.content[0]
	if len(f.content) > 1 {
		f.content = f.content[1:]
	}
	return llm.Result{Content: c}, nil
}

type embedCall struct {
	texts []string
	typ   embeddings.InputType
}

type fakeEmbed struct {
	mu    sync.Mutex
	calls []embedCall
}

func (f *fakeEmbed) Embed(_ context.Context, texts []string, t embeddings.InputType) ([][]float64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, embedCall{append([]string{}, texts...), t})
	out := make([][]float64, len(texts))
	for i := range texts {
		out[i] = []float64{float64(i)}
	}
	return out, nil
}

func obs(text string, sim float64, id string) *recall.RetrievalResult {
	return &recall.RetrievalResult{ID: id, Text: text, FactType: "observation", Similarity: &sim}
}

func probe(results ...*recall.RetrievalResult) (ProbeFunc, *[]recall.UnifiedQuery) {
	var qs []recall.UnifiedQuery
	return func(_ context.Context, q recall.UnifiedQuery) ([]*recall.RetrievalResult, error) {
		qs = append(qs, q)
		return results, nil
	}, &qs
}

type foldCall struct {
	obsID, expected, merged string
	sources                 []string
	bounds                  pg.TemporalBounds
	twinID, twinText        string
}

// fakeFolds models the store's folds: liveRows nil echoes every source as live; folded is what the
// RETURNING-gated UPDATE reports.
type fakeFolds struct {
	liveRows   []string
	folded     bool
	updateLive bool
	folds      []foldCall
	twinFolds  []foldCall
	deletes    []string
}

func newFolds() *fakeFolds { return &fakeFolds{folded: true, updateLive: true} }

func (f *fakeFolds) FilterLiveSourceMemories(_ context.Context, _ *tx.Conn, _ string, ids []string) ([]string, error) {
	if f.liveRows != nil {
		return f.liveRows, nil
	}
	return ids, nil
}

func (f *fakeFolds) FoldSourcesIntoObservation(_ context.Context, _ *tx.Conn, _ pg.TextSearch, obsID, expected, merged string,
	sources []string, b pg.TemporalBounds) (bool, error) {
	f.folds = append(f.folds, foldCall{obsID: obsID, expected: expected, merged: merged, sources: sources, bounds: b})
	return f.folded, nil
}

func (f *fakeFolds) FoldObservationIntoTwin(_ context.Context, _ *tx.Conn, _ pg.TextSearch, _, obsID, obsText, tID, tText, merged string) (bool, error) {
	f.twinFolds = append(f.twinFolds, foldCall{obsID: obsID, expected: obsText, merged: merged, twinID: tID, twinText: tText})
	return f.folded && f.updateLive, nil
}

func (f *fakeFolds) deleteAction(_ context.Context, _ *tx.Conn, id string) error {
	f.deletes = append(f.deletes, id)
	return nil
}

func dedupConfig(threshold float64) *Config {
	zero := 0.0
	return &Config{DedupThreshold: threshold, Temperature: &zero, DatabaseBackend: "postgresql", Scope: core.ScopeConfig{MaxObservationsPerScope: -1}}
}

type createCtx struct {
	d       *Dedup
	llm     *fakeLLM
	folds   *fakeFolds
	sources []string
}

func newCreateCtx(threshold float64, results ...*recall.RetrievalResult) *createCtx {
	l := &fakeLLM{}
	p, _ := probe(results...)
	return &createCtx{d: &Dedup{BankID: "bank1", Config: dedupConfig(threshold), LLM: l, Embed: &fakeEmbed{}, Probe: p},
		llm: l, folds: newFolds(), sources: []string{"s1"}}
}

func (c *createCtx) reconcile(t *testing.T) string {
	t.Helper()
	o, err := c.d.Adjudicate(context.Background(), "YouTube content in Uzbek is very rich.", "", []string{"t1"}, "")
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := ApplyDedupCreateFold(context.Background(), nil, c.folds, pg.TextSearch{}, "bank1", o, c.sources, sourceBounds)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

type updateCtx struct {
	d     *Dedup
	llm   *fakeLLM
	folds *fakeFolds
}

func newUpdateCtx(threshold float64, results ...*recall.RetrievalResult) *updateCtx {
	l := &fakeLLM{}
	p, _ := probe(results...)
	return &updateCtx{d: &Dedup{BankID: "bank1", Config: dedupConfig(threshold), LLM: l, Embed: &fakeEmbed{}, Probe: p},
		llm: l, folds: newFolds()}
}

func (c *updateCtx) reconcile(t *testing.T) bool {
	t.Helper()
	text := "Uzbek content on YouTube is very rich and growing."
	o, err := c.d.Adjudicate(context.Background(), text, "[0.1, 0.2, 0.3]", []string{"t1"}, updatedID)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := ApplyDedupUpdateFold(context.Background(), nil, c.folds, pg.TextSearch{}, "bank1", 0.97, o, updatedID, text, c.folds.deleteAction)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func decisionMap(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func TestNormObsTextCollapsesWhitespacePreservesCase(t *testing.T) {
	if got := core.NormObsText("  The  User  likes BASIL.\n"); got != "The User likes BASIL." {
		t.Fatalf("got %q", got)
	}
	if got := core.NormObsText(""); got != "" {
		t.Fatalf("got %q", got)
	}
}

func shown(id, text string) map[string]string { return map[string]string{core.NormObsText(text): id} }

func TestCreateMatchingShownObservationIsDuplicate(t *testing.T) {
	got := DuplicateCreateTarget("User waters the   herbs early in the morning.",
		shown("11111111-aaaa", "User waters the herbs early in the morning."), nil)
	if !strings.HasPrefix(got, "shown observation 11111111") {
		t.Fatalf("got %q", got)
	}
}

func TestCreateDifferingOnlyInCaseIsNotDuplicate(t *testing.T) {
	if got := DuplicateCreateTarget("The user prefers tls.", shown("22222222-bbbb", "The user prefers TLS."), nil); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestCreateMatchingInresponseUpdateIsDuplicate(t *testing.T) {
	ut := map[string]bool{core.NormObsText("Mint is kept in its own separate bed."): true}
	if got := DuplicateCreateTarget("Mint is kept in its own separate bed.", nil, ut); got != "an UPDATE in this response" {
		t.Fatalf("got %q", got)
	}
}

func TestNovelCreateIsNotDuplicate(t *testing.T) {
	s := shown("22222222-bbbb", "User waters the herbs early in the morning.")
	if DuplicateCreateTarget("Rosemary is drought-tolerant.", s, nil) != "" || DuplicateCreateTarget("", nil, nil) != "" {
		t.Fatal("novel create reported as duplicate")
	}
}

func TestDedupNoTwinAboveThresholdReturnsNone(t *testing.T) {
	c := newCreateCtx(0.97, obs("something loosely related", 0.81, twinID))
	if id := c.reconcile(t); id != "" {
		t.Fatalf("got %q", id)
	}
	if len(c.llm.reqs) != 0 || len(c.folds.folds) != 0 {
		t.Fatal("below threshold must make no LLM call and no fold")
	}
}

func TestDedupLLMKeepDoesNotMerge(t *testing.T) {
	c := newCreateCtx(0.97, obs("Uzbek content on YouTube is described as very rich.", 0.98, twinID))
	c.llm.content = []any{`{"action": "keep", "text": "", "reason": "different language"}`}
	if id := c.reconcile(t); id != "" {
		t.Fatalf("got %q", id)
	}
	if len(c.llm.reqs) != 1 || *c.llm.reqs[0].Temperature != 0.0 {
		t.Fatalf("want one call at temperature 0.0, got %d", len(c.llm.reqs))
	}
	if len(c.folds.folds) != 0 {
		t.Fatal("kept distinct must not fold")
	}
}

func TestDedupLLMMissingActionDefaultsToKeep(t *testing.T) {
	c := newCreateCtx(0.97, obs("Uzbek content on YouTube is described as very rich.", 0.98, twinID))
	c.llm.content = []any{DedupDecision{Action: "keep", Reason: "underfilled structured response"}}
	if id := c.reconcile(t); id != "" || len(c.llm.reqs) != 1 || len(c.folds.folds) != 0 {
		t.Fatalf("missing action must be a no-merge, got %q", id)
	}
}

func TestDedupDecisionAcceptsExactValidActions(t *testing.T) {
	for _, a := range []string{"merge", "keep"} {
		d, err := ValidateDedupDecision(decisionMap("action", a))
		if err != nil || d.Action != a {
			t.Fatalf("%s: %+v %v", a, d, err)
		}
	}
}

func TestDedupDecisionInvalidActionDefaultsToKeep(t *testing.T) {
	buf := captureLog(t)
	d, err := ValidateDedupDecision(decisionMap("action", "need_input", "reason", "model asked for more context"))
	if err != nil || d.Action != "keep" {
		t.Fatalf("%+v %v", d, err)
	}
	if !strings.Contains(buf.String(), "need_input") || !strings.Contains(buf.String(), "defaulting to keep") {
		t.Fatalf("log: %s", buf.String())
	}
}

func TestDedupDecisionNormalizesActionCaseAndWhitespace(t *testing.T) {
	for _, tc := range []struct {
		raw  any
		want string
	}{
		{"Merge", "merge"}, {" MERGE ", "merge"}, {"keep\n", "keep"}, {"KEEP", "keep"},
		{"await", "keep"}, {"unknown", "keep"}, {nil, "keep"}, {int64(123), "keep"},
	} {
		if got := NormalizeDedupAction(tc.raw); got != tc.want {
			t.Errorf("%#v: got %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestDedupDecisionNonScalarActionDefaultsToKeep(t *testing.T) {
	buf := captureLog(t)
	l, _ := ValidateDedupDecision(decisionMap("action", []any{}))
	d, _ := ValidateDedupDecision(decisionMap("action", decisionMap("value", "merge")))
	if l.Action != "keep" || d.Action != "keep" || !strings.Contains(buf.String(), "defaulting to keep") {
		t.Fatalf("%+v %+v %s", l, d, buf.String())
	}
}

func TestDedupDecisionAcceptsRawJSONAndDictResponses(t *testing.T) {
	m := DedupDecisionFromResponse(`{"action": "merge", "text": "Merged observation.", "reason": "same fact"}`)
	k := DedupDecisionFromResponse(decisionMap("action", "keep", "text", "", "reason", "different fact"))
	if m.Action != "merge" || m.Text != "Merged observation." || k.Action != "keep" || k.Text != "" {
		t.Fatalf("%+v %+v", m, k)
	}
}

func TestDedupDecisionLegacyRawTextDefaultsToKeep(t *testing.T) {
	buf := captureLog(t)
	d := DedupDecisionFromResponse(`action="merge" text="Merged observation."`)
	if d.Action != "keep" || d.Reason != "invalid structured response" || !strings.Contains(buf.String(), "Invalid consolidation dedup response") {
		t.Fatalf("%+v %s", d, buf.String())
	}
}

func TestDedupPromptContractRequestsJSONNotKeyValue(t *testing.T) {
	p, err := cprompts.DedupPrompt("The agent checked health at 14:07.", "Health was checked.")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`{"action": "merge", "reason": "...", "text": "..."}`, `{"action": "keep", "reason": "...", "text": ""}`,
		`"text" to an empty string`, "Do NOT use key=value"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	for _, bad := range []string{`respond action="merge"`, "{new}", "{existing}"} {
		if strings.Contains(p, bad) {
			t.Errorf("prompt has %q", bad)
		}
	}
}

// Ollama's native path sorts schema properties alphabetically; the prompt must show that order.
func TestDedupKeyOrderSurvivesOllamaAlphabeticalSort(t *testing.T) {
	props, _ := jsonschema.ConsolidationDedup().Provider().Get("properties")
	keys := props.(*pyjson.OrderedMap).Keys()
	if !slices.IsSorted(keys) {
		t.Fatalf("schema keys %v", keys)
	}
	p, err := cprompts.DedupPrompt("n", "e")
	if err != nil {
		t.Fatal(err)
	}
	for _, shape := range []string{`{"action": "merge"`, `{"action": "keep"`} {
		var line string
		for _, l := range strings.Split(p, "\n") {
			if strings.HasPrefix(l, shape) {
				line = l
				break
			}
		}
		var pos []int
		for _, k := range keys {
			pos = append(pos, strings.Index(line, `"`+k+`"`))
		}
		if !slices.IsSorted(pos) || slices.Contains(pos, -1) {
			t.Errorf("line %q key positions %v", line, pos)
		}
	}
}

func TestDedupLLMMergeFoldsIntoTwin(t *testing.T) {
	c := newCreateCtx(0.97, obs("Uzbek content on YouTube is described as very rich.", 0.99, twinID))
	c.sources = []string{"s1", "s2"}
	c.llm.content = []any{`{"action": "merge", "text": "Uzbek content on YouTube is very rich.", "reason": "same fact"}`}
	if id := c.reconcile(t); id != twinID {
		t.Fatalf("got %q", id)
	}
	if len(c.folds.folds) != 1 {
		t.Fatalf("want one fold, got %d", len(c.folds.folds))
	}
	f := c.folds.folds[0]
	if f.merged != "Uzbek content on YouTube is very rich." || !reflect.DeepEqual(f.sources, c.sources) || f.obsID != twinID {
		t.Fatalf("fold %+v", f)
	}
	want := pgBounds(sourceBounds)
	if !f.bounds.EventDate.Equal(*want.EventDate) || !f.bounds.OccurredStart.Equal(*want.OccurredStart) ||
		!f.bounds.OccurredEnd.Equal(*want.OccurredEnd) || !f.bounds.MentionedAt.Equal(*want.MentionedAt) {
		t.Fatalf("bounds %+v", f.bounds)
	}
}

func TestDedupLLMMergeSanitizesTextBeforeWrite(t *testing.T) {
	c := newCreateCtx(0.97, obs("Uzbek content on YouTube is described as very rich.", 0.99, twinID))
	c.llm.content = []any{DedupDecision{Action: "merge", Text: "Uzbek content\x00 on YouTube is very rich.", Reason: "same fact"}}
	if id := c.reconcile(t); id != twinID {
		t.Fatalf("got %q", id)
	}
	if got := c.folds.folds[0].merged; got != "Uzbek content on YouTube is very rich." {
		t.Fatalf("merged %q", got)
	}
}

func TestDedupPicksHighestAboveThresholdSkipsBelow(t *testing.T) {
	c := newCreateCtx(0.97, obs("near but distinct", 0.95, twinID), obs("the real twin", 0.98, twinID))
	c.llm.content = []any{DedupDecision{Action: "keep"}}
	c.reconcile(t)
	sent := c.llm.reqs[0].Messages[0].Content
	if !strings.Contains(sent, "the real twin") || strings.Contains(sent, "near but distinct") {
		t.Fatalf("sent %q", sent)
	}
}

func TestDedupUpdateMergeFoldsIntoTwinAndDeletesUpdated(t *testing.T) {
	c := newUpdateCtx(0.97, obs("Uzbek content on YouTube is described as very rich.", 0.98, twinID))
	c.llm.content = []any{DedupDecision{Action: "merge", Text: "Uzbek YouTube content is very rich and growing."}}
	if !c.reconcile(t) {
		t.Fatal("not folded")
	}
	if len(c.llm.reqs) != 1 || len(c.folds.twinFolds) != 1 {
		t.Fatal("want one LLM call and one fold")
	}
	f := c.folds.twinFolds[0]
	if f.merged != "Uzbek YouTube content is very rich and growing." || f.twinID != twinID || f.obsID != updatedID {
		t.Fatalf("fold %+v", f)
	}
	if !reflect.DeepEqual(c.folds.deletes, []string{updatedID}) {
		t.Fatalf("deletes %v", c.folds.deletes)
	}
}

func TestDedupUpdateKeepDoesNotMerge(t *testing.T) {
	c := newUpdateCtx(0.97, obs("Uzbek content on YouTube is described as very rich.", 0.98, twinID))
	c.llm.content = []any{DedupDecision{Action: "keep", Reason: "different growth claim"}}
	if c.reconcile(t) || len(c.llm.reqs) != 1 || len(c.folds.twinFolds) != 0 || len(c.folds.deletes) != 0 {
		t.Fatal("keep must not fold or delete")
	}
}

func TestDedupUpdateExcludesSelf(t *testing.T) {
	c := newUpdateCtx(0.97, obs("its own current text", 1.0, updatedID))
	if c.reconcile(t) || len(c.llm.reqs) != 0 || len(c.folds.twinFolds) != 0 || len(c.folds.deletes) != 0 {
		t.Fatal("self match must be excluded")
	}
}

func TestDedupUpdateNoTwinAboveThreshold(t *testing.T) {
	c := newUpdateCtx(0.97, obs("loosely related", 0.8, twinID))
	if c.reconcile(t) || len(c.llm.reqs) != 0 || len(c.folds.twinFolds) != 0 || len(c.folds.deletes) != 0 {
		t.Fatal("below threshold must do nothing")
	}
}

func TestDedupActiveEnabledOnPostgres(t *testing.T) {
	if !DedupActive(dedupConfig(0.97)) {
		t.Fatal("want active")
	}
}

func TestDedupActiveDisabledWhenThresholdIsOne(t *testing.T) {
	if DedupActive(dedupConfig(1.0)) {
		t.Fatal("want inactive")
	}
}

func TestDedupActiveSkippedOnOracle(t *testing.T) {
	c := dedupConfig(0.97)
	c.DatabaseBackend = "oracle"
	if DedupActive(c) {
		t.Fatal("want inactive")
	}
}

func TestDedupActiveNoneConfig(t *testing.T) {
	if DedupActive(nil) {
		t.Fatal("want inactive")
	}
}

func TestDedupCreateTwinVanishedReturnsNoneSoCallerCreates(t *testing.T) {
	c := newCreateCtx(0.97, obs("Uzbek content on YouTube is described as very rich.", 0.99, twinID))
	c.folds.folded = false
	c.llm.content = []any{DedupDecision{Action: "merge", Text: "merged text"}}
	if id := c.reconcile(t); id != "" || len(c.folds.folds) != 1 {
		t.Fatalf("got %q, folds %d", id, len(c.folds.folds))
	}
}

func TestDedupCreateFoldUsesOnlyLiveNewSources(t *testing.T) {
	c := newCreateCtx(0.97, obs("Uzbek content on YouTube is described as very rich.", 0.99, twinID))
	c.sources = []string{"deleted", "live"}
	c.folds.liveRows = []string{"live"}
	c.llm.content = []any{DedupDecision{Action: "merge", Text: "merged text"}}
	if id := c.reconcile(t); id != twinID || !reflect.DeepEqual(c.folds.folds[0].sources, []string{"live"}) {
		t.Fatalf("got %q %+v", id, c.folds.folds)
	}
}

func TestDedupCreateAllNewSourcesDeletedReturnsNone(t *testing.T) {
	c := newCreateCtx(0.97, obs("Uzbek content on YouTube is described as very rich.", 0.99, twinID))
	c.sources = []string{"a", "b"}
	c.folds.liveRows = []string{}
	c.llm.content = []any{DedupDecision{Action: "merge", Text: "merged text"}}
	if id := c.reconcile(t); id != "" || len(c.folds.folds) != 0 {
		t.Fatalf("got %q", id)
	}
}

func TestDedupUpdateTwinVanishedDoesNotDeleteUpdated(t *testing.T) {
	c := newUpdateCtx(0.97, obs("Uzbek content on YouTube is described as very rich.", 0.98, twinID))
	c.folds.folded = false
	c.llm.content = []any{DedupDecision{Action: "merge", Text: "merged text"}}
	if c.reconcile(t) || len(c.folds.twinFolds) != 1 || len(c.folds.deletes) != 0 {
		t.Fatal("a fold that touched nothing must not delete")
	}
}

// The update fold's live-source filter runs inside FoldObservationIntoTwin (store SQL, P4.19);
// here the store reports the outcome and the caller must act on it.
func TestDedupUpdateFoldUsesOnlyLiveUpdatedSources(t *testing.T) {
	c := newUpdateCtx(0.97, obs("Uzbek content on YouTube is described as very rich.", 0.98, twinID))
	c.llm.content = []any{DedupDecision{Action: "merge", Text: "merged text"}}
	if !c.reconcile(t) || len(c.folds.deletes) != 1 {
		t.Fatal("a fold with live sources deletes the updated row")
	}
}

func TestDedupUpdateAllUpdatedSourcesDeletedSkipsFoldAndDelete(t *testing.T) {
	c := newUpdateCtx(0.97, obs("Uzbek content on YouTube is described as very rich.", 0.98, twinID))
	c.folds.updateLive = false
	c.llm.content = []any{DedupDecision{Action: "merge", Text: "merged text"}}
	if c.reconcile(t) || len(c.folds.deletes) != 0 {
		t.Fatal("no live sources: no delete")
	}
}

type fakePrepareStore struct{}

func (fakePrepareStore) CountObservationsWithTags(context.Context, *tx.Conn, string, []string) (int64, error) {
	return 0, nil
}

func (fakePrepareStore) LiveSourceIDs(_ context.Context, _ *tx.Conn, _ string, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

type recallCall struct {
	query string
	vec   []float64
}

func batchPass(threshold float64, pool []*recall.RetrievalResult, result *BatchLLMResult) (*Pass, *fakeEmbed, *[]recallCall) {
	emb := &fakeEmbed{}
	var mu sync.Mutex
	var calls []recallCall
	facts := make([]pipeline.Fact, len(pool))
	for i, o := range pool {
		facts[i] = pipeline.Fact{RetrievalResult: o}
	}
	p, _ := probe()
	pass := &Pass{BankID: "bank1", Config: dedupConfig(threshold), LLM: &fakeLLM{}, DedupLLM: &fakeLLM{}, Embed: emb, Probe: p,
		Store:   fakePrepareStore{},
		Acquire: func(context.Context) (*tx.Conn, func(), error) { return nil, func() {}, nil },
		Recall: func(_ context.Context, r pipeline.Request) (*pipeline.Result, error) {
			mu.Lock()
			calls = append(calls, recallCall{r.Query, r.QueryEmbedding})
			mu.Unlock()
			return &pipeline.Result{Facts: facts}, nil
		},
		consolidate: func(context.Context, *Batcher, []BatchMemory) (*BatchLLMResult, error) { return result, nil },
	}
	return pass, emb, &calls
}

func emptyResult() *BatchLLMResult {
	return &BatchLLMResult{Creates: []*core.CreateAction{}, Updates: []*core.UpdateAction{}, Deletes: []core.DeleteAction{}, Skips: []core.SkipAction{}}
}

func TestProcessBatchCreatesWhenDedupTargetVanished(t *testing.T) {
	r := emptyResult()
	r.Creates = []*core.CreateAction{{Text: "Uzbek YouTube content is very rich.", SourceFactIDs: []string{"m1"}}}
	pass, _, _ := batchPass(0.97, nil, r)
	out, err := pass.Prepare(context.Background(), []Memory{{ID: "m1", Text: "Uzbek YouTube content is very rich."}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Creates) != 1 || out.Creates[0].Text != "Uzbek YouTube content is very rich." ||
		!reflect.DeepEqual(out.Creates[0].SourceMemoryIDs, []string{"m1"}) || out.Creates[0].Dedup == nil || out.Creates[0].Dedup.ShouldMerge {
		t.Fatalf("creates %+v", out.Creates)
	}
}

func TestProcessBatchEmbedsAllActionsInOneCall(t *testing.T) {
	r := emptyResult()
	r.Updates = []*core.UpdateAction{
		{ObservationID: "o1", Text: "Updated.", SourceFactIDs: []string{"m0"}},
		{ObservationID: "o1", Text: "  ", SourceFactIDs: []string{"m1"}},
	}
	r.Creates = []*core.CreateAction{
		{Text: "First new.", SourceFactIDs: []string{"m1"}},
		{Text: "Second new.", SourceFactIDs: []string{"m2"}},
		{Text: "Updated.", SourceFactIDs: []string{"m2"}},
		{Text: "", SourceFactIDs: []string{"m2"}},
	}
	pass, emb, _ := batchPass(1.0, []*recall.RetrievalResult{obs("Old observation.", 0.5, "o1")}, r)
	mems := []Memory{{ID: "m0", Text: "fact 0"}, {ID: "m1", Text: "fact 1"}, {ID: "m2", Text: "fact 2"}}
	out, err := pass.Prepare(context.Background(), mems, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(emb.calls) != 2 || !reflect.DeepEqual(emb.calls[1].texts, []string{"Updated.", "First new.", "Second new."}) {
		t.Fatalf("embed calls %+v", emb.calls)
	}
	if len(out.Updates) != 1 || out.Updates[0].Embedding != "[0.0]" {
		t.Fatalf("updates %+v", out.Updates)
	}
	if len(out.Creates) != 2 || out.Creates[0].Embedding != "[1.0]" || out.Creates[1].Embedding != "[2.0]" {
		t.Fatalf("creates %+v", out.Creates)
	}
}

func TestProcessBatchEmbedsRecallQueriesInOneCall(t *testing.T) {
	pass, emb, calls := batchPass(1.0, nil, emptyResult())
	mems := []Memory{{ID: "m0", Text: "fact 0"}, {ID: "m1", Text: "fact 1"}, {ID: "m2", Text: "fact 2"}}
	if _, err := pass.Prepare(context.Background(), mems, nil); err != nil {
		t.Fatal(err)
	}
	if len(emb.calls) != 1 || !reflect.DeepEqual(emb.calls[0].texts, []string{"fact 0", "fact 1", "fact 2"}) || emb.calls[0].typ != embeddings.Query {
		t.Fatalf("embed calls %+v", emb.calls)
	}
	got := map[string][]float64{}
	for _, c := range *calls {
		got[c.query] = c.vec
	}
	want := map[string][]float64{"fact 0": {0}, "fact 1": {1}, "fact 2": {2}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("recall vectors %v", got)
	}
}

// TestDedupProbeSkipsKeywordArmAndMatchesTheScopeExactly ports test_dedup_probe_skips_keyword_arm
// (08ee81773) and the dedup half of #7546 (9965684c9): both probes read the dense arm only, over
// observations of exactly the fact's scope.
func TestDedupProbeSkipsKeywordArmAndMatchesTheScopeExactly(t *testing.T) {
	create := newCreateCtx(0.97)
	p, cq := probe()
	create.d.Probe = p
	create.reconcile(t)
	update := newUpdateCtx(0.97)
	p, uq := probe()
	update.d.Probe = p
	update.reconcile(t)
	for name, qs := range map[string][]recall.UnifiedQuery{"create": *cq, "update": *uq} {
		if len(qs) != 1 || qs[0].EnableTextSearch || qs[0].TagsMatch != tags.Exact {
			t.Errorf("%s probe: %+v", name, qs)
		}
	}
	if _, err := create.d.Adjudicate(context.Background(), "untagged", "", nil, ""); err != nil {
		t.Fatal(err)
	}
	if q := (*cq)[1]; q.TagsMatch != tags.Exact || len(q.Tags) != 0 {
		t.Errorf("untagged probe: %+v", q.Filter)
	}
}

func (fakePrepareStore) RecordConsolidationOutage(context.Context, *tx.Conn, string, string, time.Time, time.Duration) (int, error) {
	return 1, nil
}
