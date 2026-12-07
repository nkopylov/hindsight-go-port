package docs

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/middleware"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/router"
)

func snapshot(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "openapi", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDocumentsEqualSnapshots(t *testing.T) {
	for _, c := range []struct {
		base                           string
		openapi, swagger, oauth, redoc string
	}{
		{"", "served.json", "served-docs.html", "served-oauth2-redirect.html", "served-redoc.html"},
		{"/hs", "served-hs.json", "served-docs-hs.html", "served-oauth2-redirect.html", "served-redoc-hs.html"},
		{"/hs/", "served-hs.json", "served-docs-hs.html", "served-oauth2-redirect.html", "served-redoc-hs.html"},
	} {
		d, err := Build(c.base)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range []struct {
			got  []byte
			file string
		}{{d.OpenAPI, c.openapi}, {d.Swagger, c.swagger}, {d.OAuth2Redirect, c.oauth}, {d.ReDoc, c.redoc}} {
			if !bytes.Equal(x.got, snapshot(t, x.file)) {
				t.Errorf("base %q: document differs from %s", c.base, x.file)
			}
		}
	}
}

type captured struct {
	Request string            `json:"request"`
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
}

// TestServedHeaders replays the captured requests through the full stack (gzip at the default
// 1024-byte floor) and compares status, the captured headers and the decoded body.
func TestServedHeaders(t *testing.T) {
	var want []captured
	if err := json.Unmarshal(snapshot(t, "served-headers.json"), &want); err != nil {
		t.Fatal(err)
	}
	for _, c := range want {
		var base, path string
		var gz bool
		if _, err := fmt.Sscanf(c.Request, "GET %s gzip=%t", &path, &gz); err != nil {
			t.Fatal(err)
		}
		if len(path) > 3 && path[:3] == "/hs" {
			base = "/hs"
		}
		rt, err := router.New(httpapi.Routes, base)
		if err != nil {
			t.Fatal(err)
		}
		if err := Register(rt, base); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("GET", path, nil)
		if gz {
			req.Header.Set("Accept-Encoding", "gzip")
		}
		w := httptest.NewRecorder()
		middleware.Stack(rt, 1024, nil).ServeHTTP(w, req)
		if w.Code != c.Status {
			t.Errorf("%s: status %d, want %d", c.Request, w.Code, c.Status)
		}
		for _, k := range []string{"Content-Type", "Content-Encoding", "Vary"} {
			if w.Header().Get(k) != c.Headers[k] {
				t.Errorf("%s: %s %q, want %q", c.Request, k, w.Header().Get(k), c.Headers[k])
			}
		}
		body := w.Body.Bytes()
		if gz && c.Headers["Content-Encoding"] == "gzip" {
			zr, err := gzip.NewReader(bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			body, _ = io.ReadAll(zr)
		} else if w.Header().Get("Content-Length") != c.Headers["Content-Length"] {
			t.Errorf("%s: Content-Length %q, want %q", c.Request, w.Header().Get("Content-Length"), c.Headers["Content-Length"])
		}
		d, _ := Build(base)
		want := map[string][]byte{"/openapi.json": d.OpenAPI, "/docs": d.Swagger, "/docs/oauth2-redirect": d.OAuth2Redirect,
			"/redoc": d.ReDoc}[path[len(base):]]
		if !bytes.Equal(body, want) {
			t.Errorf("%s: body differs", c.Request)
		}
	}
}
