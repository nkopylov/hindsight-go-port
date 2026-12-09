// Command hsfront is the dogfood front of the port: every request goes to the Go server first,
// and a request the Go server answers 501 (a route it does not serve yet) is sent again, with the
// same method, path, headers and body, to the Python server. Each answered request is one JSON
// line in the log. GET /healthz checks GET /health of both servers. Routes listed in -python-routes
// ("METHOD TEMPLATE", comma-separated, default $HSFRONT_PYTHON_ROUTES) go to Python only.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/router"
)

const (
	sideGo     = "go"
	sidePython = "python"
	sideFront  = "front"

	reasonPinned = "pinned"
)

// Options configure the front.
type Options struct {
	GoURL, PythonURL      string
	MaxBodyBytes          int64
	ResponseHeaderTimeout time.Duration
	HealthTimeout         time.Duration
	Log                   io.Writer
	Clock                 clock.Clock
	// PythonRoutes is a comma-separated list of "METHOD TEMPLATE" (the log's method and route) sent
	// to Python without trying Go.
	PythonRoutes string
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "hsfront:", err)
		os.Exit(1)
	}
}

func run() error {
	listen := flag.String("listen", "127.0.0.1:8888", "listen address")
	goURL := flag.String("go", "http://127.0.0.1:8890", "Go server base URL (tried first)")
	pyURL := flag.String("python", "http://127.0.0.1:8889", "Python server base URL (serves what Go answers 501)")
	logPath := flag.String("log", "-", `JSON-lines request log ("-": stdout)`)
	maxBodyMB := flag.Int64("max-body-mb", 600, "largest request body buffered for a replay, in MiB")
	headerTimeout := flag.Duration("response-header-timeout", 10*time.Minute, "longest wait for a backend's response headers")
	healthTimeout := flag.Duration("health-timeout", 5*time.Second, "timeout of each backend check of /healthz")
	pyRoutes := flag.String("python-routes", os.Getenv("HSFRONT_PYTHON_ROUTES"),
		`routes sent straight to Python, comma-separated "METHOD TEMPLATE" (e.g. "POST /v1/default/banks/{bank_id}/memories/recall")`)
	check := flag.Bool("check", false, "validate the flags and exit")
	flag.Parse()
	logw := io.Writer(os.Stdout)
	if *logPath != "-" {
		f, err := os.OpenFile(*logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		logw = f
	}
	h, err := New(Options{GoURL: *goURL, PythonURL: *pyURL, MaxBodyBytes: *maxBodyMB << 20,
		ResponseHeaderTimeout: *headerTimeout, HealthTimeout: *healthTimeout, Log: logw, Clock: clock.Real{}, PythonRoutes: *pyRoutes})
	if err != nil || *check {
		return err
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "hsfront: http://%s (go %s, python %s, pinned to python %q)\n", ln.Addr(), *goURL, *pyURL, *pyRoutes)
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 5 * time.Minute}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Entry is one log line.
type Entry struct {
	Time     string  `json:"time"`
	Side     string  `json:"side"`
	Reason   string  `json:"reason,omitempty"`
	Method   string  `json:"method"`
	Route    string  `json:"route"`
	Path     string  `json:"path"`
	Status   int     `json:"status"`
	GoStatus int     `json:"go_status,omitempty"`
	Ms       float64 `json:"ms"`
	GoMs     float64 `json:"go_ms,omitempty"`
	Error    string  `json:"error,omitempty"`
}

type front struct {
	o       Options
	routes  *router.Router
	pinned  map[string]bool
	goURL   *url.URL
	pyURL   *url.URL
	goProxy *httputil.ReverseProxy
	pyProxy *httputil.ReverseProxy
	health  *http.Client
	mu      sync.Mutex
	enc     *json.Encoder
}

// request is the state of one request across its Go attempt and its replay.
type request struct {
	body     []byte
	started  time.Time
	side     string
	goStatus int
	goMs     float64
	err      error
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

type requestKey struct{}

var errReplay = errors.New("go answered 501")

// New is the front handler.
func New(o Options) (http.Handler, error) {
	f := &front{o: o, enc: json.NewEncoder(o.Log)}
	var err error
	if f.routes, err = router.New(httpapi.Routes, ""); err != nil {
		return nil, err
	}
	if f.pinned, err = pinnedRoutes(o.PythonRoutes); err != nil {
		return nil, err
	}
	if f.goURL, err = baseURL("go", o.GoURL); err != nil {
		return nil, err
	}
	if f.pyURL, err = baseURL("python", o.PythonURL); err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = o.ResponseHeaderTimeout
	tr.DisableCompression = true
	tr.MaxIdleConnsPerHost = 16
	f.goProxy = f.proxy(f.goURL, tr)
	f.goProxy.ModifyResponse = func(resp *http.Response) error {
		if resp.StatusCode == http.StatusNotImplemented {
			return errReplay
		}
		return nil
	}
	f.goProxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		st := r.Context().Value(requestKey{}).(*request)
		if !errors.Is(err, errReplay) {
			st.err = err
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		st.side, st.goStatus, st.goMs = sidePython, http.StatusNotImplemented, ms(clock.Since(st.started))
		f.pyProxy.ServeHTTP(w, withBody(r, st.body))
	}
	f.pyProxy = f.proxy(f.pyURL, tr)
	f.pyProxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		r.Context().Value(requestKey{}).(*request).err = err
		w.WriteHeader(http.StatusBadGateway)
	}
	f.health = &http.Client{Transport: tr, Timeout: o.HealthTimeout}
	return f, nil
}

// pinnedRoutes parses spec into a set of "METHOD TEMPLATE"; each must name a declared route.
func pinnedRoutes(spec string) (map[string]bool, error) {
	set := map[string]bool{}
	for item := range strings.SplitSeq(spec, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		method, template, ok := strings.Cut(item, " ")
		template = strings.TrimSpace(template)
		if !ok || !slices.ContainsFunc(httpapi.Routes, func(r httpapi.Route) bool {
			return r.Template == template && slices.Contains(r.Methods, method)
		}) {
			return nil, fmt.Errorf("python-routes: %q is not the METHOD TEMPLATE of a declared route", item)
		}
		set[method+" "+template] = true
	}
	return set, nil
}

func baseURL(name, raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("%s URL %q: not an absolute URL", name, raw)
	}
	return u, nil
}

