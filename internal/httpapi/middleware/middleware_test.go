package middleware

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/router"
)

func TestParseAuthorization(t *testing.T) {
	for raw, want := range map[string]*string{
		"Bearer  abc ": ptr("abc"), "bearer x": ptr("x"), "BEARER\tx": ptr("BEARER\tx"), "": nil,
		"\xa0key\x85": ptr("key"), "Bearer": ptr("Bearer"), "Bearer ": ptr(""), "k\xe9y": ptr("kéy"),
		"\x1ckey\x1f": ptr("key"),
	} {
		got, ok := ParseAuthorization(raw)
		if (want == nil) != !ok || (ok && got != *want) {
			t.Errorf("ParseAuthorization(%q) = %q, %v", raw, got, ok)
		}
	}
}

func ptr(s string) *string { return &s }

func TestHeaderSafe(t *testing.T) {
	for in, want := range map[string]string{"a, b": "a, b", "x\r\ny": "x??y", "ü€": "??", "k\xed\xa0\x80v": "k?v"} {
		if got := headerSafe(in); got != want {
			t.Errorf("headerSafe(%q) = %q, want %q", in, got, want)
		}
	}
}

type recorder struct{ got []string }

func (r *recorder) Begin(method, endpoint string) func(context.Context, int) {
	return func(_ context.Context, status int) {
		r.got = append(r.got, method+" "+endpoint+" "+http.StatusText(status))
	}
}

func newStack(t *testing.T, gzipMin int, rec Recorder) (*router.Router, http.Handler) {
	rt, err := router.New(httpapi.Routes, "")
	if err != nil {
		t.Fatal(err)
	}
	return rt, Stack(rt, gzipMin, rec)
}

func TestStack(t *testing.T) {
	rec := &recorder{}
	rt, h := newStack(t, 1024, rec)
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(rt.Handle("GET", "/v1/default/banks/{bank_id}/stats", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetIgnoredParams(r.Context(), "max_token, bad\nname")
		key, _ := APIKey(r.Context())
		errmap.Write(w, errmap.New(404, "Bank '"+router.Param(r, "bank_id")+"' not found "+key))
	})))
	must(rt.Handle("GET", "/health", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetIgnoredParams(r.Context(), "x")
		errmap.WriteEscaped(w, fmt.Errorf("wrapped: %w", &errmap.AuthenticationError{Reason: "Invalid API key"}))
	})))
	must(rt.Handle("GET", "/version", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })))

	req := httptest.NewRequest("GET", "/v1/default/banks/b1/stats?max_token=1", nil)
	req.Header.Set("Authorization", "Bearer k1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 404 || w.Body.String() != `{"detail":"Bank 'b1' not found k1"}` || w.Header().Get("X-Ignored-Params") != "max_token, bad?name" {
		t.Errorf("stats: %d %s %v", w.Code, w.Body, w.Header())
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/health", nil))
	if w.Code != 401 || w.Body.String() != `{"detail":"Authentication failed: Invalid API key"}` ||
		w.Header().Get("WWW-Authenticate") != "" || w.Header().Get("X-Ignored-Params") != "x" {
		t.Errorf("auth: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/version", nil))
	if w.Code != 500 || w.Body.String() != "Internal Server Error" {
		t.Errorf("panic: %d %s", w.Code, w.Body)
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/health/", nil))
	want := []string{"GET /v1/default/banks/{bank_id}/stats Not Found", "GET /health Unauthorized",
		"GET /version Internal Server Error", "GET unmatched Temporary Redirect"}
	if strings.Join(rec.got, "|") != strings.Join(want, "|") {
		t.Errorf("metrics %q", rec.got)
	}
}

func TestGZip(t *testing.T) {
	big := strings.Repeat("x", 1024)
	cases := []struct {
		name, accept, body, ctype, encoding, vary string
		wantEncoding, wantVary                    string
	}{
		{"small", "gzip", strings.Repeat("x", 1023), "application/json", "", "", "", ""},
		{"big gzip", "deflate, gzip", big, "application/json", "", "", "gzip", "Accept-Encoding"},
		{"big identity", "br", big, "application/json", "", "", "", "Accept-Encoding"},
		{"x-gzip counts", "x-gzip", big, "text/html; charset=utf-8", "", "Origin", "gzip", "Origin, Accept-Encoding"},
		{"excluded", "gzip", big, "image/PNG", "", "", "", ""},
		{"excluded major", "gzip", big, "video/mp4", "", "", "", ""},
		{"encoded", "gzip", big, "application/json", "br", "", "br", ""},
	}
	for _, c := range cases {
		h := GZip(1024)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.encoding != "" {
				w.Header().Set("Content-Encoding", c.encoding)
			}
			if c.vary != "" {
				w.Header().Set("Vary", c.vary)
			}
			errmap.WriteBody(w, 200, c.ctype, []byte(c.body))
		}))
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Accept-Encoding", c.accept)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if got := w.Header().Get("Content-Encoding"); got != c.wantEncoding {
			t.Errorf("%s: Content-Encoding %q, want %q", c.name, got, c.wantEncoding)
		}
		if got := w.Header().Get("Vary"); got != c.wantVary {
			t.Errorf("%s: Vary %q, want %q", c.name, got, c.wantVary)
		}
		body := w.Body.Bytes()
		if w.Header().Get("Content-Length") != strconv.Itoa(len(body)) {
			t.Errorf("%s: Content-Length %s for %d bytes", c.name, w.Header().Get("Content-Length"), len(body))
		}
		if c.wantEncoding == "gzip" {
			zr, err := gzip.NewReader(bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			body, _ = io.ReadAll(zr)
		}
		if string(body) != c.body {
			t.Errorf("%s: body changed", c.name)
		}
	}
	if GZip(-1)(http.NotFoundHandler()) == nil {
		t.Error("nil handler")
	}
}

