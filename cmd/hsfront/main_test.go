package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/middleware"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/router"
)

// seen is what a backend received.
type seen struct {
	method, uri, host string
	header            http.Header
	body              []byte
}

type backend struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []seen
}

func (b *backend) last(t *testing.T) seen {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.reqs) == 0 {
		t.Fatal("no request")
	}
	return b.reqs[len(b.reqs)-1]
}

func (b *backend) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.reqs)
}

// newBackend records each request and answers it with serve.
func newBackend(t *testing.T, serve http.HandlerFunc) *backend {
	b := &backend{}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		b.reqs = append(b.reqs, seen{r.Method, r.RequestURI, r.Host, r.Header.Clone(), body})
		b.mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(body))
		serve(w, r)
	}))
	t.Cleanup(b.Close)
	return b
}

// goStub answers like the Go server: 501 on the routes it does not serve (here reflect), the
// request echoed otherwise, 500 on /boom.
func goStub(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/reflect"):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotImplemented)
		_, _ = io.WriteString(w, `{"detail":"Not implemented yet"}`)
	case r.URL.Path == "/boom":
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "go failed")
	case r.URL.Path == "/health":
		_, _ = io.WriteString(w, `{"status":"healthy"}`)
	default:
		b, _ := io.ReadAll(r.Body)
		_, _ = io.WriteString(w, "go "+string(b))
	}
}

func pyStub(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/health" {
		_, _ = io.WriteString(w, `{"status":"healthy"}`)
		return
	}
	b, _ := io.ReadAll(r.Body)
	w.Header().Set("X-Side", "python")
	_, _ = io.WriteString(w, "python "+string(b))
}

type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// entries waits briefly for n lines, since a line is written after the response has gone out,
// and returns them ordered by path.
func (l *logBuf) entries(t *testing.T, n int) []Entry {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		l.mu.Lock()
		got := bytes.Count(l.b.Bytes(), []byte("\n"))
		l.mu.Unlock()
		if got >= n {
			break
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Entry
	sc := bufio.NewScanner(bytes.NewReader(l.b.Bytes()))
	for sc.Scan() {
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("log line %q: %v", sc.Text(), err)
		}
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b Entry) int { return strings.Compare(a.Path, b.Path) })
	return out
}

func newFront(t *testing.T, goURL, pyURL string, maxBody int64) (*httptest.Server, *logBuf) {
	t.Helper()
	log := &logBuf{}
	h, err := New(Options{GoURL: goURL, PythonURL: pyURL, MaxBodyBytes: maxBody, ResponseHeaderTimeout: time.Minute,
		HealthTimeout: 2 * time.Second, Log: log, Clock: clock.NewFixed(time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))})
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s, log
}

