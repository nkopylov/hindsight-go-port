package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHolding(t *testing.T) {
	file := filepath.Join(t.TempDir(), "hold")
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, _ = w.Write(b)
	})
	srv := httptest.NewServer(holding(next, file, "### New facts"))
	defer srv.Close()
	post := func(path, body string) (string, error) {
		resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			return "", err
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		return string(b), err
	}

	if got, err := post("/v1/chat/completions", "### New facts x"); err != nil || got != "### New facts x" {
		t.Fatalf("no hold file: %q %v", got, err)
	}
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := post("/v1/chat/completions", "extract this"); err != nil || got != "extract this" {
		t.Fatalf("not matching: %q %v", got, err)
	}
	if got, err := post("/v1/embeddings", "### New facts"); err != nil || got != "### New facts" {
		t.Fatalf("embeddings: %q %v", got, err)
	}
	done := make(chan string, 1)
	go func() {
		got, _ := post("/v1/chat/completions", "### New facts held")
		done <- got
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if b, _ := os.ReadFile(file + ".held"); len(b) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the matching request was not recorded as held")
		}
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case got := <-done:
		t.Fatalf("answered while held: %q", got)
	case <-time.After(300 * time.Millisecond):
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got != "### New facts held" {
			t.Errorf("released answer %q: the body was not passed on", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("not released after the hold file went away")
	}
}
