package embed

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
)

var (
	png = []byte("\x89PNG\r\n\x1a\nred")
	mp4 = []byte("\x00\x00\x00\x18ftypmp42")
)

func ptr[T any](v T) *T { return &v }

type recorder struct {
	*httptest.Server
	mu     sync.Mutex
	paths  []string
	bodies []string
}

func record(t *testing.T, reply func(body string) string) *recorder {
	r := &recorder{}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		b, _ := io.ReadAll(q.Body)
		r.mu.Lock()
		r.paths, r.bodies = append(r.paths, q.URL.Path), append(r.bodies, string(b))
		r.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply(string(b)))
	}))
	t.Cleanup(r.Close)
	return r
}

func build(t *testing.T, memory *embeddings.Client, settings ...string) (kb.Embedder, error) {
	t.Helper()
	environ := []string{"HINDSIGHT_API_LLM_API_KEY=k", "HINDSIGHT_API_RERANKER_PROVIDER=rrf"}
	for _, s := range settings {
		environ = append(environ, "HINDSIGHT_API_"+s)
	}
	cfg, err := config.Load(environ)
	if err != nil {
		t.Fatal(err)
	}
	return New(&cfg.Static, environ, memory)
}

func mustBuild(t *testing.T, settings ...string) kb.Embedder {
	t.Helper()
	e, err := build(t, nil, settings...)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func equal(t *testing.T, name string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\ngot  %v\nwant %v", name, got, want)
	}
}

func voyageReply(body string) string {
	var b struct{ Inputs []any }
	_ = json.Unmarshal([]byte(body), &b)
	out := make([]string, len(b.Inputs))
	for i := range out {
		j, _ := json.Marshal(i)
		out[i] = `{"index": ` + string(j) + `, "embedding": [3.0, 4.0]}`
	}
	return `{"data": [` + strings.Join(out, ",") + `]}`
}

func cohereReply(body string) string {
	var b struct{ Inputs []any }
	_ = json.Unmarshal([]byte(body), &b)
	return `{"embeddings": {"float": [` + strings.TrimSuffix(strings.Repeat("[0.0, 2.0],", len(b.Inputs)), ",") + `]}}`
}

// The tests below are ported from tests/test_knowledge_embedders.py.

func TestVoyageSendsMediaWithItsNameAndTagsInOneInput(t *testing.T) {
	ctx, srv := context.Background(), record(t, voyageReply)
	e := mustBuild(t, "KB_EMBEDDINGS_PROVIDER=voyage", "KB_EMBEDDINGS_API_KEY=k", "KB_EMBEDDINGS_BASE_URL="+srv.URL)
	vectors, err := e.EmbedDocuments(ctx, []kb.Input{
		{Modality: kb.Text, Text: ptr("Keys expire."), Title: ptr("api keys")},
		{Modality: kb.Image, Data: png, MIME: "image/png", Title: ptr("red car"), Tags: []string{"vehicle"}},
		{Modality: kb.Video, Data: mp4, MIME: "video/mp4"},
	})
	if err != nil {
		t.Fatal(err)
	}
	query, err := e.EmbedQuery(ctx, kb.QueryInput{Text: ptr("red car"), Image: png})
	if err != nil {
		t.Fatal(err)
	}
	dim, _ := e.Dimension(ctx)
	equal(t, "vectors", vectors, [][]float64{{0.6, 0.8}, {0.6, 0.8}, {0.6, 0.8}})
	equal(t, "query", query, []float64{0.6, 0.8})
	equal(t, "dimension", dim, 2)
	equal(t, "path", srv.paths[0], "/multimodalembeddings")
	equal(t, "documents", srv.bodies[0], `{"model": "voyage-multimodal-3.5", "input_type": "document", "inputs": [`+
		`{"content": [{"type": "text", "text": "api keys\n\nKeys expire."}]}, `+
		`{"content": [{"type": "text", "text": "red car | vehicle"}, {"type": "image_base64", "image_base64": "data:image/png;base64,iVBORw0KGgpyZWQ="}]}, `+
		`{"content": [{"type": "video_base64", "video_base64": "data:video/mp4;base64,AAAAGGZ0eXBtcDQy"}]}]}`)
	equal(t, "query body", srv.bodies[1], `{"model": "voyage-multimodal-3.5", "input_type": "query", "inputs": [`+
		`{"content": [{"type": "text", "text": "red car"}, {"type": "image_base64", "image_base64": "data:image/png;base64,iVBORw0KGgpyZWQ="}]}]}`)
}

