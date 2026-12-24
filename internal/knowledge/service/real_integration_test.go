//go:build integration

package service_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/filestore"
	"github.com/nkopylov/hindsight-go-port/internal/filestore/s3test"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kbstore"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/media"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/service"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

var axes = []string{"red", "blue", "key", "password", "invoice", "audio", "video", "green"}

// axisEmbedder is FakeEmbedder of the upstream tests: a text by its count of eight words, a picture by its colour.
type axisEmbedder struct {
	mu    sync.Mutex
	calls []kb.Input
}

func (*axisEmbedder) Provider() string { return "fake" }
func (*axisEmbedder) Model() string    { return "fake" }
func (*axisEmbedder) Modalities() map[kb.Modality]bool {
	return map[kb.Modality]bool{kb.Text: true, kb.Image: true, kb.Audio: true, kb.Video: true}
}
func (*axisEmbedder) Dimension(context.Context) (int, error) { return 768, nil }

func addText(v []float64, text string) {
	for i, axis := range axes {
		v[i] += float64(strings.Count(strings.ToLower(text), axis))
	}
}

func addPicture(v []float64, data []byte) error {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return err
	}
	b := img.Bounds()
	r, g, bl, _ := img.At((b.Min.X+b.Max.X)/2, (b.Min.Y+b.Max.Y)/2).RGBA()
	v[0], v[1], v[7] = v[0]+float64(r)/0xffff, v[1]+float64(bl)/0xffff, v[7]+float64(g)/0xffff
	return nil
}

func normed(v []float64) []float64 {
	sum := 0.0
	for _, x := range v {
		sum += x * x
	}
	for i := range v {
		if sum == 0 {
			v[i] = 1 / math.Sqrt(float64(len(v)))
		} else {
			v[i] /= math.Sqrt(sum)
		}
	}
	return v
}

func (e *axisEmbedder) EmbedDocuments(_ context.Context, items []kb.Input) ([][]float64, error) {
	e.mu.Lock()
	e.calls = append(e.calls, items...)
	e.mu.Unlock()
	out := make([][]float64, len(items))
	for i, in := range items {
		v := make([]float64, 768)
		if in.Modality == kb.Text {
			addText(v, *in.Text)
		} else if in.Modality != kb.Image {
			addText(v, string(in.Modality))
		} else if err := addPicture(v, in.Data); err != nil {
			return nil, err
		}
		out[i] = normed(v)
	}
	return out, nil
}

func (e *axisEmbedder) EmbedQuery(_ context.Context, q kb.QueryInput) ([]float64, error) {
	v := make([]float64, 768)
	if q.Text != nil {
		addText(v, *q.Text)
	}
	if q.Image != nil {
		if err := addPicture(v, q.Image); err != nil {
			return nil, err
		}
	}
	if q.Video != nil {
		addText(v, "video")
	}
	return normed(v), nil
}

// newRealAPI is newDBAPI on the real store, file storage and splitters.
func newRealAPI(t *testing.T, env ...string) (*dbAPI, *axisEmbedder) {
	t.Helper()
	e := &axisEmbedder{}
	return newDBAPIWith(t, func(a *dbAPI) {
		names := a.Engine.Names
		a.Store = kbstore.New(a.pool, names, time.Second)
		a.Service.Files = filestore.Open(&a.Engine.Config.Static, a.pool, names)
		a.Media = service.FileMedia(&a.Engine.Config.Static)
		a.Embedder = func() (kb.Embedder, error) { return e, nil }
	}, env...), e
}

func (a *dbAPI) ingest(items ...map[string]any) {
	a.t.Helper()
	body, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		a.t.Fatal(err)
	}
	a.ok("POST", "/"+a.bank+"/ingest", string(body))
}

func (a *dbAPI) send202(request string, files ...upload) error {
	a.t.Helper()
	if st, answer := a.upload(a.bank, request, files...); st != 202 {
		a.t.Fatalf("%d %v", st, answer)
	}
	return a.run()
}

func (a *dbAPI) search(body map[string]any) map[string]any {
	a.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		a.t.Fatal(err)
	}
	return a.ok("POST", "/"+a.bank+"/search", string(raw))
}

func values(list any, key string) []any {
	out := []any{}
	for _, x := range list.([]any) {
		out = append(out, x.(map[string]any)[key])
	}
	return out
}

func (a *dbAPI) found(body map[string]any) []string {
	a.t.Helper()
	out := []string{}
	for _, id := range values(a.search(body)["results"], "document_id") {
		out = append(out, id.(string))
	}
	slices.Sort(out)
	return out
}