func (f *front) proxy(u *url.URL, tr http.RoundTripper) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{Transport: tr, FlushInterval: -1, Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(u)
		r.Out.Host = r.In.Host
	}}
}

// withBody is r carrying body afresh, so the Go attempt and the replay send the same bytes.
func withBody(r *http.Request, body []byte) *http.Request {
	out := r.Clone(r.Context())
	out.TransferEncoding = nil
	out.ContentLength = int64(len(body))
	if len(body) == 0 {
		out.Body, out.GetBody = http.NoBody, nil
		return out
	}
	out.Body = io.NopCloser(bytes.NewReader(body))
	out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	return out
}

func (f *front) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		f.healthz(w, r)
		return
	}
	st := &request{side: sideGo, started: clock.MonoNow()}
	route, reason := f.routes.Label(r), ""
	sw := &statusWriter{ResponseWriter: w}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, f.o.MaxBodyBytes))
	_ = r.Body.Close()
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		st.side, st.err = sideFront, err
		writeDetail(sw, http.StatusRequestEntityTooLarge, "Request body too large")
	case err != nil:
		st.side, st.err = sideFront, err
		writeDetail(sw, http.StatusBadRequest, "Could not read the request body")
	default:
		st.body = body
		req := withBody(r.WithContext(context.WithValue(r.Context(), requestKey{}, st)), body)
		if f.pinned[r.Method+" "+route] {
			st.side, reason = sidePython, reasonPinned
			f.pyProxy.ServeHTTP(sw, req)
		} else {
			f.goProxy.ServeHTTP(sw, req)
		}
	}
	e := Entry{Time: f.o.Clock.Now().UTC().Format(time.RFC3339Nano), Side: st.side, Reason: reason, Method: r.Method, Route: route,
		Path: r.URL.EscapedPath(), Status: sw.status, GoStatus: st.goStatus, Ms: ms(clock.Since(st.started)), GoMs: st.goMs}
	if st.err != nil {
		e.Error = st.err.Error()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = f.enc.Encode(e)
}

func writeDetail(w http.ResponseWriter, status int, detail string) {
	b, _ := json.Marshal(map[string]string{"detail": detail})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// Backend is one backend's /health answer in /healthz.
type Backend struct {
	Status int    `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Health is the /healthz answer: 200 when both backends answer 200, else 503.
type Health struct {
	Status string  `json:"status"`
	Go     Backend `json:"go"`
	Python Backend `json:"python"`
}

func (f *front) healthz(w http.ResponseWriter, r *http.Request) {
	var h Health
	var wg sync.WaitGroup
	for _, c := range []struct {
		u   *url.URL
		out *Backend
	}{{f.goURL, &h.Go}, {f.pyURL, &h.Python}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			*c.out = f.check(r.Context(), c.u)
		}()
	}
	wg.Wait()
	status := http.StatusOK
	h.Status = "ok"
	if h.Go.Status != http.StatusOK || h.Python.Status != http.StatusOK {
		status, h.Status = http.StatusServiceUnavailable, "degraded"
	}
	b, _ := json.Marshal(h)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(b)
	}
}

func (f *front) check(ctx context.Context, base *url.URL) Backend {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.JoinPath("health").String(), nil)
	if err != nil {
		return Backend{Error: err.Error()}
	}
	resp, err := f.health.Do(req)
	if err != nil {
		return Backend{Error: err.Error()}
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return Backend{Status: resp.StatusCode}
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 && code >= http.StatusOK {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