func TestVoyageRefusesAudioAndHonoursTheDimensions(t *testing.T) {
	srv := record(t, voyageReply)
	e := mustBuild(t, "KB_EMBEDDINGS_PROVIDER=voyage", "KB_EMBEDDINGS_API_KEY=k", "KB_EMBEDDINGS_BASE_URL="+srv.URL, "KB_EMBEDDINGS_DIMENSIONS=512")
	_, err := e.EmbedDocuments(context.Background(), []kb.Input{{Modality: kb.Audio, Data: []byte("x"), MIME: "audio/mp4"}})
	unsupported(t, err, "voyage-multimodal-3.5 does not embed audio")
	if _, err := e.EmbedQuery(context.Background(), kb.QueryInput{Text: ptr("q")}); err != nil {
		t.Fatal(err)
	}
	if len(srv.bodies) != 1 || !strings.Contains(srv.bodies[0], `"output_dimension": 512`) {
		t.Errorf("requests %v", srv.bodies)
	}
	equal(t, "modalities", e.Modalities(), map[kb.Modality]bool{kb.Text: true, kb.Image: true, kb.Video: true})
}

func unsupported(t *testing.T, err error, msg string) {
	t.Helper()
	var um *kb.UnsupportedModalityError
	if !errors.As(err, &um) || um.Msg != msg {
		t.Errorf("got %v, want UnsupportedModalityError %s", err, msg)
	}
}

func TestCohereSendsTextsAndCaptionedImagesAsInputs(t *testing.T) {
	ctx, srv := context.Background(), record(t, cohereReply)
	e := mustBuild(t, "KB_EMBEDDINGS_PROVIDER=cohere", "KB_EMBEDDINGS_API_KEY=k", "KB_EMBEDDINGS_BASE_URL="+srv.URL, "KB_EMBEDDINGS_BATCH_SIZE=2")
	texts := slices.Repeat([]kb.Input{{Modality: kb.Text, Text: ptr("t")}}, 100)
	if v, err := e.EmbedDocuments(ctx, texts); err != nil || len(v) != 100 {
		t.Fatal(len(v), err)
	}
	images := slices.Repeat([]kb.Input{{Modality: kb.Image, Data: png, MIME: "image/png", Title: ptr("red")}}, 3)
	v, err := e.EmbedDocuments(ctx, images)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "vectors", v, [][]float64{{0, 1}, {0, 1}, {0, 1}})
	if _, err := e.EmbedQuery(ctx, kb.QueryInput{Text: ptr("red")}); err != nil {
		t.Fatal(err)
	}
	_, err = e.EmbedDocuments(ctx, []kb.Input{{Modality: kb.Video, Data: mp4, MIME: "video/mp4"}})
	unsupported(t, err, "embed-v4.0 does not embed video")
	_, err = e.EmbedQuery(ctx, kb.QueryInput{Text: ptr("q"), Video: mp4})
	unsupported(t, err, "embed-v4.0 does not embed videos")
	var sizes []int
	for _, b := range srv.bodies {
		sizes = append(sizes, strings.Count(b, `"content"`))
	}
	equal(t, "batches", sizes, []int{96, 4, 2, 1, 1})
	equal(t, "path", srv.paths[0], "/embed")
	image := `{"content": [{"type": "text", "text": "red"}, {"type": "image_url", "image_url": {"url": "data:image/png;base64,iVBORw0KGgpyZWQ="}}]}`
	equal(t, "images", srv.bodies[3], `{"model": "embed-v4.0", "input_type": "search_document", "embedding_types": ["float"], "inputs": [`+image+`]}`)
	equal(t, "query", srv.bodies[4], `{"model": "embed-v4.0", "input_type": "search_query", "embedding_types": ["float"], "inputs": [{"content": [{"type": "text", "text": "red"}]}]}`)
}

func TestAShortAnswerFailsTheCall(t *testing.T) {
	srv := record(t, func(string) string { return `{"embeddings": {"float": [[1.0]]}}` })
	e := mustBuild(t, "KB_EMBEDDINGS_PROVIDER=cohere", "KB_EMBEDDINGS_API_KEY=k", "KB_EMBEDDINGS_BASE_URL="+srv.URL)
	_, err := e.EmbedDocuments(context.Background(), []kb.Input{{Modality: kb.Text, Text: ptr("a")}, {Modality: kb.Text, Text: ptr("b")}})
	if err == nil || err.Error() != "cohere returned 1 embeddings for 2 inputs" {
		t.Error(err)
	}
}