func picture(r, g, b uint8) string {
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{r, g, b, 255}), image.Point{}, draw.Src)
	var out bytes.Buffer
	_ = png.Encode(&out, img)
	return out.String()
}

// colouredPDF has one page of one colour each.
func colouredPDF(colours ...[3]float64) string {
	var kids, objects []string
	for i, c := range colours {
		page := 3 + 2*i
		kids = append(kids, fmt.Sprintf("%d 0 R", page))
		stream := fmt.Sprintf("%g %g %g rg 0 0 200 280 re f", c[0], c[1], c[2])
		objects = append(objects, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 280] /Contents %d 0 R >>", page+1),
			fmt.Sprintf("<< /Length %d >>stream\n%s\nendstream", len(stream), stream))
	}
	objects = append([]string{"<< /Type /Catalog /Pages 2 0 R >>",
		fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(kids))}, objects...)
	out := "%PDF-1.4\n"
	xref := fmt.Sprintf("xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for i, o := range objects {
		xref += fmt.Sprintf("%010d 00000 n \n", len(out))
		out += fmt.Sprintf("%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	return out + xref + fmt.Sprintf("trailer << /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF", len(objects)+1, len(out))
}

var redPDF, twoPages = colouredPDF([3]float64{1, 0, 0}), colouredPDF([3]float64{1, 0, 0}, [3]float64{0, 0, 1})

// Upstream test_files_become_passages_that_search_finds_by_meaning.
func TestRealFilesBecomePassagesThatSearchFinds(t *testing.T) {
	a, _ := newRealAPI(t)
	if err := a.send202(`{"files":[{"document_id":"manual","tags":["v2"]},{"document_id":"photo"}]}`,
		upload{"manual.pdf", "application/pdf", twoPages}, upload{"photo.png", "image/png", picture(10, 240, 10)}); err != nil {
		t.Fatal(err)
	}
	a.ingest(map[string]any{"document_id": "faq", "text": "To rotate a key open settings. key key", "filename": "faq.md"})
	detail := a.ok("GET", "/"+a.bank+"/documents/manual", "")
	same(t, "manual", pick(detail, "status", "media_type", "passage_count"), []any{"ready", "document", 2.0})
	same(t, "pages", values(detail["passages"], "page"), []any{1.0, 2.0})
	first := func(body map[string]any) map[string]any {
		return a.search(body)["results"].([]any)[0].(map[string]any)
	}
	top := first(map[string]any{"query": "red"})
	same(t, "red", pick(top, "document_id", "page", "media_type"), []any{"manual", 1.0, "document"})
	same(t, "blue", first(map[string]any{"query": "blue"})["page"], 2.0)
	same(t, "green", first(map[string]any{"query": "green"})["document_id"], "photo")
	same(t, "key", first(map[string]any{"query": "how do I rotate a key"})["document_id"], "faq")
	byImage := first(map[string]any{"query_image": base64.StdEncoding.EncodeToString([]byte(picture(0, 0, 255)))})
	same(t, "by image", pick(byImage, "document_id", "page"), []any{"manual", 2.0})
	media := a.send(httptest.NewRequest("GET", top["passage_url"].(string), nil))
	if _, err := png.Decode(media.Body); err != nil || media.Header().Get("Content-Type") != "image/png" {
		t.Errorf("passage media: %v %v", err, media.Header())
	}
	original := a.send(httptest.NewRequest("GET", top["document_url"].(string), nil))
	same(t, "original", original.Body.String() == twoPages, true)
	bank := a.ok("GET", "/"+a.bank, "")
	same(t, "bank", pick(bank, "document_count", "passage_count", "ready_count"), []any{3.0, 4.0, 3.0})
	same(t, "by type", bank["documents_by_media_type"], map[string]any{"document": 1.0, "image": 1.0, "text": 1.0})

	sums := func(query string) []any {
		documents, passages := 0.0, 0.0
		for _, b := range a.ok("GET", "/"+a.bank+"/stats/timeseries"+query, "")["buckets"].([]any) {
			documents += b.(map[string]any)["documents"].(float64)
			passages += b.(map[string]any)["passages"].(float64)
		}
		return []any{documents, passages}
	}
	for query, want := range map[string][]any{"": {3.0, 4.0}, "?period=1d": {3.0, 4.0}, "?media_type=document": {1.0, 2.0}} {
		same(t, "timeseries"+query, sums(query), want)
	}
}

func TestRealFilesInS3(t *testing.T) {
	bucket := s3test.New(t)
	a, _ := newRealAPI(t, bucket.Environ()...)
	if err := a.send202(`{"files":[{"document_id":"manual"}]}`, upload{"manual.pdf", "application/pdf", twoPages}); err != nil {
		t.Fatal(err)
	}
	top := a.search(map[string]any{"query": "red"})["results"].([]any)[0].(map[string]any)
	media := a.send(httptest.NewRequest("GET", top["passage_url"].(string), nil))
	if _, err := png.Decode(media.Body); err != nil {
		t.Errorf("passage media: %v %v", err, media.Header())
	}
	original := a.send(httptest.NewRequest("GET", top["document_url"].(string), nil))
	same(t, "original", original.Body.String() == twoPages, true)
	stored := bucket.Keys()
	if len(stored) != 3 || !strings.Contains(stored[0], a.bank) {
		t.Errorf("stored %q", stored)
	}
	same(t, "in Postgres", a.column("SELECT storage_key FROM "+table("file_storage")+" WHERE storage_key LIKE '%' || $1 || '%'", a.bank), []string(nil))
	a.ok("DELETE", "/"+a.bank, "")
	same(t, "left", len(bucket.Keys()), 0)
}

// Upstream test_tags_match_and_tag_groups_follow_memory_recall_rules, test_search_filters_combine_as_and and
// test_tags_list_counts_documents_most_used_first_and_filters_by_wildcard.
func TestRealFilters(t *testing.T) {
	a, _ := newRealAPI(t)
	a.ingest(map[string]any{"document_id": "a", "text": "red one", "tags": []string{"cloud", "v2"}},
		map[string]any{"document_id": "b", "text": "red two", "tags": []string{"oss"}}, map[string]any{"document_id": "c", "text": "red three"})
	strict := func(tags ...string) map[string]any { return map[string]any{"tags": tags, "match": "any_strict"} }
	fuzzy := map[string]any{"tags": []string{"clouds"}, "match": "any_strict", "resolve": "fuzzy"}
	for i, c := range []struct {
		body map[string]any
		want []string
	}{
		{map[string]any{"tags": []string{"oss"}}, []string{"b", "c"}},
		{map[string]any{"tags": []string{"oss"}, "tags_match": "any_strict"}, []string{"b"}},
		{map[string]any{"tags": []string{"cloud", "v2"}, "tags_match": "all"}, []string{"a", "c"}},
		{map[string]any{"tags": []string{"cloud", "v2"}, "tags_match": "all_strict"}, []string{"a"}},
		{map[string]any{"tags": []string{"cloud"}, "tags_match": "exact"}, []string{}},
		{map[string]any{"tags": []string{"v2", "cloud"}, "tags_match": "exact"}, []string{"a"}},
		{map[string]any{"tags": []string{}, "tags_match": "exact"}, []string{"c"}},
		{map[string]any{"tag_groups": []any{map[string]any{"or": []any{strict("oss"), strict("v2")}}}}, []string{"a", "b"}},
		{map[string]any{"tag_groups": []any{map[string]any{"not": strict("oss")}}}, []string{"a", "c"}},
		{map[string]any{"tag_groups": []any{map[string]any{"and": []any{strict("cloud"), map[string]any{"not": strict("oss")}}}}}, []string{"a"}},
		{map[string]any{"tag_groups": []any{fuzzy}}, []string{"a"}},
		{map[string]any{"tags": []string{"oss"}, "tags_match": "any", "tag_groups": []any{map[string]any{"not": strict("oss")}}}, []string{"c"}},
		{map[string]any{"document_ids": []string{"a", "b"}, "tags": []string{"oss"}}, []string{"b"}},
		{map[string]any{"document_ids": []string{"nope"}}, []string{}},
		{map[string]any{"media_types": []string{"audio"}}, []string{}},
	} {
		c.body["query"] = "red"
		same(t, fmt.Sprintf("filter %d", i), a.found(c.body), c.want)
	}
	page := a.ok("GET", "/"+a.bank+"/tags?q=*O*&limit=1&offset=1", "")
	same(t, "tags", page, map[string]any{"items": []any{map[string]any{"tag": "oss", "count": 1.0}}, "total": 2.0, "limit": 1.0, "offset": 1.0})
	for query, want := range map[string][]any{"": {"a", "b", "c"}, "?tags=oss&tags=v2": {"a", "b"}, "?q=B": {"b"}, "?status=failed": {}, "?media_type=text&limit=501": {"a", "b", "c"}} {
		got := values(a.ok("GET", "/"+a.bank+"/documents"+query, "")["documents"], "document_id")
		slices.SortFunc(got, func(x, y any) int { return strings.Compare(x.(string), y.(string)) })
		same(t, "documents"+query, got, want)
	}
}

func paragraphsOf(text string) (out []int) {
	for i := range 10 {
		if strings.Contains(text, fmt.Sprintf("Paragraph %d:", i)) {
			out = append(out, i)
		}
	}
	return out
}

// Upstream test_text_hits_come_back_with_neighbours_and_overlapping_windows_merge.
func TestRealTextHitsComeWithTheirNeighbours(t *testing.T) {
	a, _ := newRealAPI(t)
	a.ok("PATCH", "/"+a.bank+"/config", `{"updates":{"text_passage_tokens":256}}`)
	var texts []string
	for i := range 10 {
		word := "filler "
		if i == 4 || i == 5 {
			word = "invoice "
		}
		texts = append(texts, fmt.Sprintf("Paragraph %d: ", i)+strings.Repeat(word, 180))
	}
	a.ingest(map[string]any{"document_id": "long", "text": strings.Join(texts, "\n\n"), "filename": "long.md"})
	enc, err := tokenizer.Get(a.Engine.Config.Static.TokenizerEncoding)
	if err != nil {
		t.Fatal(err)
	}
	weight, all := map[int]int{}, 0
	for i, text := range values(a.ok("GET", "/"+a.bank+"/documents/long", "")["passages"], "text") {
		weight[i] = enc.Count(text.(string))
		all += weight[i]
	}
	runs := func(maxTokens int) (out [][]int) {
		for _, text := range values(a.search(map[string]any{"query": "invoice", "max_tokens": maxTokens})["results"], "text") {
			out = append(out, paragraphsOf(text.(string)))
		}
		return out
	}
	narrow := runs(weight[3] + weight[4] + weight[5] + weight[6])
	if first := narrow[0]; len(first) != 3 || !slices.Contains(first, 4) || !slices.Contains(first, 5) || len(slices.Concat(narrow...)) != 4 {
		t.Errorf("room for four: %v", narrow)
	}
	wide := slices.Concat(runs(all)...)
	slices.Sort(wide)
	same(t, "room for all", wide, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9})
	same(t, "no room", len(runs(1)), 0)
}

