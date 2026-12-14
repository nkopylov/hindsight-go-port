//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
)

const runMainEnv = "HS_TEST_RUN_MAIN"

var updateWorkerGolden = flag.Bool("update-worker-golden", false, "rewrite testdata/worker/live.python.json")

func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) == "1" {
		os.Exit(run(os.Args[1:], os.Environ(), os.Stderr))
	}
	os.Exit(m.Run())
}

type workerProc struct {
	cmd  *exec.Cmd
	url  string
	out  *syncBuffer
	done chan struct{}
	code int
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func workerEnv(dbURL string, extra ...string) []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "TZ=UTC", "PYTHONHASHSEED=0",
		"HINDSIGHT_API_DATABASE_URL=" + dbURL,
		"HINDSIGHT_API_LLM_PROVIDER=mock", "HINDSIGHT_API_LLM_MODEL=openai/gpt-6-luna", "HINDSIGHT_API_LLM_API_KEY=dummy",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openrouter", "HINDSIGHT_API_EMBEDDINGS_OPENROUTER_MODEL=openai/text-embedding-3-small",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_DIMENSIONS=1536",
		"HINDSIGHT_API_RERANKER_PROVIDER=flashrank",
		"HINDSIGHT_API_RERANKER_FLASHRANK_CACHE_DIR=" + filepath.Join(dbtest.RepoRoot(), "runs", "cache", "flashrank"),
		"HINDSIGHT_API_ENABLE_RERANKING=false", "HINDSIGHT_API_ENABLE_TEXT_SEARCH=false",
		"HINDSIGHT_API_WORKER_POLL_INTERVAL_MS=50", "HINDSIGHT_API_WORKER_SHUTDOWN_DRAIN_SECONDS=2",
		"HINDSIGHT_API_CONSOLIDATION_RECONCILE_INTERVAL_SECONDS=0", "HINDSIGHT_API_RETENTION_SWEEP_INTERVAL_SECONDS=0",
		"HINDSIGHT_API_OPERATION_CLEANUP_INTERVAL_SECONDS=0", "HINDSIGHT_API_ATTACHMENT_SWEEP_INTERVAL_SECONDS=0",
		"HINDSIGHT_API_MENTAL_MODEL_REFRESH_TICK_SECONDS=0",
	}
	return append(env, extra...)
}

