package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

type upstreamError struct{ msg string }

func (e *upstreamError) Error() string   { return e.msg }
func (e *upstreamError) PyClass() string { return "UpstreamHTTPError" }

func (f *fixture) process0(t *testing.T, todo []work, retriesLeft bool) error {
	t.Helper()
	return f.processBatch(t.Context(), "kb", todo, retriesLeft)
}

func (f *fixture) statuses(ids ...string) []kb.Status {
	out := make([]kb.Status, len(ids))
	for i, id := range ids {
		out[i] = f.store.document(id).Status
	}
	return out
}

func wantStatuses(t *testing.T, f *fixture, ids string, want ...kb.Status) {
	t.Helper()
	if got := f.statuses(strings.Fields(ids)...); !slices.Equal(got, want) {
		t.Errorf("statuses of %s: %v, want %v", ids, got, want)
	}
}

func TestBadDocumentFailsAlone(t *testing.T) {
	f := newFixture(t)
	todo := f.put(t, [2]string{"ok1", "red"}, [2]string{"bad", "bad"}, [2]string{"empty", "\n\n"}, [2]string{"ok2", "blue"})
	err := f.process0(t, todo, false)
	if err == nil || err.Error() != "2 of 4 documents failed; 'bad': this file cannot be read" || !IsValueError(err) {
		t.Fatalf("error %v", err)
	}
	wantStatuses(t, f, "ok1 bad empty ok2", kb.Ready, kb.Failed, kb.Failed, kb.Ready)
	if d := f.store.document("empty"); deref(d.Error) != "the file holds nothing to search" || d.StorageKey != nil {
		t.Errorf("empty: %+v", d)
	}
	if got := f.files.keys(); len(got) != 2 {
		t.Errorf("the files of failed documents are kept: %v", got)
	}
	if n := f.store.count("ReplacePassages"); n != 1 {
		t.Errorf("%d commits, want 1", n)
	}
}

func TestRefusedEmbedRoundFailsOnlyItsDocument(t *testing.T) {
	f := newFixture(t)
	f.embedder.refuse = func(items []kb.Input) error {
		if slices.Contains(texts(items), "poison") {
			return &kb.UnsupportedModalityError{Msg: "this model will not embed poison"}
		}
		return nil
	}
	todo := f.put(t, [2]string{"a", "red"}, [2]string{"poison", "poison"}, [2]string{"b", "blue"})
	err := f.process0(t, todo, false)
	if err == nil || !strings.Contains(err.Error(), "1 of 3 documents failed; 'poison': this model will not embed poison") {
		t.Fatalf("error %v", err)
	}
	wantStatuses(t, f, "a poison b", kb.Ready, kb.Failed, kb.Ready)
}

func TestRefusedDocumentStopsBeingSplit(t *testing.T) {
	f := newFixture(t)
	f.embedder.refuse = func([]kb.Input) error { return &kb.UnsupportedModalityError{Msg: "refused"} }
	pulled := 0
	split := f.Media.Split
	f.Media.Split = func(ctx context.Context, kind Kind, path string, name *string, s kb.Settings) (Drafts, error) {
		d, err := split(ctx, kind, path, name, s)
		return &countingDrafts{d, &pulled}, err
	}
	todo := f.put(t, [2]string{"long", paragraphs(20*embedRoundPassages, "word")})
	if err := f.process0(t, todo, false); err == nil {
		t.Fatal("no error")
	}
	if most := (embedRoundsInFlight+1)*embedRoundPassages + embedRoundPassages; pulled > most {
		t.Errorf("%d passages cut, want at most %d", pulled, most)
	}
}

type countingDrafts struct {
	Drafts
	n *int
}

func (d *countingDrafts) Next(ctx context.Context) (*kb.Draft, error) {
	*d.n++
	return d.Drafts.Next(ctx)
}

func TestFinishedDocumentsCommitInGroups(t *testing.T) {
	f := newFixture(t)
	var docs [][2]string
	for i := range 12 {
		docs = append(docs, [2]string{fmt.Sprintf("g%d", i), paragraphs(commitGroupPassages/10, fmt.Sprintf("p%d", i))})
	}
	if err := f.process0(t, f.put(t, docs...), false); err != nil {
		t.Fatal(err)
	}
	if n := f.store.count("ReplacePassages"); n != 2 {
		t.Errorf("%d commits, want 2", n)
	}
	for _, d := range docs {
		wantStatuses(t, f, d[0], kb.Ready)
	}
}

func TestBatchOverItsMemoryBudgetCommitsAsItGoes(t *testing.T) {
	f := newFixture(t, "HINDSIGHT_API_KB_INGEST_MEMORY_BUDGET_MB=1")
	var docs [][2]string
	for i := range 60 {
		docs = append(docs, [2]string{fmt.Sprintf("m%d", i), fmt.Sprintf("note %d ", i) + strings.Repeat("word ", 12_000)})
	}
	if err := f.process0(t, f.put(t, docs...), false); err != nil {
		t.Fatal(err)
	}
	if n := f.store.count("ReplacePassages"); n < 4 {
		t.Errorf("%d commits, want at least 4", n)
	}
}