func TestEachProviderIsBuiltFromTheKnowledgeSettings(t *testing.T) {
	equal(t, "voyage", mustBuild(t, "KB_EMBEDDINGS_PROVIDER=voyage", "KB_EMBEDDINGS_API_KEY=k").Model(), "voyage-multimodal-3.5")
	equal(t, "cohere", mustBuild(t, "KB_EMBEDDINGS_PROVIDER=cohere", "EMBEDDINGS_COHERE_API_KEY=k").Model(), "embed-v4.0")
	equal(t, "gemini", mustBuild(t, "KB_EMBEDDINGS_PROVIDER=gemini", "KB_EMBEDDINGS_API_KEY=k").Model(), "gemini-embedding-2")
	for provider, want := range map[string]string{
		"voyage": "HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=voyage needs HINDSIGHT_API_KB_EMBEDDINGS_API_KEY (or VOYAGE_API_KEY)",
		"cohere": "HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=cohere needs HINDSIGHT_API_KB_EMBEDDINGS_API_KEY (or the memory banks' Cohere key)",
		"openai": "HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=openai needs HINDSIGHT_API_KB_EMBEDDINGS_BASE_URL and HINDSIGHT_API_KB_EMBEDDINGS_MODEL",
		"vertex": "HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=vertex needs HINDSIGHT_API_EMBEDDINGS_VERTEXAI_PROJECT_ID (or HINDSIGHT_API_LLM_VERTEXAI_PROJECT_ID)",
		"nope":   "Unknown HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER 'nope'. Expected local, gemini, vertex, voyage, cohere, openai or text.",
	} {
		if _, err := build(t, nil, "KB_EMBEDDINGS_PROVIDER="+provider); err == nil || err.Error() != want {
			t.Errorf("%s: %v", provider, err)
		}
	}
}

func TestTheTextProviderUsesTheMemoryBanksEmbedderByDefault(t *testing.T) {
	ctx, srv := context.Background(), record(t, func(string) string { return `{"data": [{"index": 0, "embedding": [1.0, 2.0]}]}` })
	environ := []string{"HINDSIGHT_API_LLM_API_KEY=k", "HINDSIGHT_API_RERANKER_PROVIDER=rrf", "HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=" + srv.URL}
	cfg, err := config.Load(environ)
	if err != nil {
		t.Fatal(err)
	}
	memory, err := embeddings.Open(ctx, &cfg.Static, environ)
	if err != nil {
		t.Fatal(err)
	}
	e, err := build(t, memory, "KB_EMBEDDINGS_PROVIDER=text")
	if err != nil {
		t.Fatal(err)
	}
	dim, _ := e.Dimension(ctx)
	equal(t, "dimension", dim, memory.Dimension())
	equal(t, "modalities", e.Modalities(), map[kb.Modality]bool{kb.Text: true})
	if v, err := e.EmbedQuery(ctx, kb.QueryInput{Text: ptr("red")}); err != nil || len(v) != 2 {
		t.Error(v, err)
	}
	_, err = e.EmbedDocuments(ctx, []kb.Input{{Modality: kb.Image, Data: png, MIME: "image/png"}})
	unsupported(t, err, "the text knowledge embedder (openai) only embeds text")
	_, err = e.EmbedQuery(ctx, kb.QueryInput{Image: png})
	unsupported(t, err, "image and video queries need a multimodal knowledge embedder")
}

func TestTheTextProviderCanHaveAnEmbedderOfItsOwn(t *testing.T) {
	ctx := context.Background()
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case down.Load():
			w.WriteHeader(http.StatusBadRequest)
		case r.URL.Path == "/info":
			_, _ = io.WriteString(w, `{"model_id": "stub-text"}`)
		default:
			_, _ = io.WriteString(w, `[[1.0, 0.0, 0.0]]`)
		}
	}))
	defer srv.Close()
	down.Store(true)
	e := mustBuild(t, "KB_EMBEDDINGS_PROVIDER=text", "KB_TEXT_EMBEDDINGS_PROVIDER=tei", "KB_TEXT_EMBEDDINGS_TEI_URL="+srv.URL)
	docs := []kb.Input{{Modality: kb.Text, Text: ptr("Keys expire."), Title: ptr("keys")}}
	if _, err := e.EmbedDocuments(ctx, docs); err == nil {
		t.Error("no error from a server that is down")
	}
	down.Store(false)
	v, err := e.EmbedDocuments(ctx, docs)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "vectors", v, [][]float64{{1, 0, 0}})
	dim, _ := e.Dimension(ctx)
	equal(t, "dimension", dim, 3)
}

func TestRequestsInFlightAreCappedAcrossCallers(t *testing.T) {
	var now, peak atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := now.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(10 * time.Millisecond)
		now.Add(-1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data": [{"index": 0, "embedding": [1.0]}]}`)
	}))
	defer srv.Close()
	e := mustBuild(t, "KB_EMBEDDINGS_PROVIDER=openai", "KB_EMBEDDINGS_MODEL=m", "KB_EMBEDDINGS_BASE_URL="+srv.URL, "KB_EMBEDDINGS_MAX_IN_FLIGHT=3")
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := e.EmbedQuery(context.Background(), kb.QueryInput{Text: ptr("q")}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	equal(t, "peak", peak.Load(), int32(3))
}

