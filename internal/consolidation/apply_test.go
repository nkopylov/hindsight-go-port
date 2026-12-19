package consolidation

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/documents/history"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

var _ WriteStore = (*pg.Store)(nil)

// fakeWrites records the write transaction's calls; live nil reports every source as live.
type fakeWrites struct {
	*fakeFolds
	live      map[string]bool
	changed   []string
	tags      map[string][]string
	rewritten bool
	calls     []string
	inserted  []pg.NewObservation
	rewrites  [][]string
	history   []pg.ObservationHistorySnapshot
	stamped   []uuid.UUID
	stampedAt *time.Time
	requeued  []uuid.UUID
	memories  map[string]pg.StoredMemory
	lockedObs []string
}

func newWrites() *fakeWrites {
	return &fakeWrites{fakeFolds: newFolds(), rewritten: true, tags: map[string][]string{}, memories: map[string]pg.StoredMemory{}}
}

func (f *fakeWrites) FilterLiveSourceMemories(_ context.Context, _ *tx.Conn, _ string, ids []string) ([]string, error) {
	f.calls = append(f.calls, "filter_live")
	out := []string{}
	for _, id := range ids {
		if f.live == nil || f.live[id] {
			out = append(out, id)
		}
	}
	return out, nil
}

func (f *fakeWrites) LockConsolidationWriteSet(_ context.Context, _ *tx.Conn, _ string, _, obs []string) error {
	f.calls = append(f.calls, "lock_write_set")
	f.lockedObs = obs
	return nil
}

func (f *fakeWrites) MemoriesChangedSince(context.Context, *tx.Conn, string, []pg.ReadAt) ([]string, error) {
	f.calls = append(f.calls, "changed_since")
	return f.changed, nil
}

func (f *fakeWrites) GetMemories(_ context.Context, _ *tx.Conn, _ string, ids []string) ([]pg.StoredMemory, error) {
	f.calls = append(f.calls, "get_memories")
	out := []pg.StoredMemory{}
	for _, id := range ids {
		if m, ok := f.memories[id]; ok {
			out = append(out, m)
		}
	}
	return out, nil
}

func (f *fakeWrites) DeleteObservation(_ context.Context, _ *tx.Conn, _, id string) error {
	f.calls = append(f.calls, "delete:"+id)
	return nil
}

func (f *fakeWrites) DeleteObservationHistory(_ context.Context, _ *tx.Conn, _, id string) error {
	f.calls = append(f.calls, "delete_history:"+id)
	return nil
}

func (f *fakeWrites) LockObservationTags(_ context.Context, _ *tx.Conn, _, id string) ([]string, bool, error) {
	f.calls = append(f.calls, "lock_tags")
	t, ok := f.tags[id]
	return t, ok, nil
}

func (f *fakeWrites) RewriteObservation(_ context.Context, _ *tx.Conn, _ pg.TextSearch, id, _ string, _ *string, sources, tagList []string, _ pg.TemporalBounds) (bool, error) {
	f.calls = append(f.calls, "rewrite:"+id)
	f.rewrites = append(f.rewrites, sources, tagList)
	return f.rewritten, nil
}

func (f *fakeWrites) AppendObservationHistory(_ context.Context, _ *tx.Conn, _, id string, snap pg.ObservationHistorySnapshot, _ int) error {
	f.calls = append(f.calls, "history:"+id)
	f.history = append(f.history, snap)
	return nil
}

func (f *fakeWrites) InsertObservation(_ context.Context, _ *tx.Conn, _ pg.TextSearch, _ string, o pg.NewObservation) (string, error) {
	f.calls = append(f.calls, "insert")
	f.inserted = append(f.inserted, o)
	return o.ID.String(), nil
}

func (f *fakeWrites) MarkConsolidated(_ context.Context, _ *tx.Conn, _ string, ids []uuid.UUID, when *time.Time, _ bool) error {
	if when == nil {
		f.calls = append(f.calls, "requeue")
		f.requeued = append(f.requeued, ids...)
		return nil
	}
	f.calls = append(f.calls, "stamp")
	f.stamped, f.stampedAt = ids, when
	return nil
}

// writePass is batchPass with a fake write transaction; transactions counts how many opened.
func writePass(threshold float64, pool []*recall.RetrievalResult, result *BatchLLMResult) (*Pass, *fakeWrites, *int) {
	pass, _, _ := batchPass(threshold, pool, result)
	w := newWrites()
	n := 0
	pass.Writes = w
	pass.Config.HistoryEnabled = true
	pass.Clock = clock.NewFixed(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC))
	pass.transact = func(ctx context.Context, f func(ctx context.Context, c *tx.Conn) error) error {
		n++
		return f(ctx, nil)
	}
	return pass, w, &n
}