func do(t *testing.T, method, url, body string, header map[string]string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

func TestReplayOn501(t *testing.T) {
	gs, ps := newBackend(t, goStub), newBackend(t, pyStub)
	front, log := newFront(t, gs.URL, ps.URL, 1<<20)
	body := `{"query":"Где живёт Анна?","budget":"low","tags":["a%2Fb"]}`
	hdr := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer k", "X-Custom": "1"}
	path := "/v1/default/banks/fam%2Fily/reflect?trace=1"

	status, h, got := do(t, "POST", front.URL+path, body, hdr)
	if status != 200 || got != "python "+body || h.Get("X-Side") != "python" {
		t.Fatalf("reflect: %d %q %v", status, got, h)
	}
	g, p := gs.last(t), ps.last(t)
	if !bytes.Equal(g.body, []byte(body)) || !bytes.Equal(p.body, g.body) {
		t.Errorf("bodies: go %q, python %q, sent %q", g.body, p.body, body)
	}
	if p.method != g.method || p.uri != g.uri || p.uri != path || p.host != g.host {
		t.Errorf("request lines: go %s %s %s, python %s %s %s", g.method, g.uri, g.host, p.method, p.uri, p.host)
	}
	for _, k := range []string{"Content-Type", "Authorization", "X-Custom", "Content-Length", "User-Agent"} {
		if p.header.Get(k) != g.header.Get(k) {
			t.Errorf("header %s: go %q, python %q", k, g.header.Get(k), p.header.Get(k))
		}
	}

	status, _, got = do(t, "POST", front.URL+"/v1/default/banks/family/memories/recall", `{"query":"q"}`, hdr)
	if status != 200 || got != `go {"query":"q"}` {
		t.Errorf("recall: %d %q", status, got)
	}
	status, _, got = do(t, "GET", front.URL+"/boom", "", nil)
	if status != 500 || got != "go failed" {
		t.Errorf("boom: %d %q", status, got)
	}
	if n := ps.count(); n != 1 {
		t.Errorf("python saw %d requests, want 1 (only the 501 replay)", n)
	}

	want := []Entry{
		{Side: sideGo, Method: "GET", Route: router.UnmatchedLabel, Path: "/boom", Status: 500},
		{Side: sidePython, Method: "POST", Route: router.UnmatchedLabel, Path: "/v1/default/banks/fam%2Fily/reflect", Status: 200, GoStatus: 501},
		{Side: sideGo, Method: "POST", Route: "/v1/default/banks/{bank_id}/memories/recall", Path: "/v1/default/banks/family/memories/recall", Status: 200},
	}
	got2 := log.entries(t, len(want))
	if len(got2) != len(want) {
		t.Fatalf("log %+v", got2)
	}
	for i, e := range got2 {
		if e.Time != "2026-12-09T10:00:00Z" || e.Error != "" || (e.GoStatus != 0) != (e.GoMs > 0) || e.Ms < e.GoMs {
			t.Errorf("log[%d] = %+v", i, e)
		}
		e.Time, e.Ms, e.GoMs = "", 0, 0
		if e != want[i] {
			t.Errorf("log[%d] = %+v, want %+v", i, e, want[i])
		}
	}
}

type noRecorder struct{}

func (noRecorder) Begin(string, string) func(context.Context, int) {
	return func(context.Context, int) {}
}

// TestReplayOnGoRouterStub puts the Go server's own router and middleware behind the front: a
// route without a handler (reflect) answers 501 there and lands on Python, a route with one does not.
func TestReplayOnGoRouterStub(t *testing.T) {
	rt, err := router.New(httpapi.Routes, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Handle("POST", "/v1/default/banks/{bank_id}/memories/recall", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "go recall "+router.Param(r, "bank_id"))
	})); err != nil {
		t.Fatal(err)
	}
	gs, ps := newBackend(t, middleware.Stack(rt, 1024, noRecorder{}).ServeHTTP), newBackend(t, pyStub)
	front, log := newFront(t, gs.URL, ps.URL, 1<<20)
	body := `{"query":"what did we plan for Saturday?","budget":"mid"}`
	hdr := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer k"}
	status, _, got := do(t, "POST", front.URL+"/v1/default/banks/family/reflect", body, hdr)
	if status != 200 || got != "python "+body || !bytes.Equal(ps.last(t).body, gs.last(t).body) {
		t.Errorf("reflect: %d %q", status, got)
	}
	status, _, got = do(t, "POST", front.URL+"/v1/default/banks/family/memories/recall", `{"query":"q"}`, hdr)
	if status != 200 || got != "go recall family" || ps.count() != 1 {
		t.Errorf("recall: %d %q, python saw %d", status, got, ps.count())
	}
	if e := log.entries(t, 2); len(e) != 2 || e[1].Side != sidePython || e[1].GoStatus != 501 || e[1].Route != "/v1/default/banks/{bank_id}/reflect" || e[0].Side != sideGo {
		t.Errorf("log %+v", e)
	}
}

func TestEmptyBodyReplay(t *testing.T) {
	gs, ps := newBackend(t, goStub), newBackend(t, pyStub)
	front, _ := newFront(t, gs.URL, ps.URL, 1<<20)
	status, _, got := do(t, "POST", front.URL+"/v1/default/banks/b/reflect", "", nil)
	if status != 200 || got != "python " {
		t.Fatalf("%d %q", status, got)
	}
	if g, p := gs.last(t), ps.last(t); len(g.body) != 0 || len(p.body) != 0 || p.header.Get("Content-Length") != g.header.Get("Content-Length") {
		t.Errorf("go %q %v, python %q %v", g.body, g.header, p.body, p.header)
	}
}