func TestAQueryWithTextImageAndVideoIsOneVector(t *testing.T) {
	ctx, srv := context.Background(), record(t, func(string) string { return `{"data": [{"index": 0, "embedding": [3.0, 4.0]}]}` })
	e := mustBuild(t, "KB_EMBEDDINGS_PROVIDER=openai", "KB_EMBEDDINGS_MODEL=m", "KB_EMBEDDINGS_BASE_URL="+srv.URL+"/v1", "KB_EMBEDDINGS_MODALITIES=text,image,video")
	for _, q := range []kb.QueryInput{{Text: ptr("red car"), Video: mp4}, {Text: ptr("red car"), Image: png, Video: mp4}} {
		v, err := e.EmbedQuery(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		equal(t, "vector", v, []float64{0.6, 0.8})
	}
	text := `{"type": "text", "text": "task: search result | query: red car"}`
	video := `{"model": "m", "messages": [{"role": "user", "content": [{"type": "video_url", "video_url": {"url": "data:video/mp4;base64,AAAAGGZ0eXBtcDQy"}}, ` + text + `]}]}`
	image := `{"model": "m", "messages": [{"role": "user", "content": [{"type": "image_url", "image_url": {"url": "data:image/png;base64,iVBORw0KGgpyZWQ="}}, ` + text + `]}]}`
	slices.Sort(srv.bodies)
	equal(t, "requests", srv.bodies, []string{image, video, video})
}

func TestAVideoQueryIsRefusedByAModelWithoutVideo(t *testing.T) {
	e := mustBuild(t, "KB_EMBEDDINGS_PROVIDER=openai", "KB_EMBEDDINGS_MODEL=m", "KB_EMBEDDINGS_BASE_URL=http://unused", "KB_EMBEDDINGS_MODALITIES=text,image")
	_, err := e.EmbedQuery(context.Background(), kb.QueryInput{Video: mp4})
	unsupported(t, err, "m does not embed videos")
}

// The rest is the port's own.

func TestTheDefaultProviderIsBuiltAndAnswersWithWhatToSet(t *testing.T) {
	ctx, e := context.Background(), mustBuild(t)
	equal(t, "provider", e.Provider(), "local")
	equal(t, "model", e.Model(), "google/embeddinggemma-2")
	_, dimErr := e.Dimension(ctx)
	_, docErr := e.EmbedDocuments(ctx, nil)
	_, queryErr := e.EmbedQuery(ctx, kb.QueryInput{})
	for _, err := range []error{dimErr, docErr, queryErr} {
		var ue *UnavailableError
		if !errors.As(err, &ue) || !strings.Contains(err.Error(), "Set HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER to gemini, vertex, voyage, cohere, openai or text") {
			t.Error(err)
		}
	}
}

func TestCheck(t *testing.T) {
	for provider, want := range map[string]string{"local": "HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=local is not available", "nope": "Unknown", "voyage": "needs", "text": ""} {
		environ := []string{"HINDSIGHT_API_LLM_API_KEY=k", "HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=" + provider}
		cfg, err := config.Load(environ)
		if err != nil {
			t.Fatal(err)
		}
		err = Check(&cfg.Static, environ)
		if (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", provider, err)
		}
	}
}

func TestAVertexGeminiModelTakesOnePassagePerRequest(t *testing.T) {
	s := newStub(t)
	url := s.room("v", plan{})
	environ := []string{"HINDSIGHT_API_LLM_API_KEY=k", "HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=vertex", "HINDSIGHT_API_EMBEDDINGS_VERTEXAI_PROJECT_ID=p",
		"HINDSIGHT_API_EMBEDDINGS_VERTEXAI_SERVICE_ACCOUNT_KEY=" + s.key, "GOOGLE_VERTEX_BASE_URL=" + url}
	cfg, err := config.Load(environ)
	if err != nil {
		t.Fatal(err)
	}
	e, err := New(&cfg.Static, environ, nil)
	if err != nil {
		t.Fatal(err)
	}
	v, err := e.EmbedDocuments(context.Background(), []kb.Input{{Modality: kb.Text, Text: ptr("a")}, {Modality: kb.Image, Data: png, MIME: "image/png"}})
	if err != nil || len(v) != 2 {
		t.Fatal(v, err)
	}
	var bodies []string
	for _, r := range s.take("v") {
		equal(t, "path", r.Path, "v1beta1/projects/p/locations/us-central1/publishers/google/models/gemini-embedding-2:embedContent")
		bodies = append(bodies, r.Body)
	}
	equal(t, "requests", bodies, []string{`{"content": {"parts": [{"inlineData": {"data": "iVBORw0KGgpyZWQ=", "mime_type": "image/png"}}]}}`,
		`{"content": {"parts": [{"text": "title: none | text: a"}]}}`})
}
