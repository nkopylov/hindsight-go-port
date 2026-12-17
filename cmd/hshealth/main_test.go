package main

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			_, _ = io.WriteString(w, `{"status":"healthy"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/embeddings":
			b, _ := io.ReadAll(r.Body)
			if r.Header.Get("Content-Type") != "application/json" || string(b) != `{"input":"ping"}` {
				w.WriteHeader(http.StatusBadRequest)
			}
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	cases := []struct {
		name string
		args []string
		port string
		want int
	}{
		{"default URL from HINDSIGHT_API_PORT", nil, port, 0},
		{"GET 200", []string{srv.URL + "/health"}, "", 0},
		{"GET 503", []string{srv.URL + "/down"}, "", 1},
		{"POST body", []string{"-post", `{"input":"ping"}`, srv.URL + "/v1/embeddings"}, "", 0},
		{"POST wrong body", []string{"-post", `{}`, srv.URL + "/v1/embeddings"}, "", 1},
		{"refused", []string{"http://127.0.0.1:1/health"}, "", 1},
		{"not http", []string{"https://127.0.0.1/health"}, "", 1},
		{"bad flag", []string{"-nope"}, "", 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			getenv := func(k string) string {
				if k == "HINDSIGHT_API_PORT" {
					return c.port
				}
				return ""
			}
			var stderr strings.Builder
			if got := run(c.args, getenv, &stderr); got != c.want {
				t.Fatalf("run(%q) = %d, want %d; stderr %q", c.args, got, c.want, stderr.String())
			}
		})
	}
}
