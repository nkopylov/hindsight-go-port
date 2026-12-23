package service

import (
	"bytes"
	"context"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/media"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

func ptr[T any](v T) *T { return &v }

func texts(items []kb.Input) []string {
	out := make([]string, len(items))
	for i, in := range items {
		out[i] = deref(in.Text)
	}
	return out
}

type fakeEmbedder struct {
	modalities []kb.Modality
	// refuse is asked before a call; its error fails the call.
	refuse func(items []kb.Input) error

	mu      sync.Mutex
	calls   [][]kb.Input
	queries []kb.QueryInput
}

func (e *fakeEmbedder) Provider() string { return "stub" }
func (e *fakeEmbedder) Model() string    { return "m-1" }
func (e *fakeEmbedder) Modalities() map[kb.Modality]bool {
	out := map[kb.Modality]bool{}
	for _, m := range e.modalities {
		out[m] = true
	}
	if e.modalities == nil {
		return map[kb.Modality]bool{kb.Text: true, kb.Image: true, kb.Audio: true, kb.Video: true}
	}
	return out
}
func (e *fakeEmbedder) Dimension(context.Context) (int, error) { return 8, nil }
func (e *fakeEmbedder) EmbedDocuments(_ context.Context, items []kb.Input) ([][]float64, error) {
	e.mu.Lock()
	e.calls = append(e.calls, items)
	e.mu.Unlock()
	if e.refuse != nil {
		if err := e.refuse(items); err != nil {
			return nil, err
		}
	}
	out := make([][]float64, len(items))
	for i := range items {
		out[i] = make([]float64, 8)
		out[i][i%8] = 1
	}
	return out, nil
}
func (e *fakeEmbedder) EmbedQuery(_ context.Context, q kb.QueryInput) ([]float64, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.queries = append(e.queries, q)
	if q.Video != nil && !e.Modalities()[kb.Video] {
		return nil, &kb.UnsupportedModalityError{Msg: "this embedder has no video"}
	}
	return make([]float64, 8), nil
}

type fakeFiles struct {
	mu    sync.Mutex
	files map[string][]byte
	// refuse is asked before a write.
	refuse func(key string) error
}

func newFakeFiles() *fakeFiles { return &fakeFiles{files: map[string][]byte{}} }

func (f *fakeFiles) Put(_ context.Context, key string, data []byte) error {
	if f.refuse != nil {
		if err := f.refuse(key); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[key] = data
	return nil
}
func (f *fakeFiles) PutStream(ctx context.Context, key string, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return f.Put(ctx, key, data)
}
func (f *fakeFiles) get(key string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.files[key]
	if !ok {
		return nil, &filestore.NotFoundError{Key: key}
	}
	return data, nil
}
func (f *fakeFiles) GetMany(_ context.Context, keys []string) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, key := range keys {
		data, err := f.get(key)
		if err != nil {
			return nil, err
		}
		out[key] = data
	}
	return out, nil
}
func (f *fakeFiles) CopyTo(_ context.Context, key string, w io.Writer) error {
	data, err := f.get(key)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}
func (f *fakeFiles) Size(_ context.Context, key string) (int64, error) {
	data, err := f.get(key)
	return int64(len(data)), err
}
func (f *fakeFiles) Delete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.files, key)
	return nil
}
func (f *fakeFiles) DeletePrefix(_ context.Context, prefix string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := len(f.files)
	maps.DeleteFunc(f.files, func(key string, _ []byte) bool { return strings.HasPrefix(key, prefix) })
	return int64(n - len(f.files)), nil
}
func (f *fakeFiles) keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Keys(f.files))
}

// fakeStore keeps one bank's documents in memory, with the rules of kb.Store.
type fakeStore struct {
	mu       sync.Mutex
	docs     map[string]*kb.Document
	passages map[string][]kb.Passage
	staged   map[string][]kb.Passage
	calls    []string
	// fail is asked at the start of a method, by its name.
	fail func(method string) error
	// hits is what Search answers from.
	hits     []kb.SearchHit
	nearby   map[kb.PassageRef]kb.Passage
	searches []kb.Search
	missing  bool
}

