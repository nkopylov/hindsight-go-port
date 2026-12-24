package apiserver

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func TestWorkerFlagsDefaults(t *testing.T) {
	cfg := loadCfg(t, "HINDSIGHT_API_WORKER_ID=w-env", "HINDSIGHT_API_WORKER_POLL_INTERVAL_MS=250", "HINDSIGHT_API_WORKER_HTTP_PORT=9101")
	o, err := parseWorkerFlags(nil, &cfg.Static, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if o.workerID != "w-env" || o.pollIntervalMs != 250 || o.httpPort != 9101 || o.httpHost != "0.0.0.0" {
		t.Fatalf("%+v", o)
	}
	o, err = parseWorkerFlags(nil, &loadCfg(t).Static, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if o.workerID != "" || o.pollIntervalMs != 500 || o.httpPort != 8889 {
		t.Fatalf("%+v", o)
	}
}

func TestWorkerFlagsOverridesAndRetired(t *testing.T) {
	var stderr strings.Builder
	o, err := parseWorkerFlags([]string{"--worker-id", "w-1", "--poll-interval=75", "--http-host", "127.0.0.1",
		"--http-port", "9", "--max-retries", "7", "--log-level=debug"}, &loadCfg(t).Static, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if o.workerID != "w-1" || o.pollIntervalMs != 75 || o.httpHost != "127.0.0.1" || o.httpPort != 9 {
		t.Fatalf("%+v", o)
	}
	want := "--max-retries 7 is ignored: set HINDSIGHT_API_WORKER_MAX_RETRIES instead.\n" +
		"--log-level debug is ignored: set HINDSIGHT_API_LOG_LEVEL instead.\n"
	if stderr.String() != want {
		t.Fatalf("stderr %q, want %q", stderr.String(), want)
	}
}

func TestWorkerFlagsErrors(t *testing.T) {
	for _, args := range [][]string{
		{"--poll-interval", "1.5"},
		{"--http-port", "abc"},
		{"--bogus"},
		{"extra"},
	} {
		if _, err := parseWorkerFlags(args, &loadCfg(t).Static, io.Discard); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}

type fakeWorkerState struct {
	shutdown bool
	age      float64
	polled   bool
}

func (f *fakeWorkerState) IsShutdown() bool                      { return f.shutdown }
func (f *fakeWorkerState) SecondsSinceLastPoll() (float64, bool) { return f.age, f.polled }

func newTestApp(st *fakeWorkerState, healthy bool) *workerApp {
	return &workerApp{
		workerID: "w-test",
		state:    st,
		started:  clock.MonoNow().Add(-1500 * time.Millisecond),
		health: func(context.Context) *pyjson.OrderedMap {
			h := pyjson.NewOrderedMap()
			if healthy {
				h.Set("status", "healthy")
				h.Set("database", "connected")
				return h
			}
			h.Set("status", "unhealthy")
			h.Set("database", "error")
			h.Set("error", "ConnectionError()")
			return h
		},
		metrics: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "# metrics\n") }),
	}
}

func get(t *testing.T, h http.Handler, method, path string) (int, string, http.Header) {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w.Code, w.Body.String(), w.Header()
}

// jsonShape is the key order and the JSON type of each value of a flat object.
func jsonShape(t *testing.T, body string) []string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("not an object: %s", body)
	}
	var shape []string
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		var v any
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
		kind := "null"
		switch x := v.(type) {
		case string:
			kind = "string"
		case bool:
			kind = "bool"
		case json.Number:
			kind = "int"
			if strings.ContainsAny(x.String(), ".eE") {
				kind = "float"
			}
		case nil:
		default:
			kind = "other"
		}
		shape = append(shape, k.(string)+":"+kind)
	}
	return shape
}

// TestWorkerLivenessMatchesPython compares /health/live with the response the Python 1.3.0
// worker gave (testdata/worker/live.python.json, written by TestWorkerSubcommandVsPython).
func TestWorkerLivenessMatchesPython(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "worker", "live.python.json"))
	if err != nil {
		t.Fatal(err)
	}
	var golden struct{ Before, After string }
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	st := &fakeWorkerState{}
	app := newTestApp(st, true)
	code, before, hdr := get(t, app, http.MethodGet, "/health/live")
	if code != 200 || hdr.Get("Content-Type") != "application/json" {
		t.Fatalf("%d %q", code, hdr.Get("Content-Type"))
	}
	st.polled, st.age = true, 3
	_, after, _ := get(t, app, http.MethodGet, "/health/live")
	for _, c := range []struct{ name, got, want string }{{"before the first poll", before, golden.Before}, {"after a poll", after, golden.After}} {
		g, w := strings.Join(jsonShape(t, c.got), " "), strings.Join(jsonShape(t, c.want), " ")
		if g != w {
			t.Errorf("%s:\n go     %s\n python %s", c.name, g, w)
		}
	}
	if !strings.Contains(after, `"seconds_since_last_poll":3.0`) || !strings.Contains(after, `"uptime_seconds":1.5`) ||
		!strings.Contains(after, `"worker_id":"w-test"`) || !strings.Contains(before, `"seconds_since_last_poll":null`) {
		t.Fatalf("before %s\nafter %s", before, after)
	}
}