// Upstream test_a_traced_search_explains_every_rank_and_what_the_budget_kept.
func TestRealTrace(t *testing.T) {
	a, _ := newRealAPI(t)
	a.ok("PATCH", "/"+a.bank+"/config", `{"updates":{"text_passage_tokens":256}}`)
	var texts []string
	for i := range 10 {
		words := "this is the filler of it "
		if i == 4 {
			words = "the invoice is in the box "
		}
		texts = append(texts, fmt.Sprintf("Paragraph %d: ", i)+strings.Repeat(words, 30))
	}
	a.ingest(map[string]any{"document_id": "long", "text": strings.Join(texts, "\n\n"), "filename": "long.md"})
	trace := a.search(map[string]any{"query": "invoice", "max_tokens": 1200, "trace": true})["trace"].(map[string]any)
	if _, ok := trace["keyword_terms"].(map[string]any)["invoice"]; !ok {
		t.Errorf("terms %v", trace["keyword_terms"])
	}
	for _, phase := range []string{"open_bank", "embed", "store.search", "store.candidates_sql", "store.score", "store.context_sql", "context"} {
		if _, ok := trace["timings_ms"].(map[string]any)[phase]; !ok {
			t.Errorf("no %s in %v", phase, trace["timings_ms"])
		}
	}
	top := trace["hits"].([]any)[0].(map[string]any)
	same(t, "top", pick(top, "index", "result_rank", "outcome"), []any{4.0, 1.0, "returned"})
	outcomes := values(trace["hits"], "outcome")
	if !slices.Contains(outcomes, any("merged")) || !slices.Contains(outcomes, any("over_budget")) {
		t.Errorf("outcomes %v", outcomes)
	}
	same(t, "arms", values(trace["candidate_searches"], "name"), []any{"vector", "extra_vectors", "keyword", "document"})
	steps := trace["budget_steps"].([]any)
	same(t, "first step", pick(steps[0].(map[string]any), "action", "rank", "first", "last"), []any{"window", 1.0, 3.0, 5.0})
	same(t, "total", steps[len(steps)-1].(map[string]any)["total"], trace["tokens_used"])
}

