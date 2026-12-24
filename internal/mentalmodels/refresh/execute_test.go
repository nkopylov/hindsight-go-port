package refresh

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/doc"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	rt "github.com/nkopylov/hindsight-go-port/internal/mentalmodels/refreshtypes"
	"github.com/nkopylov/hindsight-go-port/internal/prompts/delta"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
	pgstore "github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

const (
	u1 = "3f2c1a9e-8b7d-4c6e-9a1b-2d3e4f5a6b7c"
	u2 = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	u3 = "11111111-2222-4333-8444-555555555555"

	plainDoc = "## Prefs\n\nUses tabs."
	citedDoc = "## Prefs\n\nUses tabs [" + u1 + "].\n\nLikes Go [" + u2 + "]."
	newText  = "## Prefs\n\nLikes Rust."

	appendOK     = `{"operations": [{"op": "append_block", "section_id": "prefs", "text": "Likes Rust [` + u3 + `]."}]}`
	appendGone   = `{"operations": [{"op": "append_block", "section_id": "gone", "text": "x"}]}`
	noOps        = `{"operations": []}`
	halfSkipped  = `{"operations": [{"op": "append_block", "section_id": "prefs", "text": "Likes Rust."}, {"op": "remove_block", "section_id": "prefs", "block_id": "bnothere0"}]}`
	notJSON      = `not json at all`
	deltaScope   = "mental_model_delta_ops"
	retractScope = "mental_model_retraction_ops"
)

var (
	t0      = time.Date(2026, 3, 7, 12, 0, 0, 0, time.UTC)
	seenAt  = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	refAt   = time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)
	newest  = time.Date(2026, 3, 6, 18, 30, 0, 0, time.UTC)
	errDown = &llm.StatusError{Status: 503, Class: "InternalServerError", Msg: "upstream down"}
	errBad  = &llm.StatusError{Status: 400, Class: "BadRequestError", Msg: "bad request"}
)

type fakeStore struct {
	tracking   *TrackingRow
	live       map[string]bool
	pending    int64
	cutoffNil  bool
	current    *time.Time
	newest     *time.Time
	floor      *time.Time
	siblings   int64
	memories   []pgstore.StoredMemory
	calls      []string
	newestSeen []NewestQuery
}

func (s *fakeStore) TrackingRow(context.Context, string, string) (*TrackingRow, error) {
	s.calls = append(s.calls, "tracking")
	return s.tracking, nil
}

func (s *fakeStore) LiveMemoryIDs(_ context.Context, _ string, ids []string) (map[string]bool, error) {
	s.calls = append(s.calls, "live:"+strings.Join(ids, ","))
	return s.live, nil
}

func (s *fakeStore) PendingConsolidation(context.Context, string) (int64, error) {
	s.calls = append(s.calls, "pending")
	return s.pending, nil
}

func (s *fakeStore) RefreshCutoff(context.Context, string, string) (*time.Time, error) {
	s.calls = append(s.calls, "cutoff")
	if s.cutoffNil {
		return nil, nil
	}
	return &t0, nil
}

func (s *fakeStore) CurrentMemorySeenAt(context.Context, string, string) (*time.Time, error) {
	s.calls = append(s.calls, "current")
	return s.current, nil
}

func (s *fakeStore) OpenWritesFloor(context.Context) *time.Time {
	s.calls = append(s.calls, "floor")
	return s.floor
}

func (s *fakeStore) NewestMemoryUpdatedAt(_ context.Context, _ string, q NewestQuery) (*time.Time, error) {
	s.calls = append(s.calls, "newest")
	s.newestSeen = append(s.newestSeen, q)
	return s.newest, nil
}

func (s *fakeStore) MemoriesUpdatedBetween(_ context.Context, _ string, _ NewestQuery, limit int) ([]pgstore.StoredMemory, error) {
	s.calls = append(s.calls, "listed")
	return s.memories[:min(limit, len(s.memories))], nil
}

func (s *fakeStore) CountSiblingDocuments(context.Context, string, rt.Scope) (int64, error) {
	s.calls = append(s.calls, "siblings")
	return s.siblings, nil
}

type fakeReflect struct {
	result *reflect.ReflectResult
	err    error
	reqs   []reflect.Request
	// during runs inside the call, as an edit made while the LLM answers.
	during func()
}

func (f *fakeReflect) Reflect(_ context.Context, req reflect.Request) (*reflect.ReflectResult, error) {
	f.reqs = append(f.reqs, req)
	if f.during != nil {
		f.during()
	}
	return f.result, f.err
}

// fakeLLM answers each scope from its queue, repeating the last answer; an error answer is returned as the error.
type fakeLLM struct {
	replies map[string][]any
	reqs    []llm.Request
}

func (f *fakeLLM) Call(_ context.Context, r llm.Request) (llm.Result, error) {
	n := 0
	for _, q := range f.reqs {
		if q.Scope == r.Scope {
			n++
		}
	}
	f.reqs = append(f.reqs, r)
	q := f.replies[r.Scope]
	if len(q) == 0 {
		return llm.Result{}, errors.New("no reply scripted for " + r.Scope)
	}
	a := q[min(n, len(q)-1)]
	if err, ok := a.(error); ok {
		return llm.Result{}, err
	}
	return llm.Result{Content: a}, nil
}

func (f *fakeLLM) scopes() []string {
	var out []string
	for _, r := range f.reqs {
		out = append(out, r.Scope)
	}
	return out
}

type scenario struct {
	mm        Model
	params    Params
	store     *fakeStore
	reflect   *fakeReflect
	llm       *fakeLLM
	enableObs bool
	bankTZ    string
	opLLMErr  error
	gate      *Gate
	gateOff   bool
	ctx       context.Context
}

func str(s string) *string { return &s }