func TestWorkerReadiness(t *testing.T) {
	for _, healthy := range []bool{true, false} {
		app := newTestApp(&fakeWorkerState{shutdown: !healthy}, healthy)
		for _, path := range []string{"/health", "/health/ready"} {
			code, body, _ := get(t, app, http.MethodGet, path)
			wantCode, wantBody := 200, `{"status":"healthy","database":"connected","worker_id":"w-test","is_shutdown":false}`
			if !healthy {
				wantCode, wantBody = 503, `{"status":"unhealthy","database":"error","error":"ConnectionError()","worker_id":"w-test","is_shutdown":true}`
			}
			if code != wantCode || body != wantBody {
				t.Errorf("%s healthy=%t: %d %s", path, healthy, code, body)
			}
		}
	}
}

func TestWorkerRoutes(t *testing.T) {
	app := newTestApp(&fakeWorkerState{}, true)
	for _, c := range []struct {
		method, path string
		code         int
		body         string
	}{
		{"GET", "/", 200, `{"service":"hindsight-worker","worker_id":"w-test","is_shutdown":false}`},
		{"GET", "/metrics", 200, "# metrics\n"},
		{"GET", "/nope", 404, `{"detail":"Not Found"}`},
		{"POST", "/health", 405, `{"detail":"Method Not Allowed"}`},
		{"HEAD", "/health/live", 405, `{"detail":"Method Not Allowed"}`},
	} {
		code, body, hdr := get(t, app, c.method, c.path)
		if code != c.code || body != c.body {
			t.Errorf("%s %s: %d %q", c.method, c.path, code, body)
		}
		if code == 405 && hdr.Get("Allow") != "GET" {
			t.Errorf("%s %s: Allow %q", c.method, c.path, hdr.Get("Allow"))
		}
	}
}

type exitRecorder struct {
	mu    sync.Mutex
	codes []int
	ch    chan int
}

func (e *exitRecorder) exit(code int) {
	e.mu.Lock()
	e.codes = append(e.codes, code)
	e.mu.Unlock()
	e.ch <- code
}

func TestWorkerTwoStageSignal(t *testing.T) {
	sigs := make(chan os.Signal, 2)
	var out strings.Builder
	var outMu sync.Mutex
	rec := &exitRecorder{ch: make(chan int, 2)}
	forced := make(chan struct{}, 1)
	s := watchSignals(sigs, lockedWriter{&outMu, &out}, time.Hour, rec.exit, func() { forced <- struct{}{} })
	defer s.stop()
	sigs <- syscall.SIGTERM
	select {
	case <-s.requested:
	case <-time.After(5 * time.Second):
		t.Fatal("first signal did not request the shutdown")
	}
	sigs <- syscall.SIGINT
	select {
	case code := <-rec.ch:
		if code != 1 {
			t.Fatalf("exit %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second signal did not exit")
	}
	select {
	case <-forced:
	default:
		t.Fatal("force hook not run before the exit")
	}
	outMu.Lock()
	got := out.String()
	outMu.Unlock()
	want := "\nReceived shutdown signal, initiating graceful shutdown...\n(Press Ctrl+C again to force immediate exit)\n" +
		"\nReceived second signal, forcing immediate exit...\n"
	if got != want {
		t.Fatalf("stdout %q", got)
	}
}

func TestWorkerHardExitBackstop(t *testing.T) {
	sigs := make(chan os.Signal, 1)
	rec := &exitRecorder{ch: make(chan int, 2)}
	s := watchSignals(sigs, io.Discard, 50*time.Millisecond, rec.exit, func() {})
	defer s.stop()
	select {
	case <-rec.ch:
		t.Fatal("backstop fired before any signal")
	case <-time.After(150 * time.Millisecond):
	}
	sigs <- syscall.SIGTERM
	select {
	case code := <-rec.ch:
		if code != 1 {
			t.Fatalf("exit %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("backstop did not fire")
	}
}

func TestWorkerBackstopDisarmedByStop(t *testing.T) {
	sigs := make(chan os.Signal, 1)
	rec := &exitRecorder{ch: make(chan int, 2)}
	s := watchSignals(sigs, io.Discard, 100*time.Millisecond, rec.exit, func() {})
	sigs <- syscall.SIGTERM
	<-s.requested
	s.stop()
	select {
	case <-rec.ch:
		t.Fatal("backstop fired after a completed shutdown")
	case <-time.After(300 * time.Millisecond):
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

func TestWorkerCloseWithin(t *testing.T) {
	var logs strings.Builder
	var mu sync.Mutex
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lockedWriter{mu: &mu, w: &logs}, nil)))
	defer slog.SetDefault(prev)

	if !closeWithin(func() {}, time.Second, time.Second) {
		t.Fatal("prompt close reported as timed out")
	}

	release := make(chan struct{})
	defer close(release)
	start := clock.MonoNow()
	if closeWithin(func() { <-release }, 50*time.Millisecond, 50*time.Millisecond) {
		t.Fatal("stuck close reported as finished")
	}
	if d := clock.Since(start); d > 2*time.Second {
		t.Fatalf("closeWithin held %v", d)
	}

	late := make(chan struct{})
	go func() { time.Sleep(80 * time.Millisecond); close(late) }()
	if closeWithin(func() { <-late }, 50*time.Millisecond, 5*time.Second) {
		t.Fatal("close past the bound reported as finished")
	}

	mu.Lock()
	got := logs.String()
	mu.Unlock()
	for _, want := range []string{
		`msg="Engine close did not finish within 0s or stop within 0s of being cancelled; exiting without it"`,
		`msg="Engine close did not finish within 0s; exiting without it"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in\n%s", want, got)
		}
	}
}