// Upstream test_a_file_that_fails_for_good_is_not_kept, test_a_bad_document_fails_alone_and_a_sync_ingest_reports_it,
// test_a_text_with_a_nul_byte_is_stored_and_spares_its_batch and test_one_document_over_the_memory_budget_goes_in_staged_pieces.
func TestRealIngestOutcomes(t *testing.T) {
	a, _ := newRealAPI(t, "HINDSIGHT_API_KB_INGEST_MEMORY_BUDGET_MB=1")
	err := a.send202(`{"files":[{"document_id":"broken"},{"document_id":"fine"},{"document_id":"song"}]}`,
		upload{"x.pdf", "application/pdf", "%PDF-1.4 cut off"}, upload{"y.pdf", "application/pdf", redPDF}, upload{"z.mp3", "audio/mpeg", "ID3"})
	if err == nil || !strings.Contains(err.Error(), "2 of 3 documents failed; 'broken': unreadable PDF") {
		t.Errorf("batch error %v", err)
	}
	for id, want := range map[string][]any{"broken": {"failed", false}, "fine": {"ready", true}, "song": {"failed", false}} {
		same(t, id, pick(a.ok("GET", "/"+a.bank+"/documents/"+id, ""), "status", "has_original"), want)
	}
	a.refused("GET", "/"+a.bank+"/documents/broken/file", "", 404, "")
	files := a.column("SELECT storage_key FROM "+table("file_storage")+" WHERE storage_key LIKE '%' || $1 || '%'", a.bank)
	for _, key := range files {
		if strings.HasSuffix(key, "x.pdf") || strings.HasSuffix(key, "z.mp3") {
			t.Errorf("kept %s", key)
		}
	}
	a.refused("POST", "/"+a.bank+"/ingest", `{"items":[{"document_id":"ok1","text":"red"},{"document_id":"bad","text":" \n "},{"document_id":"nul","text":"debt\u0000 ratio"}]}`,
		400, "1 of 3 documents failed; 'bad'")
	same(t, "ok1", a.ok("GET", "/"+a.bank+"/documents/ok1", "")["status"], "ready")
	same(t, "nul", values(a.ok("GET", "/"+a.bank+"/documents/nul", "")["passages"], "text"), []any{"debt ratio"})

	a.ingest(map[string]any{"document_id": "big", "text": "a long report about red " + strings.Repeat("word ", 400_000)})
	big := a.ok("GET", "/"+a.bank+"/documents/big", "")
	passages := big["passages"].([]any)
	if big["status"] != "ready" || int(big["passage_count"].(float64)) != len(passages) || len(passages) < 500 {
		t.Errorf("big: %v %v, %d passages", big["status"], big["passage_count"], len(passages))
	}
	for i, n := range values(passages, "index") {
		if n != float64(i) {
			t.Fatalf("passage %d is %v", i, n)
		}
	}
	same(t, "delete", a.ok("DELETE", "/"+a.bank, ""), map[string]any{"deleted": true})
	same(t, "files left", a.column("SELECT storage_key FROM "+table("file_storage")+" WHERE storage_key LIKE '%' || $1 || '%'", a.bank), []string(nil))
	a.refused("POST", "/"+a.bank+"/search", `{"query":"red"}`, 404, "not found")
	a.refused("POST", "/missing-"+ids.NewUUID().String()+"/search", `{"query":"red"}`, 404, "not found")
}

