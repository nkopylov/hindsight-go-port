package router

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
)

func TestCompiledPatternsEqualReference(t *testing.T) {
	if _, err := New(httpapi.Routes, ""); err != nil {
		t.Fatal(err)
	}
}

func serve(rt *Router, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	rt.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func TestServeHTTP(t *testing.T) {
	rt, err := New(httpapi.Routes, "/hs")
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Handle("GET", "/v1/default/banks/{bank_id}/documents/{document_id:path}", http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(Param(r, "bank_id") + "|" + Param(r, "document_id")))
		})); err != nil {
		t.Fatal(err)
	}
	if err := rt.Handle("POST", "/health", http.NotFoundHandler()); err == nil {
		t.Fatal("registered a method the route does not have")
	}
	for _, c := range []struct {
		method, target string
		status         int
		body, header   string
	}{
		{"GET", "/hs/v1/default/banks/b%20x/documents/a/b%2Fc", 200, "b x|a/b/c", ""},
		{"GET", "/v1/default/banks/b%2Fx/documents/d", 404, `{"detail":"Not Found"}`, ""},
		{"GET", "/v1/default/banks/b/documents/d", 200, "b|d", ""},
		{"GET", "/health", 501, `{"detail":"Not implemented yet"}`, ""},
		{"POST", "/health", 405, `{"detail":"Method Not Allowed"}`, "GET"},
		{"GET", "/nope", 404, `{"detail":"Not Found"}`, ""},
		{"GET", "/hs/health/?a=1", 307, "", "http://example.com/hs/health?a=1"},
	} {
		rec := serve(rt, c.method, c.target)
		if rec.Code != c.status || rec.Body.String() != c.body {
			t.Errorf("%s %s: %d %q, want %d %q", c.method, c.target, rec.Code, rec.Body, c.status, c.body)
		}
		got := rec.Header().Get("Allow") + rec.Header().Get("Location")
		if got != c.header {
			t.Errorf("%s %s: header %q, want %q", c.method, c.target, got, c.header)
		}
	}
}

func TestLabel(t *testing.T) {
	rt, err := New(httpapi.Routes, "")
	if err != nil {
		t.Fatal(err)
	}
	for target, want := range map[string]string{
		"/v1/default/banks/b/documents/a/b/chunks": "/v1/default/banks/{bank_id}/documents/{document_id}",
		"/v1/default/banks/b/stats":                "/v1/default/banks/{bank_id}/stats",
		"/health/":                                 UnmatchedLabel,
		"/openapi.json":                            "/openapi.json",
	} {
		if got := rt.Label(httptest.NewRequest("DELETE", target, nil)); got != want {
			t.Errorf("%s: %q, want %q", target, got, want)
		}
	}
}

func TestDecodeReplace(t *testing.T) {
	for in, want := range map[string]string{
		"%E2%82%41":  "�A",
		"%F0%80%80":  "���",
		"%ED%A0%80":  "���",
		"%F0%9F%98":  "�",
		"%C3%BC%zz%": "ü%zz%",
		"%25%32%35":  "%25",
	} {
		if got := unquote(in); got != want {
			t.Errorf("unquote(%q) = %q, want %q", in, got, want)
		}
	}
}