func TestDocumentOverTheMemoryBudgetIsStaged(t *testing.T) {
	f := newFixture(t, "HINDSIGHT_API_KB_INGEST_MEMORY_BUDGET_MB=1")
	todo := f.put(t, [2]string{"big", paragraphs(200, strings.Repeat("word ", 2000))})
	if err := f.process0(t, todo, false); err != nil {
		t.Fatal(err)
	}
	if n := f.store.count("StagePassages"); n < 2 {
		t.Errorf("%d pieces, want at least 2", n)
	}
	d := f.store.document("big")
	if d.Status != kb.Ready || d.PassageCount != 200 {
		t.Errorf("document %+v", d)
	}
	for i, p := range f.store.passages["big"] {
		if p.Index != i {
			t.Fatalf("passage %d has index %d", i, p.Index)
		}
	}
}

func TestFailedRoundStopsASplitterWaitingForMemory(t *testing.T) {
	f := newFixture(t, "HINDSIGHT_API_KB_INGEST_MEMORY_BUDGET_MB=1")
	var calls atomic.Int32
	f.embedder.refuse = func([]kb.Input) error {
		if calls.Add(1) >= 2 {
			return errors.New("embedder down")
		}
		return nil
	}
	var docs [][2]string
	for i := range 40 {
		docs = append(docs, [2]string{fmt.Sprintf("f%d", i), strings.Repeat("word ", 12_000)})
	}
	if err := f.process0(t, f.put(t, docs...), false); err == nil || err.Error() != "embedder down" {
		t.Fatalf("error %v", err)
	}
	wantStatuses(t, f, "f39", kb.Failed)
}

func TestTransientErrorWaitsForTheRetry(t *testing.T) {
	for _, c := range []struct {
		name        string
		err         error
		retriesLeft bool
		want        kb.Status
		note        string
	}{
		{"retries left", &upstreamError{"429"}, true, kb.Pending, "retrying after: UpstreamHTTPError('429')"},
		{"last attempt", &upstreamError{"429"}, false, kb.Failed, "UpstreamHTTPError('429')"},
		{"store backpressure", errors.New("Write: fold behind: un-folded tail holds 15603736 bytes"), false, kb.Pending, "retrying after: "},
		{"value error", &kb.MediaError{Msg: "vectors of 768 dimensions"}, true, kb.Failed, "MediaError('vectors of 768 dimensions')"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			todo := f.put(t, [2]string{"a", "file:picture"})
			f.store.fail = func(method string) error {
				if method == "ReplacePassages" {
					return c.err
				}
				return nil
			}
			if err := f.process0(t, todo, c.retriesLeft); !errors.Is(err, c.err) {
				t.Fatalf("error %v", err)
			}
			d := f.store.document("a")
			if d.Status != c.want || !strings.HasPrefix(deref(d.Error), c.note) || d.StorageKey == nil {
				t.Errorf("document %s %q %v", d.Status, deref(d.Error), d.StorageKey)
			}
			if got := f.files.keys(); len(got) != 1 {
				t.Errorf("the passage's file is left: %v", got)
			}
		})
	}
}

func TestFailedFileWriteFailsTheBatch(t *testing.T) {
	f := newFixture(t)
	todo := f.put(t, [2]string{"a", paragraphs(40, "file:picture")}, [2]string{"b", "file:other"})
	f.files.refuse = func(key string) error {
		if strings.HasSuffix(key, "/7.png") {
			return errors.New("disk full")
		}
		return nil
	}
	if err := f.process0(t, todo, true); err == nil || err.Error() != "disk full" {
		t.Fatalf("error %v", err)
	}
	wantStatuses(t, f, "a b", kb.Pending, kb.Ready)
	for _, key := range f.files.keys() {
		if strings.Contains(key, "/kb/media/a/") {
			t.Errorf("%s is left", key)
		}
	}
}

func TestRetriedBatchSkipsWhatIsReady(t *testing.T) {
	f := newFixture(t)
	todo := f.put(t, [2]string{"a", "red"}, [2]string{"b", "red"}, [2]string{"c", "red"})
	if err := f.process0(t, todo, false); err != nil {
		t.Fatal(err)
	}
	f.store.docs["c"].Status = kb.Pending
	f.embedder.calls = nil
	if err := f.process0(t, todo, false); err != nil {
		t.Fatal(err)
	}
	if len(f.embedder.calls) != 1 || len(f.embedder.calls[0]) != 1 {
		t.Errorf("embedded %v", f.embedder.calls)
	}
	wantStatuses(t, f, "a b c", kb.Ready, kb.Ready, kb.Ready)
}

