package apiserver

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels/refresh"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
	"github.com/nkopylov/hindsight-go-port/internal/worker"
)

func loadCfg(t *testing.T, env ...string) *config.Config {
	t.Helper()
	c, err := config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestClaimFilter(t *testing.T) {
	id := "HINDSIGHT_API_WORKER_ID=go-1"
	for _, c := range []struct {
		env     []string
		ported  bool
		failure string
	}{
		{nil, false, ""},
		{[]string{envClaimPortedOnly + "=false", id}, false, ""},
		{[]string{envClaimPortedOnly + "=true", id}, true, ""},
		{[]string{envClaimPortedOnly + "=1", id}, true, ""},
		{[]string{envClaimPortedOnly + "=yes", id}, false, "not a boolean"},
		{[]string{envClaimPortedOnly + "=true"}, false, "needs HINDSIGHT_API_WORKER_ID"},
		{[]string{envClaimPortedOnly + "=true", "HINDSIGHT_API_WORKER_ENABLED=false"}, true, ""},
		{[]string{envSkipTypes + "=consolidation", id}, false, "needs " + envClaimPortedOnly},
		{[]string{envClaimPortedOnly + "=false", envSkipTypes + "=consolidation", id}, false, "needs " + envClaimPortedOnly},
		{[]string{envClaimPortedOnly + "=true", envSkipTypes + "=reflect", id}, false, `"reflect" is not an operation type`},
		{[]string{envClaimPortedOnly + "=true", envSkipTypes + "=batch_retain", id}, false, "is not an operation type"},
		{[]string{envClaimPortedOnly + "=true", envSkipTypes + "=consolidation", id}, true, ""},
		{[]string{envSkipTypes + "=", id}, false, ""},
	} {
		cfg := loadCfg(t, c.env...)
		a, err := claimFilter(c.env, &cfg.Static)
		switch {
		case c.failure != "":
			if err == nil || !strings.Contains(err.Error(), c.failure) {
				t.Errorf("%v: error %v, want %q", c.env, err, c.failure)
			}
		case err != nil:
			t.Errorf("%v: %v", c.env, err)
		case (a != nil) != c.ported:
			t.Errorf("%v: filter %+v, want ported-only %t", c.env, a, c.ported)
		}
	}
}

func TestClaimFilterSkipTypes(t *testing.T) {
	id := "HINDSIGHT_API_WORKER_ID=go-1"
	on := envClaimPortedOnly + "=true"
	for _, c := range []struct {
		skip string
		want []string
	}{
		{"", []string{"retain", "graph_maintenance", "consolidation", "refresh_mental_model", "webhook_delivery", "session_sync", "delete_documents", "export_documents", "import_documents", "export_bank", "import_bank", "clone_bank", "knowledge_ingest", "file_convert_retain"}},
		{" , ", []string{"retain", "graph_maintenance", "consolidation", "refresh_mental_model", "webhook_delivery", "session_sync", "delete_documents", "export_documents", "import_documents", "export_bank", "import_bank", "clone_bank", "knowledge_ingest", "file_convert_retain"}},
		{"refresh_mental_model,webhook_delivery", []string{"retain", "graph_maintenance", "consolidation", "session_sync", "delete_documents", "export_documents", "import_documents", "export_bank", "import_bank", "clone_bank", "knowledge_ingest", "file_convert_retain"}},
		{" consolidation , graph_maintenance ", []string{"retain", "refresh_mental_model", "webhook_delivery", "session_sync", "delete_documents", "export_documents", "import_documents", "export_bank", "import_bank", "clone_bank", "knowledge_ingest", "file_convert_retain"}},
		{"retain,graph_maintenance,consolidation,refresh_mental_model,webhook_delivery,session_sync,delete_documents,export_documents,import_documents,export_bank,import_bank,clone_bank,knowledge_ingest,file_convert_retain", []string{}},
	} {
		env := []string{on, id, envSkipTypes + "=" + c.skip}
		cfg := loadCfg(t, env...)
		a, err := claimFilter(env, &cfg.Static)
		if err != nil {
			t.Fatalf("%q: %v", c.skip, err)
		}
		if !slices.Equal(a.OperationTypes, c.want) {
			t.Errorf("%q: claim %+v, want types %v", c.skip, a, c.want)
		}
	}
	if a := worker.PortedOnly(); !slices.Contains(a.OperationTypes, "consolidation") {
		t.Errorf("a skip changed worker.PortedOnly: %v", a.OperationTypes)
	}
}

func TestWireConsolidation(t *testing.T) {
	runner := &consolidation.Runner{}
	ok := func() (*consolidation.Runner, error) { return runner, nil }
	broken := func() (*consolidation.Runner, error) { return nil, errors.New("no consolidation LLM") }
	unused := func() (*consolidation.Runner, error) {
		t.Fatal("built a runner for a claim without consolidation")
		return nil, nil
	}
	ported := func() *queue.Allow { return worker.PortedOnly() }

	x := &worker.Executor{}
	if a := wireConsolidation(x, ported(), ok); x.Consolidation != runner || !slices.Contains(a.OperationTypes, "consolidation") {
		t.Errorf("ported claim: runner %p, claim %v", x.Consolidation, a.OperationTypes)
	}
	x = &worker.Executor{}
	if a := wireConsolidation(x, ported(), broken); x.Consolidation != nil || slices.Contains(a.OperationTypes, "consolidation") || len(a.OperationTypes) != len(worker.PortedOnly().OperationTypes)-1 {
		t.Errorf("ported claim, no runner: runner %p, claim %v", x.Consolidation, a.OperationTypes)
	}
	x = &worker.Executor{}
	if a := wireConsolidation(x, &queue.Allow{OperationTypes: []string{"retain"}}, unused); x.Consolidation != nil || !slices.Equal(a.OperationTypes, []string{"retain"}) {
		t.Errorf("claim without consolidation: runner %p, claim %v", x.Consolidation, a.OperationTypes)
	}
	x = &worker.Executor{}
	if a := wireConsolidation(x, nil, ok); x.Consolidation != runner || a != nil {
		t.Errorf("unfiltered claim: runner %p, claim %+v", x.Consolidation, a)
	}
	x = &worker.Executor{}
	if a := wireConsolidation(x, nil, broken); x.Consolidation != nil || a != nil {
		t.Errorf("unfiltered claim, no runner: runner %p, claim %+v", x.Consolidation, a)
	}
}

func TestWireRefresh(t *testing.T) {
	ok := func() (*refresh.Service, error) { return &refresh.Service{}, nil }
	broken := func() (*refresh.Service, error) { return nil, errors.New("no refresh LLM") }
	for _, c := range []struct {
		name    string
		allow   *queue.Allow
		build   func() (*refresh.Service, error)
		wired   bool
		claimed bool
	}{
		{"ported claim", worker.PortedOnly(), ok, true, true},
		{"ported claim, no refresher", worker.PortedOnly(), broken, false, false},
		{"claim without refreshes", &queue.Allow{OperationTypes: []string{"retain"}}, ok, false, false},
		{"unfiltered claim", nil, ok, true, true},
		{"unfiltered claim, no refresher", nil, broken, false, true},
	} {
		x := &worker.Executor{}
		a := wireRefresh(x, c.allow, c.build)
		if (x.RefreshMentalModel != nil) != c.wired || (a == nil || slices.Contains(a.OperationTypes, "refresh_mental_model")) != c.claimed {
			t.Errorf("%s: wired %t, claim %+v", c.name, x.RefreshMentalModel != nil, a)
		}
	}
}

func TestDeferJitter(t *testing.T) {
	for _, c := range []struct {
		env     []string
		fixed   bool
		failure string
	}{
		{nil, false, ""},
		{[]string{envDeferJitter + "=true"}, false, ""},
		{[]string{envDeferJitter + "=false"}, true, ""},
		{[]string{envDeferJitter + "=0"}, true, ""},
		{[]string{envDeferJitter + "=off"}, false, "not a boolean"},
	} {
		u, err := deferJitter(c.env)
		switch {
		case c.failure != "":
			if err == nil || !strings.Contains(err.Error(), c.failure) {
				t.Errorf("%v: error %v, want %q", c.env, err, c.failure)
			}
		case err != nil:
			t.Errorf("%v: %v", c.env, err)
		case (u != nil) != c.fixed:
			t.Errorf("%v: uniform set %t, want %t", c.env, u != nil, c.fixed)
		case u != nil && u(0.5, 1.5) != 1:
			t.Errorf("%v: uniform(0.5, 1.5) = %v, want 1", c.env, u(0.5, 1.5))
		}
	}
}

func TestParseFlagsDefaults(t *testing.T) {
	o, err := parseFlags(nil, nil, loadCfg(t, "HINDSIGHT_API_PORT=9001", "HINDSIGHT_API_WORKERS=3"), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if o.host != "0.0.0.0" || o.port != 9001 || o.workers != 3 || o.logLevel != "info" || o.accessLog {
		t.Fatalf("%+v", o)
	}
	o, _ = parseFlags(nil, nil, loadCfg(t, "HINDSIGHT_API_HOST=127.0.0.1", "HINDSIGHT_API_ACCESS_LOG=true", "HINDSIGHT_API_LOG_LEVEL=debug"), io.Discard)
	if o.host != "127.0.0.1" || !o.accessLog || o.logLevel != "debug" {
		t.Fatalf("%+v", o)
	}
}

func TestParseFlagsOverrides(t *testing.T) {
	var stderr strings.Builder
	o, err := parseFlags([]string{"--host", "::1", "--port=9", "--workers", "4", "--access-log", "--no-access-log",
		"--log-level", "trace", "--idle-timeout", "5", "--proxy-headers", "--forwarded-allow-ips", "*", "--reload"}, nil,
		loadCfg(t, "HINDSIGHT_API_ACCESS_LOG=true"), &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if o.host != "::1" || o.port != 9 || o.workers != 4 || o.accessLog || o.logLevel != "trace" {
		t.Fatalf("%+v", o)
	}
	if o.proxies != "*" || o.daemon {
		t.Errorf("%+v", o)
	}
	for _, want := range []string{
		"--idle-timeout 5 is ignored: the daemon no longer auto-exits when idle.",
		"--workers 4 is ignored: this server runs one process",
	} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr.String())
		}
	}
}