func memoryTrace(ids ...string) []reflect.ToolCall {
	mems := []any{}
	for _, id := range ids {
		m := pyjson.NewOrderedMap()
		m.Set("id", id)
		m.Set("text", "fact "+id)
		m.Set("fact_type", "world")
		mems = append(mems, m)
	}
	out := pyjson.NewOrderedMap()
	out.Set("memories", mems)
	in := pyjson.NewOrderedMap()
	in.Set("query", "dan")
	return []reflect.ToolCall{{Tool: "recall", Input: in, Output: out, DurationMS: 12, Iteration: 1}}
}

func reflected(text string, factIDs ...string) *reflect.ReflectResult {
	r := &reflect.ReflectResult{Text: text, ToolTrace: memoryTrace(factIDs...),
		LLMTrace: []reflect.LLMCall{{Scope: "agent_1", DurationMS: 7}}, Usage: llm.TokenUsage{InputTokens: 10, TotalTokens: 10}}
	for _, id := range factIDs {
		r.BasedOn.World = append(r.BasedOn.World, reflect.Fact{ID: id, Text: "fact " + id, FactType: "world"})
	}
	return r
}

func storedBasedOn() *pyjson.OrderedMap {
	world := []any{}
	for _, id := range []string{u1, u2} {
		f := pyjson.NewOrderedMap()
		f.Set("id", id)
		f.Set("text", "cited "+id)
		f.Set("type", "world")
		f.Set("context", nil)
		world = append(world, f)
	}
	b := pyjson.NewOrderedMap()
	b.Set("world", world)
	rr := pyjson.NewOrderedMap()
	rr.Set("text", "old")
	rr.Set("based_on", b)
	return rr
}

