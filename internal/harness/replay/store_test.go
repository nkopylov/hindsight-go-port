package replay

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestStoreLayoutAndRoundTrip(t *testing.T) {
	s := Store{Root: t.TempDir(), Corpus: "synthetic"}
	dir, err := s.ScenarioDir("S01")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(s.Root, "synthetic", "S01"); dir != want {
		t.Fatalf("dir %s, want %s", dir, want)
	}
	ck := mustKey(t, chatBody("<b>x</b> & y", ""))
	a := &Response{Status: 200, Headers: map[string]string{"content-type": "application/json"}}
	setBody(a, []byte(`{"id": "r1", "n": 1.50, "s": "<&>"}`))
	b := &Response{Status: 200}
	setBody(b, []byte("not json"))
	rec := &ChatRecord{Key: ck.Key, KeyObj: ck.KeyObj, Responses: []*Response{a, b}}
	if err := SaveChat(dir, rec); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "chat", ck.Key+".json")); err != nil {
		t.Fatal(err)
	}
	got, err := LoadChat(dir, ck.Key)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Responses) != 2 || string(got.KeyObj) == "" {
		t.Fatalf("got %+v", got)
	}
	if body := string(got.Responses[0].bodyBytes()); body != `{"id":"r1","n":1.50,"s":"<&>"}` {
		t.Fatalf("body %s", body)
	}
	if body := string(got.Responses[1].bodyBytes()); body != "not json" {
		t.Fatalf("body %s", body)
	}
	if missing, err := LoadChat(dir, "0000"); missing != nil || err != nil {
		t.Fatalf("missing record: %v %v", missing, err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "chat", ck.Key+".json"))
	if strings.Contains(string(raw), "\\u003c") || !strings.Contains(string(raw), "<b>") {
		t.Fatalf("store escapes HTML characters: %s", raw)
	}
}

func TestStoreRejectsBadNames(t *testing.T) {
	for _, s := range []Store{{Root: "r", Corpus: "../x"}, {Root: "r", Corpus: "/abs"}} {
		if _, err := s.ScenarioDir("S01"); err == nil {
			t.Errorf("corpus %q accepted", s.Corpus)
		}
	}
	for _, name := range []string{"", "../S01", "/S01"} {
		if _, err := (Store{Root: "r", Corpus: "c"}).ScenarioDir(name); err == nil {
			t.Errorf("scenario %q accepted", name)
		}
	}
}

func TestStoreUpstreamRetriesAndKeepsHeaders(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("unexpected request %s %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Ratelimit-Remaining", "9")
		w.Header().Set("X-Other", "dropped")
		_, _ = w.Write([]byte(`{"ok":1}`))
	}))
	defer srv.Close()
	u := &HTTPUpstream{BaseURL: srv.URL + "/api/v1/", APIKey: "secret", MaxAttempts: 3}
	resp, err := u.Do(t.Context(), "/chat/completions", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 || resp.Status != 200 || resp.Headers["x-ratelimit-remaining"] != "9" || resp.Headers["x-other"] != "" {
		t.Fatalf("calls %d resp %+v", calls.Load(), resp)
	}
}
