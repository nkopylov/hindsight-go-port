package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
)

// Group A checks (plan P0.16) run the reference against a capturing sink: every request the
// server sends upstream is kept with its raw body; embeddings and chat are answered by sink.go.

// applyOverrides replaces or appends KEY=value entries; an empty value removes the key.
func applyOverrides(env []string, overrides map[string]string) []string {
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		env = slices.DeleteFunc(env, func(e string) bool { return strings.HasPrefix(e, k+"=") })
		if overrides[k] != "" {
			env = append(env, k+"="+overrides[k])
		}
	}
	return env
}

// upstreamReq is one request the reference sent to the sink.
type upstreamReq struct {
	Seq    int             `json:"seq"`
	Path   string          `json:"path"`
	Body   json.RawMessage `json:"body"`
	Status int             `json:"status"`
	Phase  string          `json:"phase"` // label set by the check (e.g. startup, retain)
}

// capture is the sink with a request journal. With denyChat, chat requests after the startup
// phase are answered 403 (as hsreplay --chat=deny) and only counted.
type capture struct {
	srv      *http.Server
	URL      string
	mu       sync.Mutex
	reqs     []upstreamReq
	phase    string
	denyChat bool
	embedURL string // if set, embeddings are forwarded to this base URL (devstub) instead of sinkEmbeddings
}

func startCapture() (*capture, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	c := &capture{URL: "http://" + ln.Addr().String(), phase: "startup"}
	c.srv = &http.Server{Handler: http.HandlerFunc(c.serve)}
	go func() { _ = c.srv.Serve(ln) }()
	return c, nil
}

func (c *capture) Close() error { return c.srv.Close() }

func (c *capture) setPhase(p string) {
	c.mu.Lock()
	c.phase = p
	c.mu.Unlock()
}

func (c *capture) requests() []upstreamReq {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.reqs)
}

func (c *capture) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	raw := json.RawMessage(body)
	if !json.Valid(body) {
		raw, _ = json.Marshal(string(body))
	}
	c.mu.Lock()
	rq := upstreamReq{Seq: len(c.reqs) + 1, Path: r.URL.Path, Body: raw, Phase: c.phase}
	deny := c.denyChat && c.phase != "startup"
	c.mu.Unlock()

	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	r.Body = io.NopCloser(bytes.NewReader(body))
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/embeddings" && c.embedURL != "":
		forward(rec, c.embedURL+"/embeddings", body)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/embeddings":
		sinkEmbeddings(rec, r)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions" && deny:
		writeJSON(rec, http.StatusForbidden, map[string]any{
			"error": map[string]string{"type": "chat_denied", "message": "hscheck: chat denied (C24)"}})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions":
		sinkChat(rec, r)
	default:
		writeJSON(rec, http.StatusServiceUnavailable, map[string]any{
			"error": map[string]string{"type": "hscheck_sink", "message": "not served"}})
	}
	rq.Status = rec.status
	c.mu.Lock()
	c.reqs = append(c.reqs, rq)
	c.mu.Unlock()
}

func forward(w http.ResponseWriter, url string, body []byte) {
	resp, err := httpClient.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": map[string]string{"message": err.Error()}})
		return
	}
	defer func() { _ = resp.Body.Close() }()
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// live is a running reference on a fresh cluster at the harness clock.
type live struct {
	e   *env
	pre *proc.Preload
	pg  *pgctl.Server
	cap *capture
	db  *pgx.Conn
	ref *proc.Server
	dev *proc.Process
}

// startLive starts Postgres (postgresql.exact.conf + extraConf) under the clock file at t0, the
// capturing sink and the reference with profile and overrides.
func startLive(ctx context.Context, e *env, profile string, overrides map[string]string, extraConf string) (*live, error) {
	l := &live{e: e}
	var err error
	if l.pre, err = e.preload("2026-03-01 09:00:00"); err != nil {
		return nil, err
	}
	if l.pg, err = e.startPG(ctx, l.pre, extraConf); err != nil {
		return nil, err
	}
	if l.cap, err = startCapture(); err != nil {
		l.close()
		return nil, err
	}
	if l.dev, l.cap.embedURL, err = e.startDevstub(ctx); err != nil {
		l.close()
		return nil, err
	}
	if err := l.restart(ctx, "python", profile, overrides); err != nil {
		l.close()
		return nil, err
	}
	if l.db, err = pgx.Connect(ctx, l.pg.DatabaseURL()); err != nil {
		l.close()
		return nil, err
	}
	return l, nil
}

// restart stops the running reference (if any) and starts it again as name.
func (l *live) restart(ctx context.Context, name, profile string, overrides map[string]string) error {
	if l.ref != nil {
		if err := l.ref.Stop(); err != nil {
			return err
		}
		l.ref = nil
	}
	l.cap.setPhase("startup")
	ref, err := l.e.startRefWith(ctx, name, profile, l.pg.DatabaseURL(), l.cap.URL, l.pre, overrides)
	if err != nil {
		return err
	}
	l.ref = ref
	return nil
}