func TestStreamingPassesThrough(t *testing.T) {
	release := make(chan struct{})
	gs := newBackend(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-release
		_, _ = io.WriteString(w, "data: second\n\n")
	})
	front, _ := newFront(t, gs.URL, gs.URL, 1<<20)
	resp, err := http.Get(front.URL + "/mcp/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	rd := bufio.NewReader(resp.Body)
	line, err := rd.ReadString('\n')
	if err != nil || line != "data: first\n" {
		t.Fatalf("first chunk before the backend finished: %q %v", line, err)
	}
	close(release)
	rest, _ := io.ReadAll(rd)
	if string(rest) != "\ndata: second\n\n" {
		t.Errorf("rest %q", rest)
	}
}

func TestBodyTooLarge(t *testing.T) {
	gs, ps := newBackend(t, goStub), newBackend(t, pyStub)
	front, log := newFront(t, gs.URL, ps.URL, 8)
	status, _, got := do(t, "POST", front.URL+"/v1/default/banks/b/reflect", "0123456789", nil)
	if status != 413 || got != `{"detail":"Request body too large"}` || gs.count()+ps.count() != 0 {
		t.Errorf("%d %q, backends %d+%d", status, got, gs.count(), ps.count())
	}
	if e := log.entries(t, 1); len(e) != 1 || e[0].Side != sideFront || e[0].Status != 413 || e[0].Error == "" {
		t.Errorf("log %+v", e)
	}
}

func TestBackendDown(t *testing.T) {
	gs := newBackend(t, goStub)
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	front, log := newFront(t, gs.URL, dead.URL, 1<<20)
	status, _, _ := do(t, "POST", front.URL+"/v1/default/banks/b/reflect", "{}", nil)
	if status != 502 {
		t.Errorf("python down: %d", status)
	}
	e := log.entries(t, 1)
	if len(e) != 1 || e[0].Side != sidePython || e[0].Status != 502 || e[0].GoStatus != 501 || e[0].Error == "" {
		t.Errorf("log %+v", e)
	}

	front2, log2 := newFront(t, dead.URL, gs.URL, 1<<20)
	if status, _, _ := do(t, "GET", front2.URL+"/v1/default/banks", "", nil); status != 502 {
		t.Errorf("go down: %d", status)
	}
	if e := log2.entries(t, 1); len(e) != 1 || e[0].Side != sideGo || e[0].Status != 502 || e[0].Error == "" {
		t.Errorf("log %+v", e)
	}
}

func TestHealthz(t *testing.T) {
	gs, ps := newBackend(t, goStub), newBackend(t, pyStub)
	front, log := newFront(t, gs.URL, ps.URL, 1<<20)
	status, _, got := do(t, "GET", front.URL+"/healthz", "", nil)
	if status != 200 || got != `{"status":"ok","go":{"status":200},"python":{"status":200}}` {
		t.Errorf("%d %s", status, got)
	}
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	front2, _ := newFront(t, gs.URL, dead.URL, 1<<20)
	status, _, got = do(t, "GET", front2.URL+"/healthz", "", nil)
	var h Health
	if err := json.Unmarshal([]byte(got), &h); err != nil || status != 503 || h.Status != "degraded" || h.Go.Status != 200 || h.Python.Error == "" {
		t.Errorf("%d %s", status, got)
	}
	if e := log.entries(t, 0); len(e) != 0 {
		t.Errorf("healthz logged %+v", e)
	}
}