func TestFileReplacedWhileItsIngestReadsIt(t *testing.T) {
	f := newFixture(t)
	todo := f.put(t, [2]string{"d", "old blue"})
	f.store.fail = func(method string) error {
		if method == "SetStatuses" {
			f.files.files = map[string][]byte{}
			f.store.docs["d"].StorageKey = ptr("newer")
		}
		return nil
	}
	if err := f.process0(t, todo, true); err != nil {
		t.Fatal(err)
	}
	if d := f.store.document("d"); d.Status == kb.Failed {
		t.Errorf("document %+v", d)
	}

	f = newFixture(t)
	todo = f.put(t, [2]string{"d", "old blue"})
	key := f.files.keys()[0]
	f.files.files = map[string][]byte{}
	if err := f.process0(t, todo, true); err == nil || !IsValueError(err) {
		t.Fatalf("a lost file is not a MediaError: %v", err)
	}
	if d := f.store.document("d"); d.Status != kb.Failed || !strings.Contains(deref(d.Error), key) {
		t.Errorf("document %s %q", d.Status, deref(d.Error))
	}
}

func TestDocumentReplacedDuringItsBatchIsNotCommitted(t *testing.T) {
	f := newFixture(t)
	todo := f.put(t, [2]string{"p", "file:picture"})
	f.store.fail = func(method string) error {
		if method == "ReplacePassages" {
			f.store.docs["p"].StorageKey, f.store.docs["p"].Status = ptr("newer"), kb.Pending
		}
		return nil
	}
	if err := f.process0(t, todo, false); err != nil {
		t.Fatal(err)
	}
	if d := f.store.document("p"); d.Status != kb.Pending || *d.StorageKey != "newer" {
		t.Errorf("document %+v", d)
	}
	for _, key := range f.files.keys() {
		if strings.Contains(key, "/kb/media/") {
			t.Errorf("%s is left", key)
		}
	}
}

func TestUntitledTextTakesItsOpeningAsTitle(t *testing.T) {
	f := newFixture(t)
	todo := f.put(t, [2]string{"d", "a contract about keys\n\nsecond part"})
	if err := f.process0(t, todo, false); err != nil {
		t.Fatal(err)
	}
	for _, in := range f.embedder.calls[0] {
		if deref(in.Title) != "a contract about keys" {
			t.Errorf("title %q", deref(in.Title))
		}
	}
}

func TestDerivedDocumentsGoOnceTheirSourceIsWhole(t *testing.T) {
	f := newFixture(t)
	todo := f.put(t, [2]string{"mail", "red"})
	f.store.docs["part"] = &kb.Document{ID: "part", SourceDocumentID: ptr("mail"), StorageKey: ptr("part-file")}
	f.store.docs["deep"] = &kb.Document{ID: "deep", SourceDocumentID: ptr("part")}
	todo[0].wasSplit = true
	if err := f.process0(t, todo, false); err != nil {
		t.Fatal(err)
	}
	if len(f.store.docs) != 1 {
		t.Errorf("documents left: %v", f.store.docs)
	}
}

func TestCancelledTaskWritesNothing(t *testing.T) {
	f := newFixture(t)
	todo := f.put(t, [2]string{"a", "red"})
	ctx, cancel := context.WithCancel(t.Context())
	f.embedder.refuse = func([]kb.Input) error {
		cancel()
		return context.Canceled
	}
	if err := f.processBatch(ctx, "kb", todo, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v", err)
	}
	if n := f.store.count("SetStatuses"); n != 1 {
		t.Errorf("%d status writes, want the one at the start", n)
	}
}

func TestTaskPayload(t *testing.T) {
	f := newFixture(t)
	todo := f.put(t, [2]string{"a", "red"}, [2]string{"b", "blue"})
	raw := fmt.Sprintf(`{"type":"knowledge_ingest","operation_id":"o","bank_id":"kb","documents":[
		{"document_id":"a","storage_key":%q},
		{"document_id":"b","storage_key":%q,"strategy":"mail","handler":{"extension":"x:Y","settings":{}},"was_split":true}]}`,
		todo[0].storageKey, todo[1].storageKey)
	v, err := pyjson.LoadsString(raw)
	if err != nil {
		t.Fatal(err)
	}
	err = f.RunTask(t.Context(), v.(*pyjson.OrderedMap), 0)
	if err == nil || !strings.Contains(err.Error(), "'b': the ingestion strategy 'mail' is a Python class") {
		t.Fatalf("error %v", err)
	}
	wantStatuses(t, f, "a b", kb.Ready, kb.Failed)
	if d := f.store.document("b"); d.StorageKey == nil {
		t.Error("the file a Python server could still split is dropped")
	}
	w := work{documentID: "a", storageKey: "k", wasSplit: true}
	if got, _ := pyjson.Dumps(w.payload(), pyjson.Options{}); got != `{"document_id": "a", "storage_key": "k", "was_split": true}` {
		t.Errorf("payload %s", got)
	}
}

func TestPassageFilesAreWrittenAFewAtATime(t *testing.T) {
	f := newFixture(t)
	todo := f.put(t, [2]string{"a", paragraphs(100, "file:x")})
	var mu sync.Mutex
	now, most := 0, 0
	f.files.refuse = func(string) error {
		mu.Lock()
		now++
		most = max(most, now)
		mu.Unlock()
		defer func() { mu.Lock(); now--; mu.Unlock() }()
		return nil
	}
	if err := f.process0(t, todo, false); err != nil {
		t.Fatal(err)
	}
	if most > passageFileConcurrency {
		t.Errorf("%d files at once", most)
	}
}