func newFakeStore() *fakeStore {
	return &fakeStore{docs: map[string]*kb.Document{}, passages: map[string][]kb.Passage{}, staged: map[string][]kb.Passage{}}
}

func (s *fakeStore) begin(method string) (func(), error) {
	s.mu.Lock()
	s.calls = append(s.calls, method)
	if s.fail != nil {
		if err := s.fail(method); err != nil {
			s.mu.Unlock()
			return nil, err
		}
	}
	return s.mu.Unlock, nil
}

func (s *fakeStore) count(method string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if c == method {
			n++
		}
	}
	return n
}

func (s *fakeStore) EnsureReady(context.Context, int) error { return nil }
func (s *fakeStore) BankCreated(context.Context, string) error {
	done, err := s.begin("BankCreated")
	if err == nil {
		done()
	}
	return err
}
func (s *fakeStore) BankDeleted(context.Context, string) error {
	done, err := s.begin("BankDeleted")
	if err == nil {
		done()
	}
	return err
}
func (s *fakeStore) GetDocuments(_ context.Context, _ string, ids []string) (map[string]kb.Document, error) {
	done, err := s.begin("GetDocuments")
	if err != nil {
		return nil, err
	}
	defer done()
	out := map[string]kb.Document{}
	for _, id := range ids {
		if d := s.docs[id]; d != nil {
			out[id] = *d
		}
	}
	return out, nil
}
func (s *fakeStore) PutDocuments(_ context.Context, _ string, docs []kb.Document) (map[string]*string, error) {
	done, err := s.begin("PutDocuments")
	if err != nil {
		return nil, err
	}
	defer done()
	out := map[string]*string{}
	for _, d := range docs {
		out[d.ID] = nil
		if old := s.docs[d.ID]; old != nil {
			out[d.ID] = old.StorageKey
		}
		d.CreatedAt = ptr(time.Unix(0, 0))
		s.docs[d.ID] = &d
	}
	return out, nil
}
func (s *fakeStore) ListDocuments(_ context.Context, _ string, f kb.DocumentFilter) (kb.DocumentPage, error) {
	done, err := s.begin("ListDocuments")
	if err != nil {
		return kb.DocumentPage{}, err
	}
	defer done()
	page := kb.DocumentPage{Total: len(s.docs)}
	for _, id := range slices.Sorted(maps.Keys(s.docs)) {
		page.Documents = append(page.Documents, *s.docs[id])
	}
	page.Documents = page.Documents[min(f.Offset, len(page.Documents)):]
	page.Documents = page.Documents[:min(f.Limit, len(page.Documents))]
	return page, nil
}
func (s *fakeStore) SetStatuses(_ context.Context, _ string, updates []kb.StatusUpdate) ([]string, error) {
	done, err := s.begin("SetStatuses")
	if err != nil {
		return nil, err
	}
	defer done()
	var out []string
	for _, u := range updates {
		d := s.docs[u.DocumentID]
		if d == nil || u.StorageKey != nil && deref(d.StorageKey) != *u.StorageKey {
			continue
		}
		d.Status, d.Error = u.Status, u.Error
		if u.DropFile {
			d.StorageKey = nil
		}
		out = append(out, u.DocumentID)
	}
	return out, nil
}
func (s *fakeStore) StagePassages(_ context.Context, _ string, items []kb.PassageStage) ([]string, error) {
	done, err := s.begin("StagePassages")
	if err != nil {
		return nil, err
	}
	defer done()
	for _, i := range items {
		s.staged[i.DocumentID] = append(s.staged[i.DocumentID][:i.Staged], i.Passages...)
	}
	return nil, nil
}
func (s *fakeStore) ReplacePassages(_ context.Context, _ string, items []kb.PassageReplacement) (kb.PassagesReplaced, error) {
	done, err := s.begin("ReplacePassages")
	if err != nil {
		return kb.PassagesReplaced{}, err
	}
	defer done()
	var out kb.PassagesReplaced
	for _, i := range items {
		d := s.docs[i.DocumentID]
		if d == nil || deref(d.StorageKey) != deref(i.StorageKey) {
			out.SkippedDocumentIDs = append(out.SkippedDocumentIDs, i.DocumentID)
			continue
		}
		for _, p := range s.passages[i.DocumentID] {
			if p.MediaKey != nil {
				out.StaleMediaKeys = append(out.StaleMediaKeys, *p.MediaKey)
			}
		}
		all := append(slices.Clone(s.staged[i.DocumentID][:i.Staged]), i.Passages...)
		s.passages[i.DocumentID] = all
		d.Status, d.Error, d.PassageCount = kb.Ready, nil, len(all)
	}
	return out, nil
}
func (s *fakeStore) ListPassages(_ context.Context, _ string, ids []string) (map[string][]kb.Passage, error) {
	done, err := s.begin("ListPassages")
	if err != nil {
		return nil, err
	}
	defer done()
	out := map[string][]kb.Passage{}
	for _, id := range ids {
		out[id] = s.passages[id]
	}
	return out, nil
}
func (s *fakeStore) PassageRanges(_ context.Context, _ string, ranges []kb.PassageRange) (map[kb.PassageRange][]kb.Passage, error) {
	done, err := s.begin("PassageRanges")
	if err != nil {
		return nil, err
	}
	defer done()
	out := map[kb.PassageRange][]kb.Passage{}
	for _, r := range ranges {
		for _, p := range s.passages[r.DocumentID] {
			if r.First <= p.Index && p.Index <= r.Last {
				out[r] = append(out[r], p)
			}
		}
	}
	return out, nil
}
func (s *fakeStore) DeleteDocuments(_ context.Context, _ string, ids []string) ([]kb.Document, error) {
	done, err := s.begin("DeleteDocuments")
	if err != nil {
		return nil, err
	}
	defer done()
	var out []kb.Document
	for _, id := range ids {
		if d := s.docs[id]; d != nil {
			out = append(out, *d)
			delete(s.docs, id)
			delete(s.passages, id)
		}
	}
	return out, nil
}
func (s *fakeStore) DeleteSomeDocuments(ctx context.Context, bankID string, limit int) (int, error) {
	page, err := s.ListDocuments(ctx, bankID, kb.DocumentFilter{Limit: limit})
	if err != nil {
		return 0, err
	}
	var ids []string
	for _, d := range page.Documents {
		ids = append(ids, d.ID)
	}
	gone, err := s.DeleteDocuments(ctx, bankID, ids)
	return len(gone), err
}
func (s *fakeStore) MediaKeys(_ context.Context, _ string, ids []string) ([]string, error) {
	done, err := s.begin("MediaKeys")
	if err != nil {
		return nil, err
	}
	defer done()
	var out []string
	for _, id := range ids {
		for _, p := range s.passages[id] {
			if p.MediaKey != nil {
				out = append(out, *p.MediaKey)
			}
		}
	}
	return out, nil
}
func (s *fakeStore) DerivedDocuments(_ context.Context, _ string, ids []string) (map[string][]string, error) {
	done, err := s.begin("DerivedDocuments")
	if err != nil {
		return nil, err
	}
	defer done()
	out := map[string][]string{}
	for _, id := range slices.Sorted(maps.Keys(s.docs)) {
		if source := deref(s.docs[id].SourceDocumentID); slices.Contains(ids, source) {
			out[source] = append(out[source], id)
		}
	}
	return out, nil
}
func (s *fakeStore) Search(_ context.Context, _ string, q kb.Search) (kb.SearchResult, error) {
	done, err := s.begin("Search")
	if err != nil {
		return kb.SearchResult{}, err
	}
	defer done()
	s.searches = append(s.searches, q)
	if s.missing {
		return kb.SearchResult{}, kb.ErrNotKnowledgeBank
	}
	found := slices.Clone(s.hits[:min(q.TopK, len(s.hits))])
	if q.Trace != nil {
		q.Trace.Scored = found
	}
	return kb.SearchResult{Hits: found, Nearby: s.nearby}, nil
}
func (s *fakeStore) ListTags(context.Context, string, *string, int, int) (kb.TagPage, error) {
	done, err := s.begin("ListTags")
	if err != nil {
		return kb.TagPage{}, err
	}
	defer done()
	counts := map[string]int{}
	for _, d := range s.docs {
		for _, t := range d.Tags {
			counts[t]++
		}
	}
	page := kb.TagPage{Total: len(counts)}
	for _, t := range slices.Sorted(maps.Keys(counts)) {
		page.Tags = append(page.Tags, kb.TagCount{Tag: t, Documents: counts[t]})
	}
	return page, nil
}
func (s *fakeStore) BankStats(_ context.Context, bankIDs []string) (map[string]kb.BankStats, error) {
	done, err := s.begin("BankStats")
	if err != nil {
		return nil, err
	}
	defer done()
	out := map[string]kb.BankStats{}
	for _, id := range bankIDs {
		out[id] = kb.BankStats{DocumentCount: len(s.docs), ByMediaType: map[string]int{}}
	}
	return out, nil
}
func (s *fakeStore) Timeseries(context.Context, string, time.Time, string, *string) ([]kb.TimeBucket, error) {
	return []kb.TimeBucket{{Time: time.Unix(0, 0).UTC(), Documents: 1, Passages: 2}}, nil
}