func TestDisconnect(t *testing.T) {
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{"POST", "/v1/default/banks/b/memories/recall", true}, {"POST", "/v1/default/banks/b/reflect", true},
		{"GET", "/v1/default/banks/b/graph", true}, {"POST", "/v1/default/banks/b/graph", false},
		{"POST", "/v1/default/knowledge-banks/k/search", true}, {"POST", "/hs/v1/default/knowledge-banks/k/search", false},
		{"POST", "/v1/default/banks/b/memories", true}, {"DELETE", "/v1/default/banks/b/memories", false},
		{"GET", "/v1/default/banks/b/stats", false},
		{"GET", "/v1/default/banks/b/observations/tree", true}, {"GET", "/v1/default/banks/b/pages/search", true},
		{"GET", "/v1/default/banks/b/knowledge-base/search", true}, {"GET", "/v1/default/banks/b/mental-models/search", true},
		{"POST", "/v1/default/banks/b/mental-models/search", false},
	} {
		parent, cancel := context.WithCancel(context.Background())
		var gotAbandon, gotCancelled bool
		h := Disconnect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cancel()
			gotAbandon, gotCancelled = Abandonable(r.Context()), r.Context().Err() != nil
		}))
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(c.method, c.path, nil).WithContext(parent))
		if gotAbandon != c.want || gotCancelled != c.want {
			t.Errorf("%s %s: abandonable %v cancelled %v, want %v", c.method, c.path, gotAbandon, gotCancelled, c.want)
		}
	}
}

func TestGZipStreamsWhatItLeavesAlone(t *testing.T) {
	w := httptest.NewRecorder()
	GZip(1)(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/zip")
		_, _ = rw.Write([]byte("one"))
		if w.Body.String() != "one" || w.Header().Get("Content-Type") != "application/zip" {
			t.Errorf("held back: %q, %v", w.Body, w.Header())
		}
	})).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
}
