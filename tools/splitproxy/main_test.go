package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSide(t *testing.T) {
	cases := []struct {
		method, path, base, want string
	}{
		{"POST", "/v1/default/banks/b1/memories", "", sidePython},
		{"POST", "/v1/default/banks/b1/memories/recall", "", sideGo},
		{"POST", "/v1/default/banks/b1/reflect", "", sidePython},
		{"POST", "/v1/default/banks/a%2Fb/memories", "", sidePython},
		{"POST", "/v1/tenant/banks/b1/memories", "", sidePython},
		{"POST", "/hs/v1/default/banks/b1/memories/recall", "/hs", sideGo},
		{"POST", "/hs/v1/default/banks/b1/reflect", "/hs", sidePython},
		{"POST", "/v1/default/banks/b1/memories/recall", "/hs", sideGo},
		{"GET", "/v1/default/banks/b1/memories/list", "", sideGo},
		{"DELETE", "/v1/default/banks/b1/memories", "", sideGo},
		{"GET", "/v1/default/banks/b1/memories/recall", "", sideGo},
		{"POST", "/v1/default/banks/b1/memories/", "", sideGo},
		{"POST", "/v1/default/banks/b1/memories/dry-run-extract", "", sideGo},
		{"POST", "/v1/default/banks/b1/consolidate", "", sideGo},
		{"PUT", "/v1/default/banks/b1", "", sideGo},
		{"DELETE", "/v1/default/banks/b1", "", sideGo},
		{"GET", "/health", "", sideGo},
		{"POST", "/v1/default/banks//memories", "", sideGo},
	}
	for _, c := range cases {
		if got := side(c.method, c.path, c.base); got != c.want {
			t.Errorf("%s %s (base %q): %s, want %s", c.method, c.path, c.base, got, c.want)
		}
	}
}

func backend(t *testing.T, name string) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Side", name)
		if r.URL.Query().Get("fail") != "" {
			w.WriteHeader(http.StatusNotImplemented)
		}
		_, _ = io.WriteString(w, name+" "+r.Method+" "+r.URL.RequestURI()+" "+string(b))
	}))
	t.Cleanup(s.Close)
	return s
}

func TestProxy(t *testing.T) {
	py, gosrv := backend(t, "python"), backend(t, "go")
	var log bytes.Buffer
	h, err := newHandler(py.URL, gosrv.URL, "", &log)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(h)
	defer front.Close()

	reqs := []struct {
		method, path, body, want string
		status                   int
	}{
		{"POST", "/v1/default/banks/b1/memories?x=1", `{"items":[]}`,
			`python POST /v1/default/banks/b1/memories?x=1 {"items":[]}`, 200},
		{"GET", "/v1/default/banks/a%2Fb/memories/list?limit=2", "",
			"go GET /v1/default/banks/a%2Fb/memories/list?limit=2 ", 200},
		{"POST", "/v1/default/banks/b1/reflect", `{"query":"q"}`, `python POST /v1/default/banks/b1/reflect {"query":"q"}`, 200},
		{"DELETE", "/v1/default/banks/b1?fail=1", "", "go DELETE /v1/default/banks/b1?fail=1 ", 501},
	}
	for _, r := range reqs {
		req, _ := http.NewRequest(r.method, front.URL+r.path, strings.NewReader(r.body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(b) != r.want || resp.StatusCode != r.status {
			t.Errorf("%s %s: %d %q, want %d %q", r.method, r.path, resp.StatusCode, b, r.status, r.want)
		}
	}

	var got []entry
	sc := bufio.NewScanner(&log)
	for sc.Scan() {
		var e entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("log line %q: %v", sc.Text(), err)
		}
		got = append(got, e)
	}
	want := []entry{
		{sidePython, "POST", "/v1/default/banks/b1/memories", 200},
		{sideGo, "GET", "/v1/default/banks/a%2Fb/memories/list", 200},
		{sidePython, "POST", "/v1/default/banks/b1/reflect", 200},
		{sideGo, "DELETE", "/v1/default/banks/b1", 501},
	}
	if len(got) != len(want) {
		t.Fatalf("log: %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("log[%d] = %v, want %v", i, got[i], want[i])
		}
	}
}