func (s *fakeStore) document(id string) kb.Document {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.docs[id] == nil {
		return kb.Document{}
	}
	return *s.docs[id]
}

type sliceDrafts struct {
	drafts []*kb.Draft
	err    error
	closed func()
}

func (d *sliceDrafts) Next(context.Context) (*kb.Draft, error) {
	if len(d.drafts) == 0 {
		return nil, d.err
	}
	next := d.drafts[0]
	d.drafts = d.drafts[1:]
	return next, nil
}
func (d *sliceDrafts) Close() error {
	if d.closed != nil {
		d.closed()
	}
	return nil
}

// fakeSplit makes a text passage of every paragraph, and of "file:x" one with x as its file. A paragraph "bad" cannot be
// read.
func fakeSplit(_ context.Context, kind Kind, path string, _ *string, _ kb.Settings) (Drafts, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := &sliceDrafts{}
	for _, p := range strings.Split(string(data), "\n\n") {
		if p == "bad" {
			out.err = &kb.MediaError{Msg: "this file cannot be read"}
			break
		}
		d := &kb.Draft{Modality: kb.Text, Text: &p}
		if file, ok := strings.CutPrefix(p, "file:"); ok {
			d = &kb.Draft{Modality: kb.Modality(kind), Data: []byte(file), MIME: "image/png"}
		}
		if p != "" {
			out.drafts = append(out.drafts, d)
		}
	}
	return out, nil
}