func TestPinnedRouteServedByPython(t *testing.T) {
	gs, ps := newBackend(t, goStub), newBackend(t, pyStub)
	log := &logBuf{}
	h, err := New(Options{GoURL: gs.URL, PythonURL: ps.URL, MaxBodyBytes: 1 << 20, ResponseHeaderTimeout: time.Minute,
		HealthTimeout: 2 * time.Second, Log: log, Clock: clock.NewFixed(time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)),
		PythonRoutes: " POST /v1/default/banks/{bank_id}/memories/recall , GET /v1/default/banks/{bank_id}/stats,"})
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(h)
	t.Cleanup(front.Close)
	body := `{"query":"Где живёт Анна?","budget":"low"}`
	hdr := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer k"}
	path := "/v1/default/banks/fam%20ily/memories/recall?trace=1"

	wantStatus, wantHdr, want := do(t, "POST", ps.URL+path, body, hdr)
	direct := ps.last(t)
	status, gotHdr, got := do(t, "POST", front.URL+path, body, hdr)
	if status != wantStatus || got != want || gotHdr.Get("X-Side") != wantHdr.Get("X-Side") || gotHdr.Get("Content-Type") != wantHdr.Get("Content-Type") {
		t.Fatalf("pinned recall: %d %q %v, python direct: %d %q %v", status, got, gotHdr, wantStatus, want, wantHdr)
	}
	p := ps.last(t)
	if p.uri != path || !bytes.Equal(p.body, direct.body) || p.method != "POST" || p.header.Get("Authorization") != "Bearer k" {
		t.Errorf("python saw %s %s %q %v", p.method, p.uri, p.body, p.header)
	}
	if n := gs.count(); n != 0 {
		t.Errorf("go saw %d requests for a pinned route", n)
	}

	status, _, got = do(t, "GET", front.URL+"/v1/default/banks/b/memories/list", "", nil)
	if status != 200 || got != "go " || gs.count() != 1 {
		t.Errorf("unpinned: %d %q, go saw %d", status, got, gs.count())
	}
	status, _, got = do(t, "POST", front.URL+"/v1/default/banks/b/reflect", "{}", nil)
	if status != 200 || got != "python {}" || gs.count() != 2 {
		t.Errorf("501 replay: %d %q, go saw %d", status, got, gs.count())
	}

	wantLog := []Entry{
		{Side: sideGo, Method: "GET", Route: "/v1/default/banks/{bank_id}/memories/list", Path: "/v1/default/banks/b/memories/list", Status: 200},
		{Side: sidePython, Method: "POST", Route: "/v1/default/banks/{bank_id}/reflect", Path: "/v1/default/banks/b/reflect", Status: 200, GoStatus: 501},
		{Side: sidePython, Reason: reasonPinned, Method: "POST", Route: "/v1/default/banks/{bank_id}/memories/recall", Path: "/v1/default/banks/fam%20ily/memories/recall", Status: 200},
	}
	gotLog := log.entries(t, len(wantLog))
	if len(gotLog) != len(wantLog) {
		t.Fatalf("log %+v", gotLog)
	}
	for i, e := range gotLog {
		e.Time, e.Ms, e.GoMs = "", 0, 0
		if e != wantLog[i] {
			t.Errorf("log[%d] = %+v, want %+v", i, e, wantLog[i])
		}
	}
	log.mu.Lock()
	raw := log.b.String()
	log.mu.Unlock()
	if !strings.Contains(raw, `"side":"python","reason":"pinned"`) || strings.Count(raw, `"reason"`) != 1 {
		t.Errorf("raw log %s", raw)
	}
}

func TestPythonRoutesRejected(t *testing.T) {
	for _, spec := range []string{
		"POST /v1/default/banks/{bank_id}/memories/recal",
		"GET /v1/default/banks/{bank_id}/memories/recall",
		"/v1/default/banks/{bank_id}/memories/recall",
		"post /v1/default/banks/{bank_id}/memories/recall",
		"POST /v1/default/banks/family/memories/recall",
	} {
		_, err := New(Options{GoURL: "http://127.0.0.1:1", PythonURL: "http://127.0.0.1:2", Log: io.Discard, PythonRoutes: spec})
		if err == nil || !strings.Contains(err.Error(), "python-routes") {
			t.Errorf("%q: %v", spec, err)
		}
	}
	for _, spec := range []string{"", " , ", "POST /v1/default/banks/{bank_id}/memories/recall"} {
		if _, err := New(Options{GoURL: "http://127.0.0.1:1", PythonURL: "http://127.0.0.1:2", Log: io.Discard, PythonRoutes: spec}); err != nil {
			t.Errorf("%q: %v", spec, err)
		}
	}
}
