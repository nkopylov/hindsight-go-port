//go:build integration

package kbstore

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// testDB migrates fresh schemas and opens a pool with the server's session settings.
func testDB(t testing.TB, schemas ...string) (string, *pool.Pool) {
	t.Helper()
	ctx := context.Background()
	url := dbtest.URL(t)
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	p, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 6, Settings: pool.SessionSettings(&cfg.Static, "test")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	for _, s := range schemas {
		exec(t, p, "DROP SCHEMA IF EXISTS "+s+" CASCADE")
		if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{s}, Configured: s, Dim: 3, RunMigrations: true}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { exec(t, p, "DROP SCHEMA IF EXISTS "+s+" CASCADE") })
	}
	return url, p
}

func exec(t testing.TB, p *pool.Pool, sql string, args ...any) {
	t.Helper()
	c, err := p.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func list(t testing.TB, p *pool.Pool, sql string, args ...any) []string {
	t.Helper()
	c, err := p.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	out, err := queryStrings(context.Background(), c.Conn, sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func addBank(t testing.TB, p *pool.Pool, schema, id, kind string) {
	t.Helper()
	exec(t, p, "INSERT INTO "+schema+".banks (bank_id, name, disposition, mission, internal_id, kind) VALUES ($1, $1, '{}'::jsonb, '', $2, $3)",
		id, ids.NewUUID(), kind)
}

const (
	testSchema = "kbstore_it"
	testDim    = 8
)

func setup(t *testing.T) (*Store, *pool.Pool, context.Context) {
	t.Helper()
	_, p := testDB(t, testSchema)
	ctx := fq.WithSchema(context.Background(), testSchema)
	s := New(p, fq.Names{Configured: "public"}, 0)
	addBank(t, p, testSchema, "kb", "knowledge")
	must(t, s.EnsureReady(ctx, testDim))
	return s, p, ctx
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func get[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T {
		t.Helper()
		must(t, err)
		return v
	}
}

func eq(t testing.TB, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func axis(n int) []float64 {
	v := make([]float64, testDim)
	v[n] = 1
	return v
}

func textPassages(start int, texts ...string) []kb.Passage {
	out := make([]kb.Passage, len(texts))
	for i, s := range texts {
		out[i] = kb.Passage{Index: start + i, Modality: kb.Text, Text: &s, Embedding: axis(0)}
	}
	return out
}

func doc(id, key string) kb.Document {
	return kb.Document{ID: id, Filename: new(id + ".txt"), ContentType: "text/plain", MediaType: kb.MediaText, SizeBytes: 1,
		StorageKey: &key, ContentHash: id, Status: kb.Processing}
}

func ingest(t testing.TB, ctx context.Context, s *Store, bank, id, key string, passages []kb.Passage) {
	t.Helper()
	get(s.PutDocuments(ctx, bank, []kb.Document{doc(id, key)}))(t)
	get(s.ReplacePassages(ctx, bank, []kb.PassageReplacement{{DocumentID: id, Passages: passages, StorageKey: &key}}))(t)
}

func texts(t testing.TB, ctx context.Context, s *Store, id string) []string {
	t.Helper()
	out := []string{}
	for _, p := range get(s.ListPassages(ctx, "kb", []string{id}))(t)[id] {
		out = append(out, *p.Text)
	}
	return out
}

func numbered(prefix string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprint(prefix, i)
	}
	return out
}

func TestTheStoreReadsAndWritesManyDocumentsPerCall(t *testing.T) {
	s, _, ctx := setup(t)
	ingest(t, ctx, s, "kb", "a", "key-a", textPassages(0, "red"))
	ingest(t, ctx, s, "kb", "b", "key-b", textPassages(0, "blue"))
	docs := get(s.GetDocuments(ctx, "kb", []string{"a", "b", "missing"}))(t)
	eq(t, len(docs), 2)

	a, c := docs["a"], docs["b"]
	a.StorageKey, c.ID = new("new-a"), "c"
	eq(t, get(s.PutDocuments(ctx, "kb", []kb.Document{a, c}))(t), map[string]*string{"a": new("key-a"), "c": nil})

	get(s.SetStatuses(ctx, "kb", []kb.StatusUpdate{{DocumentID: "a", Status: kb.Failed, Error: new("boom")}, {DocumentID: "c", Status: kb.Processing}}))(t)
	after := get(s.GetDocuments(ctx, "kb", []string{"a", "c"}))(t)
	eq(t, []string{string(after["a"].Status), *after["a"].Error, string(after["c"].Status)}, []string{"failed", "boom", "processing"})

	eq(t, texts(t, ctx, s, "a"), []string{"red"})
	eq(t, texts(t, ctx, s, "c"), []string{})
	get(s.ReplacePassages(ctx, "kb", []kb.PassageReplacement{{DocumentID: "c", Passages: textPassages(0, "c0", "c1", "c2", "c3")}, {DocumentID: "a"}}))(t)
	in, over, none := kb.PassageRange{DocumentID: "c", First: 1, Last: 2}, kb.PassageRange{DocumentID: "c", First: 3, Last: 9}, kb.PassageRange{DocumentID: "a", Last: 5}
	ranges := get(s.PassageRanges(ctx, "kb", []kb.PassageRange{in, over, none, in}))(t)
	eq(t, []int{len(ranges), len(ranges[in]), len(ranges[over]), len(ranges[none])}, []int{3, 2, 1, 0})
	eq(t, *ranges[in][1].Text+*ranges[over][0].Text, "c2c3")
	eq(t, get(s.GetDocuments(ctx, "kb", []string{"c"}))(t)["c"].Status, kb.Ready)

	eq(t, len(get(s.DeleteDocuments(ctx, "kb", []string{"a", "c", "missing"}))(t)), 2)
}

func TestWritesForAReplacedVersionLeaveTheNewerOneAlone(t *testing.T) {
	s, _, ctx := setup(t)
	ingest(t, ctx, s, "kb", "d", "v1", textPassages(0, "first red"))
	ingest(t, ctx, s, "kb", "d", "v2", textPassages(0, "second blue"))
	eq(t, get(s.SetStatuses(ctx, "kb", []kb.StatusUpdate{{DocumentID: "d", Status: kb.Failed, Error: new("old version broke"), StorageKey: new("gone")}}))(t), []string{})
	got := get(s.ReplacePassages(ctx, "kb", []kb.PassageReplacement{{DocumentID: "d", Passages: textPassages(0, "first red"), StorageKey: new("gone")}}))(t)
	eq(t, got, kb.PassagesReplaced{SkippedDocumentIDs: []string{"d"}})
	d := get(s.GetDocuments(ctx, "kb", []string{"d"}))(t)["d"]
	eq(t, []any{d.Status, d.Error, *d.StorageKey}, []any{kb.Ready, (*string)(nil), "v2"})
	eq(t, texts(t, ctx, s, "d"), []string{"second blue"})
}

func TestStagedPiecesStayOutOfSightUntilTheirCommit(t *testing.T) {
	s, _, ctx := setup(t)
	ingest(t, ctx, s, "kb", "d", "k", textPassages(0, "old blue"))
	early := textPassages(0, "new red one", "new red two")
	early[0].ViewOf = new("model")
	early[1].ExtraVectors = []kb.RoleVector{{Role: "window", Embedding: axis(1)}}
	eq(t, get(s.StagePassages(ctx, "kb", []kb.PassageStage{{DocumentID: "d", Passages: early, StorageKey: new("k")}}))(t), []string{})
	eq(t, get(s.StagePassages(ctx, "kb", []kb.PassageStage{{DocumentID: "d", Passages: textPassages(2, "new red three"), StorageKey: new("k"), Staged: 2}}))(t), []string{})
	eq(t, texts(t, ctx, s, "d"), []string{"old blue"})
	red := kb.Search{Vector: axis(0), TopK: 10, QueryText: new("red"), KeywordWeight: 0.2, TextWeight: 0.6}
	eq(t, len(get(s.Search(ctx, "kb", red))(t).Hits), 1)
	done := get(s.ReplacePassages(ctx, "kb", []kb.PassageReplacement{{DocumentID: "d", Passages: textPassages(3, "new red four"), StorageKey: new("k"), Staged: 3}}))(t)
	eq(t, done, kb.PassagesReplaced{})
	eq(t, texts(t, ctx, s, "d"), []string{"new red one", "new red two", "new red three", "new red four"})
	eq(t, get(s.GetDocuments(ctx, "kb", []string{"d"}))(t)["d"].PassageCount, 4)
	eq(t, *get(s.ListPassages(ctx, "kb", []string{"d"}))(t)["d"][0].ViewOf, "model")
	hits := get(s.Search(ctx, "kb", red))(t).Hits
	eq(t, len(hits), 4)
	for _, h := range hits {
		if h.Explain.Keyword <= 0 {
			t.Errorf("%s: a moved passage must have its keyword index", *h.Passage.Text)
		}
	}
	eq(t, hits[1].Explain.Roles, map[string]float64{"window": 0})
}

func TestAPieceForAReplacedFileIsSkipped(t *testing.T) {
	s, _, ctx := setup(t)
	ingest(t, ctx, s, "kb", "d", "k", textPassages(0, "old blue"))
	eq(t, get(s.StagePassages(ctx, "kb", []kb.PassageStage{{DocumentID: "d", Passages: textPassages(0, "stale red"), StorageKey: new("gone")}}))(t), []string{"d"})
	eq(t, get(s.StagePassages(ctx, "kb", []kb.PassageStage{{DocumentID: "nope", Passages: textPassages(0, "x")}}))(t), []string{"nope"})
}

func TestWhatAnIngestThatNeverCommittedStagedIsDropped(t *testing.T) {
	s, _, ctx := setup(t)
	ingest(t, ctx, s, "kb", "d", "k", textPassages(0, "old blue"))
	stage := func(txt ...string) {
		get(s.StagePassages(ctx, "kb", []kb.PassageStage{{DocumentID: "d", Passages: textPassages(0, txt...), StorageKey: new("k")}}))(t)
	}
	replace := func(staged int, txt ...string) {
		get(s.ReplacePassages(ctx, "kb", []kb.PassageReplacement{{DocumentID: "d", Passages: textPassages(0, txt...), StorageKey: new("k"), Staged: staged}}))(t)
	}
	stage(numbered("lost red ", 5)...)
	stage("kept red")
	replace(1)
	eq(t, texts(t, ctx, s, "d"), []string{"kept red"})
	stage(numbered("lost red ", 5)...)
	replace(0, "one blue", "two blue")
	eq(t, texts(t, ctx, s, "d"), []string{"one blue", "two blue"})

	stage(numbered("lost red ", 3)...)
	get(s.SetStatuses(ctx, "kb", []kb.StatusUpdate{{DocumentID: "d", Status: kb.Failed, Error: new("boom"), StorageKey: new("some-other-key")}}))(t)
	replace(3)
	eq(t, len(texts(t, ctx, s, "d")), 3)
	stage(numbered("lost red ", 3)...)
	get(s.SetStatuses(ctx, "kb", []kb.StatusUpdate{{DocumentID: "d", Status: kb.Failed, Error: new("boom"), StorageKey: new("k")}}))(t)
	replace(3)
	eq(t, texts(t, ctx, s, "d"), []string{})
}

func TestADocumentBiggerThanOneInsertAndOneMoveIsStoredWhole(t *testing.T) {
	s, _, ctx := setup(t)
	all := numbered("part ", 2*insertChunk+3*moveWindow+7)
	get(s.PutDocuments(ctx, "kb", []kb.Document{doc("d", "k")}))(t)
	cut := 3*moveWindow + 1
	get(s.StagePassages(ctx, "kb", []kb.PassageStage{{DocumentID: "d", Passages: textPassages(0, all[:cut]...)}}))(t)
	get(s.ReplacePassages(ctx, "kb", []kb.PassageReplacement{{DocumentID: "d", Passages: textPassages(cut, all[cut:]...), Staged: cut}}))(t)
	eq(t, texts(t, ctx, s, "d"), all)
	eq(t, get(s.GetDocuments(ctx, "kb", []string{"d"}))(t)["d"].PassageCount, len(all))
}

func TestStaleMediaKeysAreThoseNoNewPassageReuses(t *testing.T) {
	s, _, ctx := setup(t)
	pages := func(keys ...string) []kb.Passage {
		out := make([]kb.Passage, len(keys))
		for i, k := range keys {
			out[i] = kb.Passage{Index: i, Modality: kb.Image, Page: new(i + 1), MediaKey: &k, Embedding: axis(0)}
		}
		return out
	}
	ingest(t, ctx, s, "kb", "d", "k", pages("m1", "m2", "m3"))
	got := get(s.ReplacePassages(ctx, "kb", []kb.PassageReplacement{{DocumentID: "d", Passages: pages("m2", "m4")}}))(t)
	eq(t, got, kb.PassagesReplaced{StaleMediaKeys: []string{"m1", "m3"}})
	keys := get(s.MediaKeys(ctx, "kb", []string{"d"}))(t)
	slices.Sort(keys)
	eq(t, keys, []string{"m2", "m4"})
}

func TestTagFiltersFollowMemoryRecallRules(t *testing.T) {
	s, _, ctx := setup(t)
	for id, tg := range map[string][]string{"none": nil, "a": {"a"}, "ab": {"a", "b"}, "c": {"c"}} {
		d := doc(id, id)
		d.Tags = tg
		get(s.PutDocuments(ctx, "kb", []kb.Document{d}))(t)
		get(s.ReplacePassages(ctx, "kb", []kb.PassageReplacement{{DocumentID: id, Passages: textPassages(0, "red "+id)}}))(t)
	}
	search := func(f kb.Filters) string {
		var out []string
		for _, h := range get(s.Search(ctx, "kb", kb.Search{Vector: axis(0), TopK: 10, Filters: f}))(t).Hits {
			out = append(out, h.Document.ID)
		}
		return strings.Join(out, " ")
	}
	leaf := func(m tags.Match, tg ...string) tags.Group { return tags.Group{Kind: tags.Leaf, Tags: tg, Match: m} }
	not := leaf(tags.AnyStrict, "b")
	for _, c := range []struct {
		f    kb.Filters
		want string
	}{
		{kb.Filters{}, "a ab c none"},
		{kb.Filters{Tags: []string{"a"}}, "a ab none"},
		{kb.Filters{Tags: []string{"a", "b"}, TagsMatch: tags.All}, "ab none"},
		{kb.Filters{Tags: []string{"a"}, TagsMatch: tags.AnyStrict}, "a ab"},
		{kb.Filters{Tags: []string{"a"}, TagsMatch: tags.Exact}, "a"},
		{kb.Filters{TagsMatch: tags.Exact}, "none"},
		{kb.Filters{TagGroups: []tags.Group{leaf(tags.AnyStrict, "a"), {Kind: tags.Not, Filter: &not}}}, "a"},
		{kb.Filters{DocumentIDs: []string{"c", "a"}, MediaTypes: []string{"text"}}, "a c"},
		{kb.Filters{MediaTypes: []string{"image"}}, ""},
	} {
		if got := search(c.f); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.f, got, c.want)
		}
	}
}

func TestKeywordsMatchRareWordsInEveryLanguage(t *testing.T) {
	s, _, ctx := setup(t)
	add := func(id, text string) { ingest(t, ctx, s, "kb", id, id, textPassages(0, text)) }
	add("en-hit", "The gateway returns the code zx4417 when the token of the session has ended.")
	add("en-miss", "The gateway returns a timeout when the upstream of the session has ended.")
	add("fr-hit", "La passerelle renvoie le code zx4417 quand le jeton de la session est fini.")
	add("ja-hit", "ゲートウェイ zx4417")
	for n := range 8 {
		add(fmt.Sprint("filler-", n), fmt.Sprintf("The state of the system is the same as the state of the log %d.", n))
	}
	trace := &kb.SearchTrace{}
	got := get(s.Search(ctx, "kb", kb.Search{Vector: axis(0), TopK: 20, QueryText: new("what does the code zx4417 of the gateway mean"),
		KeywordWeight: 0.2, TextWeight: 0.6, Trace: trace}))(t)
	eq(t, got.Hits[0].Document.ID, "en-hit")
	for _, w := range trace.KeywordTerms {
		if w.Term == "the" || w.Term == "of" {
			t.Errorf("common word %q took part", w.Term)
		}
	}
	keyword := map[string]float64{}
	for _, h := range trace.Scored {
		keyword[h.Document.ID] = h.Explain.Keyword
	}
	if keyword["fr-hit"] <= 0 || keyword["ja-hit"] <= 0 || keyword["filler-0"] != 0 {
		t.Errorf("keyword scores %v", keyword)
	}
	for _, phase := range []string{"store.candidates_sql", "store.score"} {
		if trace.Seconds[phase] <= 0 {
			t.Errorf("no time for %s", phase)
		}
	}
}

func TestARareWordStaysNextToAMuchRarerName(t *testing.T) {
	s, _, ctx := setup(t)
	all := []string{"zorblat termination fee"}
	for n := range 30 {
		all = append(all, fmt.Sprint("termination clause ", n))
	}
	for n := range 269 {
		all = append(all, fmt.Sprint("filler line ", n))
	}
	ingest(t, ctx, s, "kb", "d", "d", textPassages(0, all...))
	trace := &kb.SearchTrace{}
	get(s.Search(ctx, "kb", kb.Search{Vector: axis(0), TopK: 5, QueryText: new("zorblat termination"), KeywordWeight: 0.2, Trace: trace}))(t)
	if w := trace.KeywordTerms; len(w) != 2 || w[0].Term != "termination" || w[1].IDF <= 2*w[0].IDF || w[0].IDF < 2 {
		t.Errorf("terms %v", w)
	}
}

func TestOnlyAKnowledgeBankIsSearched(t *testing.T) {
	s, p, ctx := setup(t)
	addBank(t, p, testSchema, "memory", "memory")
	for _, bank := range []string{"memory", "missing"} {
		if _, err := s.Search(ctx, bank, kb.Search{Vector: axis(0), TopK: 5}); !errors.Is(err, kb.ErrNotKnowledgeBank) {
			t.Errorf("%s: %v", bank, err)
		}
	}
	got, err := s.Search(ctx, "kb", kb.Search{Vector: axis(0), TopK: 5})
	if err != nil || len(got.Hits) != 0 {
		t.Errorf("an empty bank has no hits: %v %v", got, err)
	}
}

func TestASmallBankFindsItsPassagesNextToABigOne(t *testing.T) {
	s, p, ctx := setup(t)
	addBank(t, p, testSchema, "big", "knowledge")
	must(t, s.BankCreated(ctx, "big"))
	exec(t, p, "INSERT INTO "+testSchema+".kb_documents (bank_id, document_id, content_type, media_type, content_hash, passage_count) VALUES ('big', 'd', 't', 'text', 'h', 3000)")
	exec(t, p, "INSERT INTO "+testSchema+".kb_passages (bank_id, document_id, idx, modality, embedding) "+
		"SELECT 'big', 'd', i, 'text', '[1,1,1,1,1,1,1,1]'::vector FROM generate_series(1, 3000) i")
	exec(t, p, "ANALYZE "+testSchema+".kb_passages")
	for i := range 3 {
		ingest(t, ctx, s, "kb", fmt.Sprint("s", i), "k", []kb.Passage{{Modality: kb.Image, Embedding: axis(i)}})
	}
	eq(t, len(get(s.Search(ctx, "kb", kb.Search{Vector: axis(0), TopK: 100}))(t).Hits), 3)
}

func TestEachBankHasItsOwnVectorIndexes(t *testing.T) {
	s, p, ctx := setup(t)
	addBank(t, p, testSchema, "other", "knowledge")
	must(t, s.BankCreated(ctx, "other"))
	must(t, s.BankCreated(ctx, "other"))
	indexes := func(bank string) []string {
		return list(t, p, "SELECT indexname FROM pg_indexes WHERE schemaname = $1 AND indexname = ANY($2::text[]) AND indexdef LIKE '% USING hnsw %' ORDER BY 1",
			testSchema, []string{bankIndex("idx_kbp_emb_", bank), bankIndex("idx_kbv_emb_", bank)})
	}
	eq(t, len(indexes("kb")), 2)
	eq(t, len(indexes("other")), 2)
	must(t, s.BankDeleted(ctx, "kb"))
	eq(t, len(indexes("kb")), 0)
	eq(t, len(indexes("other")), 2)

	exec(t, p, fmt.Sprintf("CREATE INDEX idx_kbp_emb_x ON %s.kb_passages USING ivfflat (embedding vector_cosine_ops)", testSchema))
	must(t, New(p, fq.Names{Configured: "public"}, 0).EnsureReady(ctx, testDim))
	eq(t, len(indexes("kb")), 2)
	eq(t, list(t, p, "SELECT indexname FROM pg_indexes WHERE schemaname = $1 AND indexname = 'idx_kbp_emb_x'", testSchema), []string{})
}

func TestTheDimensionIsPinnedWhileThereArePassages(t *testing.T) {
	s, p, ctx := setup(t)
	fresh := func() *Store { return New(p, fq.Names{Configured: "public"}, 0) }
	must(t, fresh().EnsureReady(ctx, 2500))
	must(t, fresh().EnsureReady(ctx, testDim))
	ingest(t, ctx, s, "kb", "d", "k", textPassages(0, "red"))
	err := fresh().EnsureReady(ctx, 9)
	if err == nil || err.Error() != "Knowledge banks hold 1 passages embedded at 8 dimensions, but the configured knowledge embedder makes 9. "+
		"Use a model with 8 dimensions (HINDSIGHT_API_KB_EMBEDDINGS_DIMENSIONS) or delete the knowledge banks and write them again." {
		t.Errorf("%v", err)
	}
	must(t, fresh().EnsureReady(ctx, testDim))
	err = fresh().EnsureReady(fq.WithSchema(ctx, "kbstore_none"), testDim)
	if err == nil {
		t.Error("a schema without the tables is not ready")
	}
}

func TestConcurrentFirstUse(t *testing.T) {
	s, p, ctx := setup(t)
	exec(t, p, "DROP INDEX "+testSchema+"."+bankIndex("idx_kbp_emb_", "kb"))
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if err := New(p, s.names, 0).EnsureReady(ctx, 16); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	eq(t, len(list(t, p, "SELECT indexname FROM pg_indexes WHERE schemaname = $1 AND indexname = $2", testSchema, bankIndex("idx_kbp_emb_", "kb"))), 1)
}

func TestOverlappingBatchesDoNotDeadlock(t *testing.T) {
	s, _, ctx := setup(t)
	idsUp := numbered("d", 12)
	idsDown := slices.Clone(idsUp)
	slices.Reverse(idsDown)
	var docs []kb.Document
	for _, id := range idsUp {
		docs = append(docs, doc(id, "k"))
	}
	get(s.PutDocuments(ctx, "kb", docs))(t)
	down := slices.Clone(docs)
	slices.Reverse(down)
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Go(func() {
			order, ds := idsUp, docs
			if w%2 == 1 {
				order, ds = idsDown, down
			}
			for range 15 {
				var up []kb.StatusUpdate
				var repl []kb.PassageReplacement
				for _, id := range order {
					up = append(up, kb.StatusUpdate{DocumentID: id, Status: kb.Processing})
					repl = append(repl, kb.PassageReplacement{DocumentID: id, Passages: textPassages(0, "x")})
				}
				if _, err := s.SetStatuses(ctx, "kb", up); err != nil {
					t.Error(err)
				}
				if _, err := s.ReplacePassages(ctx, "kb", repl); err != nil {
					t.Error(err)
				}
				if _, err := s.PutDocuments(ctx, "kb", ds); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
}

func TestDeletingInBatchesSkipsHeldDocuments(t *testing.T) {
	s, p, ctx := setup(t)
	for _, id := range numbered("d", 5) {
		ingest(t, ctx, s, "kb", id, id, textPassages(0, "x"))
	}
	c := get(p.Acquire(ctx))(t)
	defer c.Release()
	must(t, c.Transaction(ctx, func(ctx context.Context) error {
		if _, err := c.Exec(ctx, "SELECT 1 FROM "+testSchema+".kb_documents WHERE document_id = 'd1' FOR UPDATE"); err != nil {
			return err
		}
		for _, want := range []int{2, 2, 0} {
			eq(t, get(s.DeleteSomeDocuments(ctx, "kb", 2))(t), want)
		}
		return nil
	}))
	eq(t, get(s.DeleteSomeDocuments(ctx, "kb", 2))(t), 1)
}

func TestStatsAndTimeseriesCountDocumentsAndPassages(t *testing.T) {
	s, _, ctx := setup(t)
	eq(t, get(s.BankStats(ctx, []string{"kb"}))(t)["kb"].LastDocumentAt, (*time.Time)(nil))
	for i, m := range []kb.MediaType{kb.MediaDocument, kb.MediaImage} {
		d := doc(string(m), "k")
		d.MediaType, d.ContentTokens, d.Tags = m, 10, []string{"t", string(m)}
		get(s.PutDocuments(ctx, "kb", []kb.Document{d}))(t)
		get(s.ReplacePassages(ctx, "kb", []kb.PassageReplacement{{DocumentID: d.ID, Passages: textPassages(0, numbered("p", 2-i)...)}}))(t)
	}
	get(s.PutDocuments(ctx, "kb", []kb.Document{doc("wait", "k")}))(t)
	st := get(s.BankStats(ctx, []string{"kb"}))(t)["kb"]
	eq(t, []int{st.DocumentCount, st.PassageCount, st.ContentTokens, st.ReadyCount, st.PendingCount, st.FailedCount}, []int{3, 3, 20, 2, 1, 0})
	since := clock.Real{}.Now().Add(-48 * time.Hour)
	count := func(media *string) (docs, passages int) {
		for _, b := range get(s.Timeseries(ctx, "kb", since, "day", media))(t) {
			docs, passages = docs+b.Documents, passages+b.Passages
		}
		return docs, passages
	}
	d, n := count(nil)
	eq(t, []int{d, n}, []int{3, 3})
	d, n = count(new("document"))
	eq(t, []int{d, n}, []int{1, 2})
	page := get(s.ListTags(ctx, "kb", new("*"), 2, 0))(t)
	eq(t, page, kb.TagPage{Tags: []kb.TagCount{{Tag: "t", Documents: 2}, {Tag: "document", Documents: 1}}, Total: 3})
}