func fakeClassify(contentType string, filename *string) Kind {
	switch {
	case strings.HasPrefix(contentType, "text/"):
		return media.KindText
	case contentType == "application/pdf" || strings.HasSuffix(deref(filename), ".pdf"):
		return media.KindPDF
	case strings.HasPrefix(contentType, "image/"):
		return media.KindImage
	case strings.HasPrefix(contentType, "video/"):
		return media.KindVideo
	}
	return ""
}

func fakeMedia() Media {
	return Media{
		Classify: fakeClassify,
		MediaTypeOf: func(kind Kind, _ *string) kb.MediaType {
			if kind == media.KindPDF {
				return kb.MediaDocument
			}
			return kb.MediaType(kind)
		},
		Split:     fakeSplit,
		PackLines: func(_ *tokenizer.Encoding, text string, _ int) []string { return strings.Split(text, "\n") },
		Sentences: func(_ *tokenizer.Encoding, text string) []string { return strings.SplitAfter(text, ".") },
		JudgePicture: func(data []byte) ([]byte, error) {
			return data, nil
		},
		QueryPicture: func(data []byte, _, _ int) ([]byte, error) { return data, nil },
	}
}

type scoresFunc func(query RerankInput, documents []RerankInput) ([]float64, error)

func (f scoresFunc) Scores(_ context.Context, query RerankInput, documents []RerankInput) ([]float64, error) {
	return f(query, documents)
}