func (l *live) close() {
	if l.db != nil {
		_ = l.db.Close(context.Background())
	}
	if l.ref != nil {
		_ = l.ref.Stop()
	}
	if l.cap != nil {
		_ = l.cap.Close()
	}
	if l.dev != nil {
		_ = l.dev.Stop(syscall.SIGTERM, 5*time.Second)
	}
	if l.pg != nil {
		_ = l.pg.Stop()
	}
}

// startDevstub runs harness/devstub (the exact-mock embeddings upstream, plan §4) on a free port.
func (e *env) startDevstub(ctx context.Context) (*proc.Process, string, error) {
	port, err := pgctl.FreePort()
	if err != nil {
		return nil, "", err
	}
	p, err := proc.Start(proc.Spec{Name: "devstub", Path: e.refPy,
		Args: []string{"-I", filepath.Join(e.root, "harness", "devstub", "devstub.py"), "--port", strconv.Itoa(port)},
		Env:  []string{"PATH=/usr/bin:/bin"}, Dir: e.runDir, LogPath: filepath.Join(e.runDir, "devstub.log")})
	if err != nil {
		return nil, "", err
	}
	addr := "127.0.0.1:" + strconv.Itoa(port)
	start := clock.MonoNow()
	for {
		if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
			_ = c.Close()
			return p, "http://" + addr + "/v1", nil
		}
		if clock.Since(start) > 30*time.Second {
			_ = p.Stop(syscall.SIGTERM, time.Second)
			return nil, "", fmt.Errorf("devstub did not listen on %s", addr)
		}
		select {
		case <-ctx.Done():
			_ = p.Stop(syscall.SIGTERM, time.Second)
			return nil, "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// exchange is one HTTP call to the reference.
type exchange struct {
	Method string          `json:"method"`
	Path   string          `json:"path"`
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body,omitempty"`
}

var httpClient = &http.Client{Timeout: 10 * time.Minute}

// call sends a JSON body (or none) and returns the status and raw response body.
func (l *live) call(ctx context.Context, method, path, body string) (*exchange, error) {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, l.ref.BaseURL+path, rd)
	if err != nil {
		return nil, err
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return do(req, method, path)
}

func do(req *http.Request, method, path string) (*exchange, error) {
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	x := &exchange{Method: method, Path: path, Status: resp.StatusCode, Body: b}
	if !json.Valid(b) {
		x.Body, _ = json.Marshal(string(b))
	}
	return x, nil
}

// must2xx calls and fails unless the status is 2xx.
func (l *live) must2xx(ctx context.Context, method, path, body string) (*exchange, error) {
	x, err := l.call(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	if x.Status/100 != 2 {
		return x, fmt.Errorf("%s %s: %d %s", method, path, x.Status, x.Body)
	}
	return x, nil
}

// waitQuiet waits until async_operations has no pending/processing row and the row counts of
// memory_units, memory_links and async_operations are unchanged over two polls 300 ms apart.
func (l *live) waitQuiet(ctx context.Context, limit time.Duration) error {
	const q = `SELECT (SELECT count(*) FROM async_operations WHERE status IN ('pending','processing')),
		(SELECT count(*) FROM memory_units), (SELECT count(*) FROM memory_links), (SELECT count(*) FROM async_operations)`
	start := clock.MonoNow()
	var prev [4]int64
	stable := 0
	for {
		var cur [4]int64
		if err := l.db.QueryRow(ctx, q).Scan(&cur[0], &cur[1], &cur[2], &cur[3]); err != nil {
			return err
		}
		if cur[0] == 0 && cur == prev {
			stable++
		} else {
			stable = 0
		}
		if stable >= 2 {
			return nil
		}
		prev = cur
		if clock.Since(start) > limit {
			return fmt.Errorf("not quiescent after %s (pending/processing=%d)", limit, cur[0])
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// count runs a SELECT returning one integer.
func (l *live) count(ctx context.Context, q string, args ...any) (int64, error) {
	var n int64
	err := l.db.QueryRow(ctx, q, args...).Scan(&n)
	return n, err
}

// nullPaths lists the dotted paths of all JSON null values in body (list items as [i]).
func nullPaths(body []byte) ([]string, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	out := []string{}
	var walk func(p string, v any)
	walk = func(p string, v any) {
		switch t := v.(type) {
		case nil:
			out = append(out, p)
		case map[string]any:
			for k, c := range t {
				walk(strings.TrimPrefix(p+"."+k, "."), c)
			}
		case []any:
			for i, c := range t {
				walk(fmt.Sprintf("%s[%d]", p, i), c)
			}
		}
	}
	walk("", v)
	slices.Sort(out)
	return out, nil
}

func sha256hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