func trigger(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

// fullBase is a full refresh with memories in scope and a reflect that writes new content.
func fullBase() *scenario {
	return &scenario{
		mm: Model{ID: "mm-1", Name: "Dan", SourceQuery: "What does Dan like?", Content: str(plainDoc),
			LastMemorySeenAt: &seenAt, LastRefreshedAt: &refAt},
		params:  Params{BankID: "b"},
		store:   &fakeStore{newest: &newest, current: &seenAt},
		reflect: &fakeReflect{result: reflected(newText, u3)},
		llm:     &fakeLLM{replies: map[string][]any{deltaScope: {appendOK}, retractScope: {noOps}}},
	}
}

// deltaBase is a delta refresh with an unchanged source query and one new fact.
func deltaBase() *scenario {
	s := fullBase()
	s.mm.Trigger = trigger("mode", "delta")
	s.store.tracking = &TrackingRow{LastRefreshedSourceQuery: str("What does Dan like?")}
	return s
}

// retractBase is a delta refresh over a document citing u1 and u2, of which only u2 still exists.
func retractBase() *scenario {
	s := deltaBase()
	s.mm.Content = str(citedDoc)
	s.mm.ReflectResponse = storedBasedOn()
	s.store.live = map[string]bool{u2: true}
	return s
}

func (s *scenario) run(t *testing.T) (*Run, error) {
	t.Helper()
	enc, err := tokenizer.Get("o200k_base")
	if err != nil {
		t.Fatal(err)
	}
	deps := Deps{
		Store:   s.store,
		Reflect: s.reflect,
		Gate:    s.gate,
		BankConfig: func(context.Context, string) (BankConfig, error) {
			return BankConfig{EnableObservations: s.enableObs, Timezone: s.bankTZ, GateDelta: !s.gateOff}, nil
		},
		OpLLM: func(context.Context) (doc.Caller, error) {
			if s.opLLMErr != nil {
				return nil, s.opLLMErr
			}
			return s.llm, nil
		},
		Monotonic: clock.NewFixed(t0),
		Encoding:  enc,
	}
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return ExecuteRefresh(ctx, deps, s.mm, s.params)
}

type want struct {
	outcome   rt.RefreshOutcome
	effective rt.RefreshMode
	fallback  rt.ModeFallbackReason
	err       func(error) bool
	nilRun    bool
	check     func(t *testing.T, s *scenario, r *Run)
}

func fb(r rt.ModeFallbackReason) rt.ModeFallbackReason { return r }

func hasWarning(t *testing.T, r *Run, sub string) {
	t.Helper()
	for _, w := range r.Warnings {
		if strings.Contains(w, sub) {
			return
		}
	}
	t.Fatalf("no warning containing %q in %q", sub, r.Warnings)
}

func payloadHas(t *testing.T, r *Run, key string, v any) {
	t.Helper()
	got, ok := r.ReflectResponse.Get(key)
	if !ok {
		t.Fatalf("reflect_response has no %q: %v", key, r.ReflectResponse.Keys())
	}
	if v != nil && got != v {
		t.Fatalf("reflect_response[%q] = %v, want %v", key, got, v)
	}
}

func payloadLacks(t *testing.T, r *Run, key string) {
	t.Helper()
	if _, ok := r.ReflectResponse.Get(key); ok {
		t.Fatalf("reflect_response has %q", key)
	}
}

func basedOnIDs(r *Run) []string {
	var out []string
	b, _ := r.ReflectResponse.Get("based_on")
	for _, v := range b.(*pyjson.OrderedMap).All() {
		for _, f := range v.([]any) {
			id, _ := f.(*pyjson.OrderedMap).Get("id")
			out = append(out, id.(string))
		}
	}
	return out
}

func noReflect(t *testing.T, s *scenario) {
	t.Helper()
	if len(s.reflect.reqs) != 0 {
		t.Fatalf("reflect ran %d times", len(s.reflect.reqs))
	}
}

func calledStore(s *scenario, call string) bool {
	return slices.ContainsFunc(s.store.calls, func(c string) bool { return strings.HasPrefix(c, call) })
}

func TestOutcomeTable(t *testing.T) {
	rows := []struct {
		name  string
		setup func() *scenario
		want  want
	}{
		{"full/written", fullBase, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull,
			check: func(t *testing.T, s *scenario, r *Run) {
				if r.FinalContent != "## Prefs\n\nLikes Rust.\n" || r.FinalStructured == nil || r.CandidateContent != newText {
					t.Fatalf("%q %v", r.FinalContent, r.FinalStructured)
				}
				q := s.reflect.reqs[0]
				if q.Budget != "mid" || q.MaxTokens != 4096 || !q.AnswerAsDocument || q.CreatedAfter != nil || *q.CreatedBefore != t0 ||
					*q.ObservationsMaxTokens != 5000 || !*q.ObservationsIncludeEntities || *q.MentalModelsSearchMaxTokens != 1 ||
					q.OperationLabel != "refresh_mental_model" || !slices.Equal(q.ExcludeMentalModelIDs, []string{"mm-1"}) {
					t.Fatalf("%+v", q)
				}
				if calledStore(s, "tracking") || calledStore(s, "siblings") || len(s.llm.reqs) != 0 {
					t.Fatal(s.store.calls, s.llm.scopes())
				}
				if r.ProcessedWatermark == nil || !r.ProcessedWatermark.Equal(newest) || r.Window.Watermark != r.ProcessedWatermark {
					t.Fatal(r.ProcessedWatermark)
				}
				if c, _ := r.Facts.Used.Get("world"); c != int64(1) || len(r.Warnings) != 0 || len(r.ToolCalls) != 1 || r.ToolCalls[0].UpdatedAt != nil {
					t.Fatal(r.Facts, r.Warnings, r.ToolCalls)
				}
				payloadLacks(t, r, "delta_applied")
				payloadLacks(t, r, "reflect_skipped")
			}}},
		{"full/unchanged", func() *scenario {
			s := fullBase()
			s.reflect.result = reflected("## Prefs\n\n\n\nUses tabs.\n\n", u3)
			return s
		}, want{outcome: rt.OutcomeContentUnchanged, effective: rt.ModeFull}},
		{"full/unchanged-via-agent-document", func() *scenario {
			s := fullBase()
			d := doc.SplitMarkdown(plainDoc)
			s.reflect.result = reflected("something else entirely", u3)
			s.reflect.result.Document = &d
			return s
		}, want{outcome: rt.OutcomeContentUnchanged, effective: rt.ModeFull,
			check: func(t *testing.T, _ *scenario, r *Run) {
				if r.FinalContent != plainDoc+"\n" || r.CandidateContent != "something else entirely" {
					t.Fatalf("%q", r.FinalContent)
				}
			}}},
		{"full/empty-text-with-document-is-empty-candidate", func() *scenario {
			s := fullBase()
			d := doc.SplitMarkdown(newText)
			s.reflect.result = reflected("", u3)
			s.reflect.result.Document = &d
			return s
		}, want{outcome: rt.OutcomeRefreshFailedEmptyCandidate, effective: rt.ModeFull,
			check: func(t *testing.T, _ *scenario, r *Run) { hasWarning(t, r, "The refresh produced empty content") }}},
		{"full/whitespace-candidate", func() *scenario {
			s := fullBase()
			s.reflect.result = reflected(" \n\t ", u3)
			return s
		}, want{outcome: rt.OutcomeRefreshFailedEmptyCandidate, effective: rt.ModeFull,
			check: func(t *testing.T, _ *scenario, r *Run) {
				if r.FinalStructured != nil || r.FinalContent != " \n\t " {
					t.Fatalf("%q", r.FinalContent)
				}
			}}},
		{"full/no-sources-no-siblings", func() *scenario {
			s := fullBase()
			s.store.newest = nil
			s.mm.LastMemorySeenAt = nil
			return s
		}, want{outcome: rt.OutcomeContentPreservedNoNewFacts, effective: rt.ModeFull,
			check: func(t *testing.T, s *scenario, r *Run) {
				noReflect(t, s)
				payloadHas(t, r, "reflect_skipped", "no_sources_in_scope")
				hasWarning(t, r, "Nothing in this document's scope was readable")
				if r.FinalContent != plainDoc || r.ProcessedWatermark != nil || !calledStore(s, "siblings") || r.Facts.Retrieved.Len() != 0 {
					t.Fatal(r.FinalContent, s.store.calls)
				}
			}}},
		{"full/siblings-are-a-source", func() *scenario {
			s := fullBase()
			s.store.newest = nil
			s.mm.LastMemorySeenAt = nil
			s.store.siblings = 2
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull,
			check: func(t *testing.T, s *scenario, r *Run) {
				if len(s.reflect.reqs) != 1 {
					t.Fatal("reflect did not run")
				}
				payloadLacks(t, r, "reflect_skipped")
			}}},
		{"full/siblings-not-asked-after-memories-were-read", func() *scenario {
			s := fullBase()
			s.store.newest = nil
			s.store.siblings = 2
			return s
		}, want{outcome: rt.OutcomeContentPreservedNoNewFacts, effective: rt.ModeFull,
			check: func(t *testing.T, s *scenario, _ *Run) {
				noReflect(t, s)
				if calledStore(s, "siblings") {
					t.Fatal(s.store.calls)
				}
			}}},
		{"full/exclude-mental-models-skips-siblings", func() *scenario {
			s := fullBase()
			s.store.newest = nil
			s.mm.LastMemorySeenAt = nil
			s.store.siblings = 5
			s.mm.Trigger = trigger("exclude_mental_models", true)
			return s
		}, want{outcome: rt.OutcomeContentPreservedNoNewFacts, effective: rt.ModeFull,
			check: func(t *testing.T, s *scenario, r *Run) {
				if calledStore(s, "siblings") || !r.Scope.ExcludeMentalModels {
					t.Fatal(s.store.calls)
				}
			}}},
		{"full/empty-page-siblings-source", func() *scenario {
			s := fullBase()
			s.mm.Content = str("")
			s.store.newest = nil
			s.store.siblings = 1
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull}},
		{"full/placeholder-is-not-content", func() *scenario {
			s := fullBase()
			s.mm.Content = str(LegacyPendingPlaceholder)
			s.store.newest = nil
			s.store.siblings = 1
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull,
			check: func(t *testing.T, s *scenario, _ *Run) {
				if !calledStore(s, "siblings") {
					t.Fatal(s.store.calls)
				}
			}}},
		{"full/retrieval-empty-warning", func() *scenario {
			s := fullBase()
			s.reflect.result = reflected(newText)
			s.reflect.result.ToolTrace = nil
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull,
			check: func(t *testing.T, _ *scenario, r *Run) { hasWarning(t, r, "Retrieval returned no facts at all") }}},
		{"full/used-none-warning", func() *scenario {
			s := fullBase()
			s.reflect.result = reflected(newText)
			s.reflect.result.ToolTrace = memoryTrace(u3, u2)
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull,
			check: func(t *testing.T, _ *scenario, r *Run) {
				hasWarning(t, r, "Retrieval returned 2 fact(s) but the reflect agent used none of them")
			}}},
		{"full/reflect-error-propagates", func() *scenario {
			s := fullBase()
			s.reflect.err = &reflect.ToolExecutionError{Msg: "Reflect tool 'recall' failed"}
			return s
		}, want{err: func(err error) bool { var e *reflect.ToolExecutionError; return errors.As(err, &e) }}},
		{"full/row-gone-at-cutoff", func() *scenario {
			s := fullBase()
			s.store.cutoffNil = true
			return s
		}, want{nilRun: true, check: func(t *testing.T, s *scenario, _ *Run) { noReflect(t, s) }}},
		{"full/forced-over-delta-trigger", func() *scenario {
			s := deltaBase()
			s.params.Mode = rt.ModeFull
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull,
			check: func(t *testing.T, s *scenario, r *Run) {
				if r.RequestedMode != rt.ModeFull || calledStore(s, "tracking") {
					t.Fatal(r.RequestedMode, s.store.calls)
				}
			}}},
		{"full/bad-budget", func() *scenario {
			s := fullBase()
			s.mm.Trigger = trigger("budget", "huge")
			return s
		}, want{err: func(err error) bool {
			var e *pyval.Exception
			return errors.As(err, &e) && e.Class == "ValueError" && e.Msg == "'huge' is not a valid Budget"
		}}},
		{"full/trigger-options-and-feedback", func() *scenario {
			s := fullBase()
			s.mm.Trigger = trigger("budget", "high", "fact_types", []any{"world"}, "exclude_mental_model_ids", []any{"z", "a", "mm-1"},
				"reflect_search_observations_max_tokens", int64(0), "reflect_search_observations_include_entities", false,
				"recall_max_tokens", int64(900), "include_chunks", true)
			s.mm.MaxTokens = new(int)
			*s.mm.MaxTokens = 700
			s.params.RejectionFeedback = "- too long"
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull,
			check: func(t *testing.T, s *scenario, r *Run) {
				q := s.reflect.reqs[0]
				if q.Budget != "high" || q.MaxTokens != 700 || *q.ObservationsMaxTokens != 0 || *q.ObservationsIncludeEntities ||
					*q.RecallMaxTokens != 900 || !*q.RecallIncludeChunks || !slices.Equal(q.FactTypes, []string{"world"}) ||
					!slices.Equal(q.ExcludeMentalModelIDs, []string{"a", "mm-1", "z"}) || !slices.Equal(r.Scope.ExcludeMentalModelIDs, q.ExcludeMentalModelIDs) {
					t.Fatalf("%+v", q)
				}
				if !strings.HasSuffix(*q.Context, "\n\nEarlier drafts of this page were rejected by the page's publication rules:\n- too long\nWrite a new version that fixes all of this.") {
					t.Fatalf("%q", *q.Context)
				}
				if !slices.Equal(s.store.newestSeen[0].FactTypes, []string{"world"}) {
					t.Fatal(s.store.newestSeen)
				}
			}}},
		{"full/model-tags-scope-all-strict", func() *scenario {
			s := fullBase()
			s.mm.Tags = []string{"user:dan"}
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull,
			check: func(t *testing.T, s *scenario, r *Run) {
				if r.Scope.TagsMatch != "all_strict" || s.reflect.reqs[0].TagsMatch != "all_strict" || s.store.newestSeen[0].TagsMatch != "all_strict" {
					t.Fatal(r.Scope)
				}
			}}},

		{"delta/no-baseline-empty", func() *scenario {
			s := deltaBase()
			s.mm.Content = str("")
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull, fallback: fb(rt.FallbackNoBaselineContent),
			check: func(t *testing.T, s *scenario, r *Run) {
				if r.RequestedMode != rt.ModeDelta || calledStore(s, "tracking") || r.Window.CreatedAfter != nil {
					t.Fatal(s.store.calls)
				}
			}}},
		{"delta/no-baseline-placeholder", func() *scenario {
			s := deltaBase()
			s.mm.Content = str("  " + LegacyPendingPlaceholder + "\n")
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull, fallback: fb(rt.FallbackNoBaselineContent)}},
		{"delta/source-query-changed", func() *scenario {
			s := deltaBase()
			s.store.tracking.LastRefreshedSourceQuery = str("What did Dan like?")
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull, fallback: fb(rt.FallbackSourceQueryChanged),
			check: func(t *testing.T, s *scenario, r *Run) {
				if r.Window.CreatedAfter != nil || s.reflect.reqs[0].CreatedAfter != nil || len(s.llm.reqs) != 0 {
					t.Fatal(r.Window)
				}
			}}},
		{"delta/applied-first-time-no-tracking-row", func() *scenario {
			s := deltaBase()
			s.store.tracking = nil
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeDelta}},
		{"delta/applied", deltaBase, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeDelta,
			check: func(t *testing.T, s *scenario, r *Run) {
				if r.FinalContent != "## Prefs\n\nUses tabs.\n\nLikes Rust ["+u3+"].\n" || r.CandidateContent != newText {
					t.Fatalf("%q", r.FinalContent)
				}
				if !r.Window.CreatedAfter.Equal(seenAt) || !s.reflect.reqs[0].CreatedAfter.Equal(seenAt) || !s.store.newestSeen[0].Since.Equal(seenAt) {
					t.Fatal(r.Window)
				}
				if !slices.Equal(s.llm.scopes(), []string{deltaScope}) || r.DeltaOperations == nil || len(r.DeltaOperations.Applied) != 1 {
					t.Fatal(s.llm.scopes(), r.DeltaOperations)
				}
				payloadHas(t, r, "delta_applied", true)
				payloadHas(t, r, "document_budget", int64(2048))
				payloadHas(t, r, "document_tokens", nil)
				payloadHas(t, r, "delta_operations_applied", nil)
				payloadLacks(t, r, "delta_skipped_reason")
				if r.ToolCalls[0].UpdatedAt == nil || !r.ToolCalls[0].UpdatedAt.Equal(seenAt) || r.Retraction != nil {
					t.Fatal(r.ToolCalls[0])
				}
				req := s.llm.reqs[0]
				if req.Messages[0].Content != delta.StructuredDeltaSystemPrompt || !strings.Contains(req.Messages[1].Content, "["+"world:"+u3+"] fact "+u3) {
					t.Fatalf("%q", req.Messages[1].Content)
				}
			}}},
		{"delta/window-opens-at-last-refresh", func() *scenario {
			s := deltaBase()
			s.mm.LastMemorySeenAt = nil
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeDelta,
			check: func(t *testing.T, _ *scenario, r *Run) {
				if !r.Window.CreatedAfter.Equal(refAt) {
					t.Fatal(r.Window)
				}
			}}},
		{"delta/zero-ops-unchanged", func() *scenario {
			s := deltaBase()
			s.llm.replies[deltaScope] = []any{noOps}
			return s
		}, want{outcome: rt.OutcomeContentUnchanged, effective: rt.ModeDelta,
			check: func(t *testing.T, _ *scenario, r *Run) { payloadHas(t, r, "delta_applied", true) }}},
		{"delta/all-ops-skipped", func() *scenario {
			s := deltaBase()
			s.llm.replies[deltaScope] = []any{appendGone}
			return s
		}, want{outcome: rt.OutcomeRefreshFailedDeltaNotApplied, effective: rt.ModeFull, fallback: fb(rt.FallbackDeltaOpsAllSkipped),
			check: func(t *testing.T, s *scenario, r *Run) {
				hasWarning(t, r, "Delta operations were not applied (delta_ops_all_skipped)")
				hasWarning(t, r, "created after 2026-03-01T09:00:00+00:00")
				payloadHas(t, r, "delta_applied", false)
				payloadHas(t, r, "delta_operations_skipped", nil)
				if len(s.llm.reqs) != 2 || r.FinalStructured != nil || len(r.DeltaOperations.Skipped) != 1 {
					t.Fatal(len(s.llm.reqs), r.DeltaOperations)
				}
				if DeltaFailureReason(r.ModeFallbackReason) != rt.FailureDeltaOpsAllSkipped {
					t.Fatal()
				}
			}}},
		{"delta/ops-failed-unparseable", func() *scenario {
			s := deltaBase()
			s.llm.replies[deltaScope] = []any{notJSON}
			return s
		}, want{outcome: rt.OutcomeRefreshFailedDeltaNotApplied, effective: rt.ModeFull, fallback: fb(rt.FallbackDeltaOpsFailed),
			check: func(t *testing.T, _ *scenario, r *Run) {
				payloadLacks(t, r, "delta_operations_applied")
				if r.DeltaOperations != nil {
					t.Fatal(r.DeltaOperations)
				}
			}}},
		{"delta/ops-failed-permanent-error", func() *scenario {
			s := deltaBase()
			s.llm.replies[deltaScope] = []any{errBad}
			return s
		}, want{outcome: rt.OutcomeRefreshFailedDeltaNotApplied, effective: rt.ModeFull, fallback: fb(rt.FallbackDeltaOpsFailed)}},
		{"delta/transient-error-escapes", func() *scenario {
			s := deltaBase()
			s.llm.replies[deltaScope] = []any{errDown}
			return s
		}, want{err: func(err error) bool { return errors.Is(err, errDown) }}},
		{"delta/rate-limit-escapes", func() *scenario {
			s := deltaBase()
			s.llm.replies[deltaScope] = []any{&llm.RateLimitResetError{Msg: "quota", RetryAt: t0}}
			return s
		}, want{err: func(err error) bool { var e *llm.RateLimitResetError; return errors.As(err, &e) }}},
		{"delta/op-llm-unavailable-escapes", func() *scenario {
			s := deltaBase()
			s.opLLMErr = errors.New("config resolution failed")
			return s
		}, want{err: func(err error) bool { return err != nil && err.Error() == "config resolution failed" }}},
		{"delta/no-window-failed-ops-write-candidate", func() *scenario {
			s := deltaBase()
			s.mm.LastMemorySeenAt, s.mm.LastRefreshedAt = nil, nil
			s.llm.replies[deltaScope] = []any{notJSON}
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull, fallback: fb(rt.FallbackDeltaOpsFailed),
			check: func(t *testing.T, _ *scenario, r *Run) {
				if r.FinalContent != "## Prefs\n\nLikes Rust.\n" || r.Window.CreatedAfter != nil {
					t.Fatalf("%q", r.FinalContent)
				}
			}}},
		{"delta/failed-ops-empty-candidate", func() *scenario {
			s := deltaBase()
			s.reflect.result = reflected("", u3)
			s.llm.replies[deltaScope] = []any{notJSON}
			return s
		}, want{outcome: rt.OutcomeRefreshFailedEmptyCandidate, effective: rt.ModeFull, fallback: fb(rt.FallbackDeltaOpsFailed)}},
		{"delta/no-new-facts", func() *scenario {
			s := deltaBase()
			s.reflect.result = reflected(newText)
			return s
		}, want{outcome: rt.OutcomeContentPreservedNoNewFacts, effective: rt.ModeDelta,
			check: func(t *testing.T, s *scenario, r *Run) {
				payloadHas(t, r, "delta_applied", false)
				payloadHas(t, r, "delta_skipped_reason", "no_new_facts")
				if len(s.llm.reqs) != 0 || r.FinalContent != plainDoc || r.FinalStructured != nil || r.DeltaOperations != nil {
					t.Fatal(s.llm.scopes(), r.FinalContent)
				}
			}}},
		{"delta/empty-window-no-sources", func() *scenario {
			s := deltaBase()
			s.store.newest = nil
			s.store.siblings = 3
			return s
		}, want{outcome: rt.OutcomeContentPreservedNoNewFacts, effective: rt.ModeDelta,
			check: func(t *testing.T, s *scenario, r *Run) {
				noReflect(t, s)
				payloadHas(t, r, "reflect_skipped", "no_sources_in_scope")
				payloadHas(t, r, "delta_skipped_reason", "no_new_facts")
				if calledStore(s, "siblings") || r.ProcessedWatermark != nil {
					t.Fatal(s.store.calls)
				}
			}}},
		{"delta/over-document-budget", func() *scenario {
			s := deltaBase()
			s.mm.MaxTokens = new(int)
			*s.mm.MaxTokens = 5
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeDelta,
			check: func(t *testing.T, s *scenario, r *Run) {
				hasWarning(t, r, "tokens, over its 5-token budget")
				payloadHas(t, r, "document_budget", int64(5))
				if s.reflect.reqs[0].MaxTokens != 5 || !strings.Contains(s.llm.reqs[0].Messages[1].Content, "2048") {
					t.Fatal(s.reflect.reqs[0].MaxTokens)
				}
			}}},
		{"delta/zero-max-tokens-uses-default-budget", func() *scenario {
			s := deltaBase()
			s.mm.MaxTokens = new(int)
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeDelta,
			check: func(t *testing.T, s *scenario, r *Run) {
				payloadHas(t, r, "document_budget", int64(2048))
				if s.reflect.reqs[0].MaxTokens != 0 {
					t.Fatal(s.reflect.reqs[0].MaxTokens)
				}
			}}},
		{"delta/partly-skipped", func() *scenario {
			s := deltaBase()
			s.llm.replies[deltaScope] = []any{halfSkipped}
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeDelta,
			check: func(t *testing.T, _ *scenario, r *Run) {
				hasWarning(t, r, "1 of 2 delta operation(s) were rejected")
			}}},
		{"delta/stored-structure-string-unreadable", func() *scenario {
			s := deltaBase()
			s.store.tracking.StructuredContent = "{bad"
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeDelta}},
		{"delta/stored-structure-is-baseline", func() *scenario {
			s := deltaBase()
			s.store.tracking.StructuredContent = `{"version": 2, "sections": [{"id": "likes", "heading": "Likes", "level": 2, "blocks": [{"id": "b1", "text": "Tea."}]}]}`
			s.llm.replies[deltaScope] = []any{`{"operations": [{"op": "append_block", "section_id": "likes", "text": "Rust."}]}`}
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeDelta,
			check: func(t *testing.T, _ *scenario, r *Run) {
				if r.FinalContent != "## Likes\n\nTea.\n\nRust.\n" {
					t.Fatalf("%q", r.FinalContent)
				}
			}}},
		{"delta/merges-previous-based-on", func() *scenario {
			s := deltaBase()
			s.mm.ReflectResponse = storedBasedOn()
			s.store.live = map[string]bool{u1: true, u2: true}
			s.reflect.result = reflected(newText, u3, u1)
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeDelta,
			check: func(t *testing.T, s *scenario, r *Run) {
				if got := basedOnIDs(r); !slices.Equal(got, []string{u3, u1, u2}) {
					t.Fatal(got)
				}
				if c, _ := r.Facts.Used.Get("world"); c != int64(2) || calledStore(s, "pending") {
					t.Fatal(r.Facts.Used, s.store.calls)
				}
			}}},

		{"retract/unsay-then-delta", retractBase, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeDelta,
			check: func(t *testing.T, s *scenario, r *Run) {
				if !slices.Equal(s.llm.scopes(), []string{retractScope, deltaScope}) {
					t.Fatal(s.llm.scopes())
				}
				if r.Retraction == nil || !r.Retraction.Applied || !slices.Equal(r.Retraction.FactIDs, []string{u1}) ||
					!slices.Equal(r.Retraction.FactTexts, []string{"cited " + u1}) || r.Retraction.DeferredReason != nil {
					t.Fatalf("%+v", r.Retraction)
				}
				if strings.Contains(r.FinalContent, u1) || !strings.Contains(r.FinalContent, "Likes Rust") {
					t.Fatalf("%q", r.FinalContent)
				}
				if got := basedOnIDs(r); !slices.Equal(got, []string{u3, u2}) {
					t.Fatal(got)
				}
				if !calledStore(s, "live:"+u1+","+u2) || !calledStore(s, "pending") {
					t.Fatal(s.store.calls)
				}
				if p := s.llm.reqs[0].Messages[1].Content; !strings.Contains(p, "- [world] cited "+u1) || !strings.Contains(p, "- [world] fact "+u3) {
					t.Fatalf("%q", p)
				}
			}}},
		{"retract/unsay-only-no-new-facts", func() *scenario {
			s := retractBase()
			s.reflect.result = reflected(newText)
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeDelta,
			check: func(t *testing.T, s *scenario, r *Run) {
				payloadHas(t, r, "delta_applied", true)
				payloadLacks(t, r, "delta_skipped_reason")
				payloadHas(t, r, "delta_operations_applied", nil)
				if r.FinalContent != "## Prefs\n\nUses tabs.\n\nLikes Go ["+u2+"].\n" || r.FinalStructured == nil {
					t.Fatalf("%q", r.FinalContent)
				}
				if got := basedOnIDs(r); !slices.Equal(got, []string{u2}) || !slices.Equal(s.llm.scopes(), []string{retractScope}) {
					t.Fatal(got)
				}
			}}},
		{"retract/unsay-noop-no-new-facts", func() *scenario {
			s := retractBase()
			s.mm.Content = str(plainDoc)
			s.reflect.result = reflected(newText)
			return s
		}, want{outcome: rt.OutcomeContentPreservedNoNewFacts, effective: rt.ModeDelta,
			check: func(t *testing.T, _ *scenario, r *Run) {
				payloadHas(t, r, "delta_skipped_reason", "no_new_facts")
				if got := basedOnIDs(r); !slices.Equal(got, []string{u2}) || !r.Retraction.Applied {
					t.Fatal(got, r.Retraction)
				}
			}}},
		{"retract/unsay-failed-warns-and-keeps-grounding", func() *scenario {
			s := retractBase()
			s.llm.replies[retractScope] = []any{errBad}
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeDelta,
			check: func(t *testing.T, _ *scenario, r *Run) {
				hasWarning(t, r, "1 fact(s) this document cites no longer exist, but the pass that removes them failed")
				if r.Retraction.Applied || !slices.Contains(basedOnIDs(r), u1) || !strings.Contains(r.FinalContent, u1) {
					t.Fatal(r.Retraction, basedOnIDs(r))
				}
			}}},
		{"retract/unsay-transient-error-is-swallowed", func() *scenario {
			s := retractBase()
			s.llm.replies[retractScope] = []any{errDown}
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeDelta,
			check: func(t *testing.T, _ *scenario, r *Run) { hasWarning(t, r, "the pass that removes them failed") }}},
		{"retract/unsay-cancelled-escapes", func() *scenario {
			s := retractBase()
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			s.ctx = ctx
			s.llm.replies[retractScope] = []any{context.Canceled}
			return s
		}, want{err: func(err error) bool { return errors.Is(err, context.Canceled) }}},
		{"retract/deferred-while-consolidation-pending", func() *scenario {
			s := retractBase()
			s.enableObs = true
			s.store.pending = 3
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeDelta,
			check: func(t *testing.T, s *scenario, r *Run) {
				hasWarning(t, r, "removing them was deferred: 3 fact(s) are still pending consolidation.")
				if r.Retraction.Applied || *r.Retraction.DeferredReason != "3 fact(s) are still pending consolidation" ||
					!slices.Equal(s.llm.scopes(), []string{deltaScope}) || !slices.Contains(basedOnIDs(r), u1) {
					t.Fatal(r.Retraction, s.llm.scopes())
				}
			}}},
		{"retract/pending-without-observations-not-deferred", func() *scenario {
			s := retractBase()
			s.store.pending = 3
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeDelta,
			check: func(t *testing.T, s *scenario, r *Run) {
				if !r.Retraction.Applied || !slices.Equal(s.llm.scopes(), []string{retractScope, deltaScope}) {
					t.Fatal(r.Retraction)
				}
			}}},
		{"retract/delta-failed-keeps-grounding", func() *scenario {
			s := retractBase()
			s.llm.replies[deltaScope] = []any{notJSON}
			return s
		}, want{outcome: rt.OutcomeRefreshFailedDeltaNotApplied, effective: rt.ModeFull, fallback: fb(rt.FallbackDeltaOpsFailed),
			check: func(t *testing.T, _ *scenario, r *Run) {
				if !r.Retraction.Applied || !slices.Contains(basedOnIDs(r), u1) || r.DeltaOperations == nil {
					t.Fatal(r.Retraction, basedOnIDs(r))
				}
				payloadHas(t, r, "delta_applied", false)
			}}},
		{"retract/grounding-gone-rebuild", func() *scenario {
			s := retractBase()
			s.store.live = map[string]bool{}
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull, fallback: fb(rt.FallbackGroundingGone),
			check: func(t *testing.T, s *scenario, r *Run) {
				hasWarning(t, r, "None of the 2 fact(s) this document cited exist any more, so it is rebuilt from what the bank holds now.")
				if r.Retraction != nil || r.Window.CreatedAfter != nil || len(s.llm.reqs) != 0 || !calledStore(s, "pending") {
					t.Fatal(r.Retraction, s.store.calls)
				}
				if got := basedOnIDs(r); !slices.Equal(got, []string{u3}) {
					t.Fatal(got)
				}
			}}},
		{"retract/grounding-gone-nothing-left-writes-empty", func() *scenario {
			s := retractBase()
			s.store.live = map[string]bool{}
			s.store.newest = nil
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull, fallback: fb(rt.FallbackGroundingGone),
			check: func(t *testing.T, s *scenario, r *Run) {
				noReflect(t, s)
				hasWarning(t, r, ", which is nothing in its scope: the document is emptied.")
				if r.FinalContent != "" || r.FinalStructured == nil || len(r.Warnings) != 1 {
					t.Fatalf("%q %q", r.FinalContent, r.Warnings)
				}
			}}},
		{"retract/grounding-gone-deferred-stays-delta", func() *scenario {
			s := retractBase()
			s.store.live = map[string]bool{}
			s.enableObs = true
			s.store.pending = 1
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeDelta,
			check: func(t *testing.T, _ *scenario, r *Run) {
				if r.Retraction == nil || len(r.Retraction.FactIDs) != 2 || r.Retraction.Applied {
					t.Fatal(r.Retraction)
				}
			}}},
		{"full/source-gone-empties-page", func() *scenario {
			s := retractBase()
			s.mm.Trigger = trigger("mode", "full", "refresh_after_consolidation", true)
			s.store.live = map[string]bool{}
			s.store.newest = nil
			s.reflect.result = reflected("")
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull,
			check: func(t *testing.T, s *scenario, r *Run) {
				noReflect(t, s)
				hasWarning(t, r, "None of the 2 fact(s) this document cited exist any more")
				if pyfmt.Strip(r.FinalContent) != "" || len(basedOnIDs(r)) != 0 || r.Retraction != nil || len(s.llm.reqs) != 0 {
					t.Fatalf("%q %v %v", r.FinalContent, basedOnIDs(r), r.Retraction)
				}
			}}},
		{"full/kept-page-keeps-what-it-cites", func() *scenario {
			s := retractBase()
			s.mm.Trigger = trigger("mode", "full", "fact_types", []any{"observation"}, "exclude_mental_models", true)
			s.store.live = map[string]bool{}
			s.store.newest = nil
			s.enableObs = true
			s.store.pending = 1
			return s
		}, want{outcome: rt.OutcomeContentPreservedNoNewFacts, effective: rt.ModeFull,
			check: func(t *testing.T, s *scenario, r *Run) {
				noReflect(t, s)
				if r.FinalContent != citedDoc || !slices.Equal(basedOnIDs(r), []string{u1, u2}) || r.Retraction != nil {
					t.Fatalf("%q %v %v", r.FinalContent, basedOnIDs(r), r.Retraction)
				}
			}}},
		{"full/kept-page-without-grounding-cites-nothing", func() *scenario {
			s := fullBase()
			s.store.newest = nil
			s.mm.Trigger = trigger("exclude_mental_models", true)
			return s
		}, want{outcome: rt.OutcomeContentPreservedNoNewFacts, effective: rt.ModeFull,
			check: func(t *testing.T, _ *scenario, r *Run) {
				if b := basedOnOf(r.ReflectResponse); b == nil || b.Len() != 0 {
					t.Fatal(b)
				}
			}}},
		{"full/partly-retracted-needs-no-unsay", func() *scenario {
			s := retractBase()
			s.mm.Trigger = trigger("mode", "full")
			s.enableObs = true
			s.store.pending = 1
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull,
			check: func(t *testing.T, s *scenario, r *Run) {
				if r.Retraction != nil || len(s.llm.reqs) != 0 || calledStore(s, "pending") || !calledStore(s, "live") {
					t.Fatal(r.Retraction, s.store.calls)
				}
				if got := basedOnIDs(r); !slices.Equal(got, []string{u3}) {
					t.Fatal(got)
				}
			}}},
		{"watermark/held-below-an-open-write", func() *scenario {
			s := fullBase()
			s.store.current = nil
			floor := newest.Add(-5 * time.Second)
			s.store.floor = &floor
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull,
			check: func(t *testing.T, s *scenario, r *Run) {
				want := newest.Add(-5*time.Second - time.Microsecond)
				if r.ProcessedWatermark == nil || !r.ProcessedWatermark.Equal(want) {
					t.Fatal(r.ProcessedWatermark)
				}
				if i, j := slices.Index(s.store.calls, "floor"), slices.Index(s.store.calls, "newest"); i < 0 || i > j {
					t.Fatal(s.store.calls)
				}
			}}},
		{"watermark/never-moves-backwards", func() *scenario {
			s := fullBase()
			floor := seenAt.Add(-time.Hour)
			s.store.floor = &floor
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeFull,
			check: func(t *testing.T, _ *scenario, r *Run) {
				if r.ProcessedWatermark == nil || !r.ProcessedWatermark.Equal(seenAt) {
					t.Fatal(r.ProcessedWatermark)
				}
			}}},
		{"delta/fact-dates-reach-the-edit-in-the-bank-zone", func() *scenario {
			s := deltaBase()
			s.bankTZ = "Asia/Shanghai"
			said := "2013-07-01T00:00:00+00:00"
			s.reflect.result.BasedOn.World[0].MentionedAt = &said
			return s
		}, want{outcome: rt.OutcomeContentWritten, effective: rt.ModeDelta,
			check: func(t *testing.T, s *scenario, r *Run) {
				user := s.llm.reqs[0].Messages[1].Content
				if !strings.Contains(user, "- [world:"+u3+"] (mentioned 2013-07-01 08:00) fact "+u3) {
					t.Fatal(user)
				}
				b := basedOnOf(r.ReflectResponse)
				f := listOf(b, "world")[0].(*pyjson.OrderedMap)
				if !slices.Equal(f.Keys(), []string{"id", "text", "type", "context", "occurred_start", "occurred_end", "mentioned_at"}) ||
					get(f, "mentioned_at") != "2013-07-01T00:00:00+00:00" || get(f, "occurred_start") != nil {
					t.Fatal(f.Keys())
				}
			}}},
	}
	if len(rows) < 40 {
		t.Fatalf("%d rows", len(rows))
	}
	seenOutcomes := map[rt.RefreshOutcome]bool{}
	seenFallbacks := map[rt.ModeFallbackReason]bool{}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			s := row.setup()
			r, err := s.run(t)
			switch {
			case row.want.err != nil:
				if !row.want.err(err) {
					t.Fatalf("error %v (%T)", err, err)
				}
				return
			case err != nil:
				t.Fatal(err)
			case row.want.nilRun:
				if r != nil {
					t.Fatalf("%+v", r)
				}
			default:
				if r.Outcome != row.want.outcome || r.EffectiveMode != row.want.effective {
					t.Fatalf("outcome %s/%s, want %s/%s; warnings %q", r.Outcome, r.EffectiveMode, row.want.outcome, row.want.effective, r.Warnings)
				}
				var got rt.ModeFallbackReason
				if r.ModeFallbackReason != nil {
					got = *r.ModeFallbackReason
				}
				if got != row.want.fallback {
					t.Fatalf("fallback %q, want %q", got, row.want.fallback)
				}
				if r.DurationMs != 0 || r.MentalModelID != "mm-1" || r.Name != "Dan" || r.SourceQuery != "What does Dan like?" {
					t.Fatalf("%+v", r)
				}
				seenOutcomes[r.Outcome] = true
				if r.ModeFallbackReason != nil {
					seenFallbacks[*r.ModeFallbackReason] = true
				}
			}
			if row.want.check != nil {
				row.want.check(t, s, r)
			}
		})
	}
	for _, o := range rt.RefreshOutcomes {
		if !seenOutcomes[o] {
			t.Errorf("no row reaches outcome %s", o)
		}
	}
	for _, f := range rt.ModeFallbackReasons {
		if !seenFallbacks[f] && f != rt.FallbackStructuredDocUnreadable {
			t.Errorf("no row reaches fallback %s", f)
		}
	}
}
