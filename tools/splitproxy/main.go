// Command splitproxy fronts two servers on one database for the G1.7 SDK lists (plan phase 1 P1.32):
// retain (POST …/memories), recall (POST …/memories/recall) and reflect (POST …/reflect) go to the
// Python server, every other request to the Go server. Each answered request is one JSON line in -log.
package main

import (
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
	"strings"
	"sync"
	"syscall"
)

const (
	sidePython = "python"
	sideGo     = "go"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "splitproxy:", err)
		os.Exit(1)
	}
}

func run() error {
	listen := flag.String("listen", "127.0.0.1:0", "listen address")
	pyURL := flag.String("python", "", "Python server base URL (retain, recall, reflect)")
	goURL := flag.String("go", "", "Go server base URL (everything else)")
	basePath := flag.String("base-path", "", "HINDSIGHT_API_BASE_PATH of both servers")
	logPath := flag.String("log", "", "JSON-lines request log (default: none)")
	urlFile := flag.String("url-file", "", "write the proxy base URL here once it listens")
	flag.Parse()
	if *pyURL == "" || *goURL == "" {
		return errors.New("-python and -go are required")
	}
	logw := io.Discard
	if *logPath != "" {
		f, err := os.Create(*logPath)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		logw = f
	}
	h, err := newHandler(*pyURL, *goURL, *basePath, logw)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	base := "http://" + ln.Addr().String()
	if *urlFile != "" {
		if err := os.WriteFile(*urlFile+".tmp", []byte(base+"\n"), 0o644); err != nil {
			return err
		}
		if err := os.Rename(*urlFile+".tmp", *urlFile); err != nil {
			return err
		}
	}
	fmt.Printf("splitproxy: %s (python %s, go %s)\n", base, *pyURL, *goURL)
	srv := &http.Server{Handler: h}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() { <-sig; _ = srv.Close() }()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// side picks the server for a request; path is the escaped request path, so an encoded "/" in a bank
// id stays inside its segment.
func side(method, path, basePath string) string {
	if method != http.MethodPost || !strings.HasPrefix(path, basePath+"/v1/") {
		return sideGo
	}
	seg := strings.Split(strings.TrimPrefix(path, basePath+"/v1/"), "/")
	if len(seg) < 4 || seg[0] == "" || seg[1] != "banks" || seg[2] == "" {
		return sideGo
	}
	switch strings.Join(seg[3:], "/") {
	case "memories", "memories/recall", "reflect":
		return sidePython
	}
	return sideGo
}

type entry struct {
	Side   string `json:"side"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Status int    `json:"status"`
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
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

func newHandler(pyURL, goURL, basePath string, logw io.Writer) (http.Handler, error) {
	proxies := map[string]*httputil.ReverseProxy{}
	for name, raw := range map[string]string{sidePython: pyURL, sideGo: goURL} {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return nil, fmt.Errorf("%s URL %q: not an absolute URL", name, raw)
		}
		proxies[name] = &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(u)
			r.Out.Host = r.In.Host
		}}
	}
	var mu sync.Mutex
	enc := json.NewEncoder(logw)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		s := side(r.Method, path, basePath)
		sw := &statusWriter{ResponseWriter: w}
		proxies[s].ServeHTTP(sw, r)
		mu.Lock()
		defer mu.Unlock()
		_ = enc.Encode(entry{Side: s, Method: r.Method, Path: path, Status: sw.status})
	}), nil
}