type fixture struct {
	*Service
	store    *fakeStore
	files    *fakeFiles
	embedder *fakeEmbedder
}

// newFixture is a service on fakes, without a database: what asks for the banks row needs newPGFixture.
func newFixture(t *testing.T, env ...string) *fixture {
	t.Helper()
	cfg, err := config.Load(append([]string{"HINDSIGHT_API_LLM_PROVIDER=none"}, env...))
	if err != nil {
		t.Fatal(err)
	}
	return fixtureOn(engine.New(cfg, nil, apikey.None{Schema: "public"}, clock.Real{}))
}

func fixtureOn(e *engine.Engine) *fixture {
	f := &fixture{store: newFakeStore(), files: newFakeFiles(), embedder: &fakeEmbedder{}}
	f.Service = New(Deps{
		Engine: e, Files: f.files, Store: f.store, Media: fakeMedia(),
		Embedder: func() (kb.Embedder, error) { return f.embedder, nil },
		BankConfig: BankConfig{
			Stored: func(raw string) (Overrides, error) { return storedOverrides(raw), nil },
			Resolve: func(o Overrides) kb.Settings {
				s := kb.Settings{TextPassageTokens: 512, ImageTokens: 280, PDFBands: true, PDFPagePixels: 1024, MaxPDFPages: 500}
				if o.TextPassageTokens != nil {
					s.TextPassageTokens = *o.TextPassageTokens
				}
				if o.ImageTokens != nil {
					s.ImageTokens = *o.ImageTokens
				}
				if o.DisabledMediaTypes != nil {
					s.DisabledMediaTypes = *o.DisabledMediaTypes
				}
				return s
			},
			Validate: func(o Overrides, updates *pyjson.OrderedMap) (Overrides, error) {
				if v, ok := updates.Get("text_passage_tokens"); ok {
					o.TextPassageTokens = nil
					if n, ok := v.(int64); ok {
						if n < 16 {
							return o, &engine.ErrValue{Msg: "text_passage_tokens: too small"}
						}
						o.TextPassageTokens = ptr(int(n))
					}
				}
				return o, nil
			},
		},
	})
	f.storedConfig = func(context.Context, string) (string, error) { return "", nil }
	return f
}

func storedOverrides(raw string) Overrides {
	var o Overrides
	if v, err := pyjson.LoadsString(raw); err == nil {
		if m, ok := v.(*pyjson.OrderedMap); ok {
			if n, ok := m.Get("kb_text_passage_tokens"); ok {
				if n, ok := n.(int64); ok {
					o.TextPassageTokens = ptr(int(n))
				}
			}
		}
	}
	return o
}

// put stores texts by document id as pending documents, and answers their work.
func (f *fixture) put(t *testing.T, docs ...[2]string) []work {
	t.Helper()
	var entries []entry
	for _, d := range docs {
		item := &Item{Data: []byte(d[1]), ContentType: "text/markdown", DocumentID: &d[0]}
		entries = append(entries, entry{d[0], item, media.KindText})
	}
	saved, err := f.save(t.Context(), "kb", entries, f.BankConfig.Resolve(Overrides{}))
	if err != nil {
		t.Fatal(err)
	}
	var todo []work
	for _, w := range saved {
		if w != nil {
			todo = append(todo, *w)
		}
	}
	return todo
}

func paragraphs(n int, word string) string {
	return strings.TrimSpace(string(bytes.Repeat([]byte(word+"\n\n"), n)))
}
