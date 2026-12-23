package reranker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
)

func open(t *testing.T, settings ...string) *Reranker {
	t.Helper()
	environ := []string{"HINDSIGHT_API_LLM_API_KEY=k"}
	for _, s := range settings {
		environ = append(environ, "HINDSIGHT_API_"+s)
	}
	cfg, err := config.Load(environ)
	if err != nil {
		t.Fatal(err)
	}
	return New(&cfg.Static)
}

func TestNoRerankerUnlessConfigured(t *testing.T) {
	if open(t) != nil || open(t, "KB_RERANKER_MODEL=m") != nil {
		t.Error("a reranker without a URL")
	}
}

func TestPicturesGoAsObjects(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results": [{"index": 2, "relevance_score": 0.5}, {"index": 0, "relevance_score": 0.25}]}`)
	}))
	defer srv.Close()
	r := open(t, "KB_RERANKER_URL="+srv.URL, "KB_RERANKER_MODEL=m")
	scores, err := r.Scores(context.Background(), Item{JPEG: []byte("q")}, []Item{{Text: "a"}, {Text: "b"}, {JPEG: []byte("c")}})
	if err != nil || !slices.Equal(scores, []float64{0.25, 0, 0.5}) {
		t.Fatal(scores, err)
	}
	want := `{"model": "m", "query": {"type": "image", "b64": "cQ=="}, "documents": ["a", "b", {"type": "image", "b64": "Yw==", "text": ""}], "return_documents": false, "top_n": 3}`
	if body != want {
		t.Errorf("got  %s\nwant %s", body, want)
	}
}

func TestAFailedRequestIsUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "no")
	}))
	defer srv.Close()
	_, err := open(t, "KB_RERANKER_URL="+srv.URL, "KB_RERANKER_MODEL=m").Scores(context.Background(), Item{Text: "q"}, []Item{{Text: "a"}})
	var ue *UnavailableError
	if !errors.As(err, &ue) || err.Error() != "knowledge reranker unavailable: HTTP 400 from "+srv.URL+": no" {
		t.Error(err)
	}
}