func TestParseFlagsDaemon(t *testing.T) {
	child := []string{envDaemonChild + "=1"}
	for _, c := range []struct {
		args, environ []string
		cfg           string
		host          string
		port          int
	}{
		{[]string{"--daemon"}, nil, "HINDSIGHT_API_PORT=9001", "127.0.0.1", 8888},
		{nil, child, "HINDSIGHT_API_PORT=9001", "127.0.0.1", 8888},
		{[]string{"--daemon", "--port", "9002", "--host", "0.0.0.0"}, nil, "HINDSIGHT_API_PORT=9001", "0.0.0.0", 9002},
		{[]string{"--daemon"}, nil, "HINDSIGHT_API_HOST=::1", "::1", 8888},
	} {
		if o, err := parseFlags(c.args, c.environ, loadCfg(t, c.cfg), io.Discard); err != nil || o.host != c.host || o.port != c.port {
			t.Errorf("%v %v: %+v, %v", c.args, c.environ, o, err)
		}
	}
}

func TestParseFlagsProxies(t *testing.T) {
	for _, c := range []struct {
		args, environ []string
		want          string
	}{
		{nil, []string{"FORWARDED_ALLOW_IPS=*"}, ""},
		{[]string{"--proxy-headers"}, nil, "127.0.0.1,::1"},
		{[]string{"--proxy-headers"}, []string{"FORWARDED_ALLOW_IPS=10.0.0.1"}, "10.0.0.1"},
		{[]string{"--proxy-headers", "--forwarded-allow-ips", "10.0.0.2"}, []string{"FORWARDED_ALLOW_IPS=10.0.0.1"}, "10.0.0.2"},
	} {
		if o, err := parseFlags(c.args, c.environ, loadCfg(t), io.Discard); err != nil || o.proxies != c.want {
			t.Errorf("%v %v: %q, %v", c.args, c.environ, o.proxies, err)
		}
	}
}

func TestFollowAllProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "")
	got, err := followAllProxy([]string{"ALL_PROXY=socks5://p:1", "https_proxy=http://q:2"})
	if err != nil || !slices.Equal(got, []string{"ALL_PROXY=socks5://p:1", "https_proxy=http://q:2", "HTTP_PROXY=socks5://p:1"}) ||
		os.Getenv("HTTP_PROXY") != "socks5://p:1" || os.Getenv("HTTPS_PROXY") != "" {
		t.Errorf("%q, %v", got, err)
	}
	if got, err := followAllProxy([]string{"A=1"}); err != nil || len(got) != 1 {
		t.Errorf("%q, %v", got, err)
	}
}

func TestParseFlagsErrors(t *testing.T) {
	for _, args := range [][]string{
		{"--log-level", "verbose"},
		{"--port", "abc"},
		{"--workers", "1.5"},
		{"--bogus"},
	} {
		if _, err := parseFlags(args, nil, loadCfg(t), io.Discard); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}

func TestWaitForPort(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	start := clock.MonoNow()
	err = waitForPort("127.0.0.1", port, 300*time.Millisecond, 100*time.Millisecond)
	if !errors.Is(err, syscall.EADDRINUSE) || !strings.HasPrefix(err.Error(), "[Errno ") || !strings.Contains(err.Error(), "Address already in use") {
		t.Fatalf("err %v", err)
	}
	if d := clock.Since(start); d < 300*time.Millisecond {
		t.Fatalf("gave up after %s, before the grace period", d)
	}
	_ = ln.Close()
	if err := waitForPort("127.0.0.1", port, time.Second, 100*time.Millisecond); err != nil {
		t.Fatalf("free port: %v", err)
	}
	if err := waitForPort("::1", 0, 0, time.Millisecond); err != nil {
		t.Fatalf("ipv6 loopback: %v", err)
	}
}

func TestReleasedPortIsWaitedFor(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = ln.Close()
	}()
	if err := waitForPort("127.0.0.1", port, 3*time.Second, 50*time.Millisecond); err != nil {
		t.Fatalf("port released during the grace period: %v", err)
	}
}

func TestDateHeaderFollowsClock(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	h := dateHeader(clock.NewFixed(at), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if got := w.Header().Get("Date"); got != "Fri, 02 Jan 2026 03:04:05 GMT" {
		t.Fatalf("Date %q", got)
	}
	w = httptest.NewRecorder()
	dateHeader(clock.Real{}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if got := w.Header().Get("Date"); got != "" {
		t.Fatalf("real clock: Date %q set by the middleware (net/http sets it)", got)
	}
}