func clip(t *testing.T, name string, args ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if out, err := exec.Command("ffmpeg", append(append([]string{"-nostdin", "-v", "error"}, args...), path)...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v\n%s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Upstream test_audio_and_video_passages_carry_their_time_ranges_and_clips.
func TestRealAudioAndVideo(t *testing.T) {
	if !media.HasFFmpeg() {
		t.Skip("ffmpeg is not installed")
	}
	a, e := newRealAPI(t, "HINDSIGHT_API_KB_MAX_MEDIA_SECONDS=200")
	t.Setenv("TMPDIR", t.TempDir())
	picture := func(seconds string) []string {
		return []string{"-f", "lavfi", "-i", "testsrc2=s=160x120:r=5:d=" + seconds, "-f", "lavfi", "-i", "sine=r=16000:d=" + seconds}
	}
	err := a.send202(`{"files":[{"document_id":"talk","tags":["t"]},{"document_id":"demo"},{"document_id":"long"}]}`,
		upload{"talk.m4a", "audio/mp4", clip(t, "talk.m4a", "-f", "lavfi", "-i", "sine=r=16000:d=130")},
		upload{"demo.mp4", "video/mp4", clip(t, "demo.mp4", picture("6")...)},
		upload{"long.mp3", "audio/mpeg", clip(t, "long.m4a", "-f", "lavfi", "-i", "sine=r=16000:d=201")})
	if err == nil || !strings.Contains(err.Error(), "documents failed; 'long': media is 201s long; the limit is 200s") {
		t.Errorf("batch error %v", err)
	}
	talk := a.ok("GET", "/"+a.bank+"/documents/talk", "")
	same(t, "talk", pick(talk, "status", "media_type"), []any{"ready", "audio"})
	same(t, "windows", values(talk["passages"], "start_ms"), []any{0.0, 55000.0, 110000.0})
	for _, in := range e.calls {
		if in.Modality == kb.Audio {
			same(t, "embedded", []any{in.MIME, *in.Title, in.Tags}, []any{"audio/mp4", "talk", []string{"t"}})
		}
	}
	hit := a.search(map[string]any{"query": "video"})["results"].([]any)[0].(map[string]any)
	same(t, "hit", pick(hit, "document_id", "media_type", "start_ms"), []any{"demo", "video", 0.0})
	path := hit["passage_url"].(string)
	w := a.send(httptest.NewRequest("GET", path[strings.LastIndex(path, "/v1/"):], nil))
	if w.Code != 200 || w.Header().Get("Content-Type") != "video/mp4" || w.Body.Len() < 1000 {
		t.Errorf("clip %s: %d %s, %d bytes", path, w.Code, w.Header().Get("Content-Type"), w.Body.Len())
	}
	query := base64.StdEncoding.EncodeToString([]byte(clip(t, "q.mp4", picture("3")...)))
	for _, body := range []map[string]any{{"query_video": query}, {"query_video": query, "query": "video"}} {
		if top := a.search(body)["results"].([]any)[0].(map[string]any); top["document_id"] != "demo" {
			t.Errorf("a search by a video finds %v", top["document_id"])
		}
	}
	if left, _ := filepath.Glob(filepath.Join(os.TempDir(), "hs-kb-*")); len(left) > 0 {
		t.Errorf("temporary files are left: %v", left)
	}
}

// Upstream test_tags_the_server_keeps_out_of_embeddings_still_filter and test_keywords_match_rare_words_in_every_language.
func TestRealTagsAndKeywords(t *testing.T) {
	a, e := newRealAPI(t, "HINDSIGHT_API_KB_EMBED_EXCLUDE_TAGS=sync:[0-9a-f]+|sync-version:.*")
	if err := a.send202(`{"files":[{"document_id":"ball","tags":["kit:sports","sync:9f3a","sync-version:7","sync:not-an-id"]}]}`,
		upload{"ball.png", "image/png", picture(200, 90, 20)}); err != nil {
		t.Fatal(err)
	}
	for _, in := range e.calls {
		if in.Modality == kb.Image {
			same(t, "embedded", []any{in.Tags, *in.Title}, []any{[]string{"kit:sports", "sync:not-an-id"}, "ball"})
		}
	}
	same(t, "filter", a.found(map[string]any{"query": "ball", "tags": []string{"sync:9f3a"}}), []string{"ball"})
	items := []map[string]any{
		{"document_id": "en-hit", "text": "The gateway returns the code zx4417 when the token of the session has ended."},
		{"document_id": "en-miss", "text": "The gateway returns a timeout when the upstream of the session has ended."},
		{"document_id": "fr-hit", "text": "La passerelle renvoie le code zx4417 quand le jeton de la session est fini."},
		{"document_id": "ja-hit", "text": "ゲートウェイ zx4417"}}
	for n := range 8 {
		items = append(items, map[string]any{"document_id": fmt.Sprintf("filler-%d", n),
			"text": fmt.Sprintf("The state of the system is the same as the state of the log %d.", n)})
	}
	a.ingest(items...)
	got := a.search(map[string]any{"query": "what does the code zx4417 of the gateway mean", "trace": true, "media_types": []string{"text"}})
	same(t, "first", values(got["results"], "document_id")[0], "en-hit")
	keyword := map[string]float64{}
	for _, h := range got["trace"].(map[string]any)["hits"].([]any) {
		keyword[h.(map[string]any)["document_id"].(string)] = h.(map[string]any)["keyword"].(float64)
	}
	if keyword["fr-hit"] <= 0 || keyword["ja-hit"] <= 0 || keyword["filler-0"] != 0 {
		t.Errorf("keywords %v", keyword)
	}
}