var (
	m1 = uuid.MustParse("00000000-0000-4000-8000-000000000001").String()
	m2 = uuid.MustParse("00000000-0000-4000-8000-000000000002").String()
	o1 = uuid.MustParse("00000000-0000-4000-8000-0000000000a1").String()
	o2 = uuid.MustParse("00000000-0000-4000-8000-0000000000a2").String()
)

func runCreateBatch(t *testing.T, live bool) (*BatchOutcome, *fakeWrites) {
	t.Helper()
	r := emptyResult()
	r.Creates = []*core.CreateAction{{Text: "Uzbek YouTube content is very rich.", SourceFactIDs: []string{m1}}}
	pass, w, _ := writePass(0.97, nil, r)
	if !live {
		w.live = map[string]bool{}
	}
	out, err := pass.Process(context.Background(), []Memory{{ID: m1, Text: "Uzbek YouTube content is very rich."}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return out, w
}

func TestProcessBatchReportsSkippedWhenCreateSkipped(t *testing.T) {
	out, w := runCreateBatch(t, false)
	want := &BatchOutcome{Results: []FactResult{{Action: "skipped", Reason: "no_durable_knowledge"}}}
	if !reflect.DeepEqual(out, want) || len(w.inserted) != 0 {
		t.Fatalf("outcome %+v, inserted %d", out, len(w.inserted))
	}
}

func TestProcessBatchReportsCreatedWhenCreateCreated(t *testing.T) {
	out, w := runCreateBatch(t, true)
	want := &BatchOutcome{Results: []FactResult{{Action: "created"}}}
	if !reflect.DeepEqual(out, want) || len(w.inserted) != 1 {
		t.Fatalf("outcome %+v, inserted %d", out, len(w.inserted))
	}
	o := w.inserted[0]
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	if !o.EventDate.Equal(now) || !o.MentionedAt.Equal(now) || o.OccurredStart != nil || !reflect.DeepEqual(o.SourceMemoryIDs, []string{m1}) ||
		!reflect.DeepEqual(o.Tags, []string{}) {
		t.Fatalf("inserted %+v", o)
	}
}

func TestApplyResultsPerFact(t *testing.T) {
	r := emptyResult()
	r.Updates = []*core.UpdateAction{{ObservationID: o1, Text: "Updated.", SourceFactIDs: []string{m1}}}
	r.Creates = []*core.CreateAction{{Text: "New.", SourceFactIDs: []string{m1}}}
	r.Skips = []core.SkipAction{{FactID: m2}}
	pass, w, _ := writePass(1.0, []*recall.RetrievalResult{obs("Old.", 0.5, o1)}, r)
	w.tags[o1] = []string{}
	mems := []Memory{{ID: m1, Text: "f1"}, {ID: m2, Text: "f2"}, {ID: o2, Text: "f3"}}
	out, err := pass.Process(context.Background(), mems, nil, []string{m1, m2})
	if err != nil {
		t.Fatal(err)
	}
	want := []FactResult{{Action: "multiple", Created: 1, Updated: 1}, {Action: "skipped", Reason: "llm_skipped"}, {Action: "skipped", Reason: "no_durable_knowledge"}}
	if !reflect.DeepEqual(out.Results, want) {
		t.Fatalf("results %+v", out.Results)
	}
	if got := out.Results[0].Map(); got.Len() != 5 {
		t.Fatalf("multiple map %v", got)
	}
	if len(w.stamped) != 2 || !w.stampedAt.Equal(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("stamps %v at %v", w.stamped, w.stampedAt)
	}
	wantCalls := []string{"lock_write_set", "filter_live", "lock_tags", "rewrite:" + o1, "history:" + o1, "filter_live", "insert", "stamp"}
	if !reflect.DeepEqual(w.calls, wantCalls) {
		t.Fatalf("calls %v", w.calls)
	}
}

func TestApplyFailedCallWritesNothing(t *testing.T) {
	r := emptyResult()
	r.Failed = true
	pass, w, n := writePass(1.0, nil, r)
	out, err := pass.Process(context.Background(), []Memory{{ID: m1, Text: "f1"}}, nil, []string{m1})
	if err != nil {
		t.Fatal(err)
	}
	if *n != 0 || len(w.calls) != 0 || !out.Failed {
		t.Fatalf("transactions %d, calls %v, outcome %+v", *n, w.calls, out)
	}
}

func TestApplyNothingToWriteOpensNoTransaction(t *testing.T) {
	pass, _, n := writePass(1.0, nil, emptyResult())
	if _, err := pass.Process(context.Background(), []Memory{{ID: m1, Text: "f1"}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if *n != 0 {
		t.Fatalf("transactions %d", *n)
	}
}

func TestApplyDiscardsBatchWhenSourcesChanged(t *testing.T) {
	r := emptyResult()
	r.Creates = []*core.CreateAction{{Text: "New.", SourceFactIDs: []string{m1}}}
	r.Deletes = []core.DeleteAction{{ObservationID: o1}}
	pass, w, _ := writePass(1.0, []*recall.RetrievalResult{obs("Old.", 0.5, o1)}, r)
	w.changed = []string{m1}
	read := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	out, err := pass.Process(context.Background(), []Memory{{ID: m1, Text: "f1", UpdatedAt: &read}}, nil, []string{m1})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(w.calls, []string{"lock_write_set", "changed_since"}) || out.Deleted != 0 ||
		out.Results[0] != (FactResult{Action: "skipped", Reason: "no_durable_knowledge"}) {
		t.Fatalf("calls %v, outcome %+v", w.calls, out)
	}
}

func TestApplyUpdateMergesCurrentTagsAndSources(t *testing.T) {
	r := emptyResult()
	r.Updates = []*core.UpdateAction{{ObservationID: o1, Text: "Updated.", SourceFactIDs: []string{m1}}}
	start := time.Date(2025, 1, 2, 3, 4, 5, 600000, time.UTC)
	o := obs("Old.", 0.5, o1)
	o.OccurredStart = &start
	pass, w, _ := writePass(1.0, []*recall.RetrievalResult{o}, r)
	w.tags[o1] = []string{"status:active", "scope"}
	pass.Changes = history.NewObservationChanges()
	prep, err := pass.Prepare(context.Background(), []Memory{{ID: m1, Text: "f1", Tags: []string{"b", "scope"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	prep.Updates[0].ModelSourceFactIDs = []string{m2, m1}
	if _, err := pass.Apply(context.Background(), []Memory{{ID: m1, Text: "f1"}}, prep, nil); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(w.rewrites[0], []string{m2, m1}) || !reflect.DeepEqual(w.rewrites[1], []string{"b", "scope", "status:active"}) {
		t.Fatalf("rewrite %v", w.rewrites)
	}
	h := w.history[0]
	if *h.PreviousText != "Old." || !reflect.DeepEqual(h.PreviousTags, []string{"status:active", "scope"}) ||
		*h.PreviousOccurredStart != "2025-01-02T03:04:05.000600+00:00" || h.PreviousMentionedAt != nil ||
		!reflect.DeepEqual(h.NewSourceMemoryIDs, []string{m1}) {
		t.Fatalf("history %+v", h)
	}
	if ids := pass.Changes.Updated.IDs(); !reflect.DeepEqual(ids, []string{o1}) {
		t.Fatalf("noted %v", ids)
	}
}

func TestApplyUpdateOfVanishedObservationSkipsHistory(t *testing.T) {
	r := emptyResult()
	r.Updates = []*core.UpdateAction{{ObservationID: o1, Text: "Updated.", SourceFactIDs: []string{m1}}}
	pass, w, _ := writePass(1.0, []*recall.RetrievalResult{obs("Old.", 0.5, o1)}, r)
	w.tags[o1] = []string{}
	w.rewritten = false
	out, err := pass.Process(context.Background(), []Memory{{ID: m1, Text: "f1"}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(w.history) != 0 || out.Results[0].Action != "skipped" {
		t.Fatalf("history %v, outcome %+v", w.history, out)
	}
}

func TestApplyMergeDeleteFoldsEvidenceIntoTarget(t *testing.T) {
	r := emptyResult()
	target := o2
	r.Deletes = []core.DeleteAction{{ObservationID: o1, MergedInto: &target}}
	pass, w, _ := writePass(1.0, []*recall.RetrievalResult{obs("Gone.", 0.5, o1), obs("Survivor.", 0.4, o2)}, r)
	w.memories[o1] = pg.StoredMemory{UnitID: o1, Text: "Gone.", FactType: "observation", SourceMemoryIDs: []string{m2}}
	w.memories[o2] = pg.StoredMemory{UnitID: o2, Text: "Survivor.", FactType: "observation"}
	out, err := pass.Process(context.Background(), []Memory{{ID: m1, Text: "f1"}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"lock_write_set", "get_memories", "delete:" + o1, "delete_history:" + o1, "filter_live", "get_memories"}
	if out.Deleted != 1 || !reflect.DeepEqual(w.calls, want) || !reflect.DeepEqual(w.lockedObs, []string{o1, o2}) {
		t.Fatalf("deleted %d, calls %v, locked %v", out.Deleted, w.calls, w.lockedObs)
	}
	if len(w.folds) != 1 || w.folds[0].obsID != o2 || w.folds[0].expected != "Survivor." || !reflect.DeepEqual(w.folds[0].sources, []string{m2}) {
		t.Fatalf("folds %+v", w.folds)
	}

	w.calls, w.folds = nil, nil
	w.folded = false
	if _, err := pass.Process(context.Background(), []Memory{{ID: m1, Text: "f1"}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(w.requeued) != 1 || w.requeued[0].String() != m2 {
		t.Fatalf("requeued %v", w.requeued)
	}
}

func TestApplyWriteErrorPropagates(t *testing.T) {
	r := emptyResult()
	r.Creates = []*core.CreateAction{{Text: "New.", SourceFactIDs: []string{m1}}}
	pass, _, _ := writePass(1.0, nil, r)
	boom := errors.New("write failed mid-batch")
	pass.Writes = failingInsert{newWrites(), boom}
	if _, err := pass.Process(context.Background(), []Memory{{ID: m1, Text: "f1"}}, nil, []string{m1}); !errors.Is(err, boom) {
		t.Fatalf("err %v", err)
	}
}

type failingInsert struct {
	*fakeWrites
	err error
}

func (f failingInsert) InsertObservation(context.Context, *tx.Conn, pg.TextSearch, string, pg.NewObservation) (string, error) {
	return "", f.err
}

// Upstream test_process_batch_reports_merged_when_create_folds_into_twin (e88c9942f).
func TestProcessBatchReportsMergedWhenCreateFoldsIntoTwin(t *testing.T) {
	r := emptyResult()
	r.Creates = []*core.CreateAction{{Text: "Twin.", SourceFactIDs: []string{m1}}}
	pass, w, _ := writePass(0.97, nil, r)
	prep, err := pass.Prepare(context.Background(), []Memory{{ID: m1, Text: "f1"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	prep.Creates[0].Dedup = &DedupOutcome{BestID: o1, BestText: "Twin.", MergedText: "Twin.", ShouldMerge: true}
	out, err := pass.Apply(context.Background(), []Memory{{ID: m1, Text: "f1"}}, prep, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out.Results, []FactResult{{Action: "merged"}}) || len(w.inserted) != 0 {
		t.Fatalf("results %+v, inserted %d", out.Results, len(w.inserted))
	}
}

// The update half of upstream test_dedup_update_fold_is_reported_as_a_merge: an update whose
// rewritten observation folds into a twin is an update and a merge.
func TestUpdateFoldedIntoTwinIsAnUpdateAndAMerge(t *testing.T) {
	r := emptyResult()
	r.Updates = []*core.UpdateAction{{ObservationID: o1, Text: "Twin.", SourceFactIDs: []string{m1}}}
	pass, w, _ := writePass(1.0, []*recall.RetrievalResult{obs("Old.", 0.5, o1)}, r)
	w.tags[o1] = []string{}
	prep, err := pass.Prepare(context.Background(), []Memory{{ID: m1, Text: "f1"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	prep.Updates[0].Dedup = &DedupOutcome{BestID: o2, BestText: "Twin.", MergedText: "Twin.", ShouldMerge: true}
	out, err := pass.Apply(context.Background(), []Memory{{ID: m1, Text: "f1"}}, prep, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []FactResult{{Action: "multiple", Updated: 1, Merged: 1}}
	if !reflect.DeepEqual(out.Results, want) {
		t.Fatalf("results %+v", out.Results)
	}
	m := out.Results[0].Map()
	if merged, _ := m.Get("merged"); merged != int64(1) {
		t.Fatalf("map %v", m)
	}
	if total, _ := m.Get("total_actions"); total != int64(2) {
		t.Fatalf("map %v", m)
	}
}

// f3eecc0f5: a fact the caller may ask again and the response left unaddressed is not stamped;
// the addressed one and a fact not re-askable are.
func TestUnaddressedReaskableFactIsNotStamped(t *testing.T) {
	m3 := uuid.MustParse("00000000-0000-4000-8000-000000000003").String()
	r := emptyResult()
	r.Creates = []*core.CreateAction{{Text: "New.", SourceFactIDs: []string{m1}}}
	pass, w, _ := writePass(1.0, nil, r)
	mems := []Memory{{ID: m1, Text: "f1"}, {ID: m2, Text: "f2"}, {ID: m3, Text: "f3"}}
	out, err := pass.ProcessReaskable(context.Background(), mems, nil, []string{m1, m2, m3}, map[string]bool{m1: true, m2: true})
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(w.stamped))
	for i, id := range w.stamped {
		got[i] = id.String()
	}
	if !reflect.DeepEqual(got, []string{m1, m3}) {
		t.Fatalf("stamped %v", got)
	}
	if out.Results[1] != (FactResult{Action: "skipped", Reason: "no_durable_knowledge"}) {
		t.Fatalf("results %+v", out.Results)
	}
}