// startWorkerProc starts the Python reference worker (python=true) or this binary's worker
// subcommand and waits for /health to answer 200, unless wantHealthy is false.
func startWorkerProc(t *testing.T, python bool, env []string, id string, wantHealthy bool) *workerProc {
	t.Helper()
	port, err := pgctl.FreePort()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--http-host", "127.0.0.1", "--http-port", fmt.Sprint(port), "--worker-id", id}
	var cmd *exec.Cmd
	if python {
		cmd = exec.Command(filepath.Join(dbtest.RepoRoot(), ".venv-ref", "bin", "hindsight-worker"), args...)
		cmd.Env = env
	} else {
		cmd = exec.Command(os.Args[0], append([]string{"worker"}, args...)...)
		cmd.Env = append(env, runMainEnv+"=1")
	}
	p := &workerProc{cmd: cmd, url: fmt.Sprintf("http://127.0.0.1:%d", port), out: &syncBuffer{}, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = p.out, p.out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = cmd.Wait()
		p.code = cmd.ProcessState.ExitCode()
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			p.code = -int(ws.Signal())
		}
		close(p.done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-p.done
	})
	deadline := time.Now().Add(180 * time.Second)
	for {
		select {
		case <-p.done:
			t.Fatalf("worker (python=%t) exited %d before it was healthy:\n%s", python, p.code, p.out.String())
		default:
		}
		if r, err := http.Get(p.url + "/health"); err == nil {
			_ = r.Body.Close()
			if r.StatusCode == 200 || !wantHealthy {
				return p
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker (python=%t) not healthy:\n%s", python, p.out.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

type probe struct {
	Status int
	Allow  string
	Body   string
}

func (p *workerProc) probe(t *testing.T, method, path string) probe {
	t.Helper()
	req, _ := http.NewRequest(method, p.url+path, nil)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return probe{Status: r.StatusCode, Allow: r.Header.Get("Allow"), Body: string(b)}
}

func (p *workerProc) signal(t *testing.T, sig syscall.Signal) {
	t.Helper()
	if err := p.cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
}

func (p *workerProc) wait(t *testing.T, d time.Duration) int {
	t.Helper()
	select {
	case <-p.done:
		return p.code
	case <-time.After(d):
		t.Fatalf("still running after %s:\n%s", d, p.out.String())
		return 0
	}
}

func bootstrap(t *testing.T, url string) {
	t.Helper()
	if _, err := schema.Startup(context.Background(), url, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
}

// TestWorkerSubcommandVsPython starts the Python 1.3.0 worker and `hindsight-api worker` on one
// database, compares their routes by status, Allow header and JSON shape, then stops both with
// SIGTERM (exit 0, rows handed back) and with two signals (forced exit).
func TestWorkerSubcommandVsPython(t *testing.T) {
	if _, err := os.Stat(filepath.Join(dbtest.RepoRoot(), ".venv-ref", "bin", "hindsight-worker")); err != nil {
		t.Skip("no .venv-ref")
	}
	url := dbtest.URL(t)
	bootstrap(t, url)
	env := workerEnv(url)
	py := startWorkerProc(t, true, env, "w-py", true)
	gw := startWorkerProc(t, false, env, "w-go", true)
	time.Sleep(500 * time.Millisecond)

	routes := []struct{ method, path string }{
		{"GET", "/health"}, {"GET", "/health/ready"}, {"GET", "/health/live"}, {"GET", "/"},
		{"GET", "/nope"}, {"POST", "/health"}, {"HEAD", "/health/live"}, {"GET", "/metrics"},
	}
	var pyLive string
	for _, r := range routes {
		a, b := py.probe(t, r.method, r.path), gw.probe(t, r.method, r.path)
		if a.Status != b.Status || a.Allow != b.Allow {
			t.Errorf("%s %s: python %d Allow %q, go %d Allow %q", r.method, r.path, a.Status, a.Allow, b.Status, b.Allow)
		}
		if r.path == "/metrics" || r.method == "HEAD" {
			continue
		}
		pa, pb := strings.Join(jsonShape(t, a.Body), " "), strings.Join(jsonShape(t, b.Body), " ")
		if pa != pb {
			t.Errorf("%s %s shape:\n python %s\n go     %s", r.method, r.path, pa, pb)
		}
		if r.path == "/health/live" {
			pyLive = a.Body
			t.Logf("python %s\n go     %s", a.Body, b.Body)
		}
	}

	if *updateWorkerGolden {
		pyBefore := pythonLiveBeforePoll(t)
		b, _ := json.MarshalIndent(map[string]string{"Before": pyBefore, "After": pyLive}, "", "  ")
		if err := os.WriteFile(filepath.Join("testdata", "worker", "live.python.json"), append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	for _, p := range []*workerProc{py, gw} {
		p.signal(t, syscall.SIGTERM)
	}
	for name, p := range map[string]*workerProc{"python": py, "go": gw} {
		if code := p.wait(t, 30*time.Second); code != 0 {
			t.Errorf("%s: SIGTERM exit %d:\n%s", name, code, p.out.String())
		}
		for _, line := range []string{"Received shutdown signal, initiating graceful shutdown...", "Worker shutdown complete"} {
			if !strings.Contains(p.out.String(), line) {
				t.Errorf("%s: output lacks %q", name, line)
			}
		}
	}

	codes := map[string]int{}
	for name, python := range map[string]bool{"python": true, "go": false} {
		p := startWorkerProc(t, python, env, "w-twice-"+name, true)
		p.signal(t, syscall.SIGTERM)
		p.signal(t, syscall.SIGINT)
		codes[name] = p.wait(t, 30*time.Second)
		if !strings.Contains(p.out.String(), "Received second signal, forcing immediate exit...") {
			t.Errorf("%s: no second-signal line:\n%s", name, p.out.String())
		}
	}
	if codes["python"] != codes["go"] {
		t.Errorf("two signals: python exit %d, go exit %d", codes["python"], codes["go"])
	}
	t.Logf("two signals: exit %v", codes)
}

// pythonLiveBeforePoll is the reference worker app's /health/live before the poller's first
// cycle, served by FastAPI's test client over a stub poller.
func pythonLiveBeforePoll(t *testing.T) string {
	t.Helper()
	script := `
import types
from fastapi.testclient import TestClient
from hindsight_api.worker.main import create_worker_app
poller = types.SimpleNamespace(worker_id="w-py", is_shutdown=False, seconds_since_last_poll=None)
memory = types.SimpleNamespace(_pool=None)
print(TestClient(create_worker_app(poller, memory)).get("/health/live").text)
`
	cmd := exec.Command(filepath.Join(dbtest.RepoRoot(), ".venv-ref", "bin", "python"), "-I", "-c", script)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "TZ=UTC"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return lines[len(lines)-1]
}
