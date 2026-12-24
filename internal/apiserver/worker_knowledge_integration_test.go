//go:build integration

package apiserver

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
)

// TestWorkerProcessIngests queues an ingest through an API without a worker; the separate worker
// process must run it.
func TestWorkerProcessIngests(t *testing.T) {
	models := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Input []string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		vector := make([]float32, 1536)
		vector[0] = 1
		data := make([]map[string]any, len(in.Input))
		for i := range data {
			data[i] = map[string]any{"object": "embedding", "index": i, "embedding": vector}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "model": "stub", "data": data, "usage": map[string]int{}})
	}))
	defer models.Close()
	url := dbtest.URL(t)
	bootstrap(t, url)
	env := workerEnv(url, "HINDSIGHT_API_LLM_PROVIDER=none", "HINDSIGHT_API_RERANKER_PROVIDER=rrf",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=stub",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL="+models.URL, "HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=stub",
		"HINDSIGHT_API_ENABLE_KB=true", "HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=text")
	port, err := pgctl.FreePort()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "--host", "127.0.0.1", "--port", fmt.Sprint(port))
	cmd.Env = append(env, "HINDSIGHT_API_WORKER_ENABLED=false", runMainEnv+"=1")
	api := startProc(t, cmd, port, true)
	startWorkerProc(t, false, env, "w-kb", true)

	const banks = "/v1/default/knowledge-banks"
	call := func(method, path, body string) string {
		t.Helper()
		req, _ := http.NewRequest(method, api.url+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Body.Close() }()
		b, _ := io.ReadAll(r.Body)
		if r.StatusCode/100 != 2 {
			t.Fatalf("%s %s: %d %s", method, path, r.StatusCode, b)
		}
		return string(b)
	}
	const bank = "worker-kb"
	call("POST", banks, fmt.Sprintf(`{"bank_id":%q}`, bank))
	defer call("DELETE", banks+"/"+bank, "")
	call("POST", banks+"/"+bank+"/ingest", `{"async":true,"items":[{"document_id":"d","text":"The valve opens at noon."}]}`)
	var last string
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) { //nolint:forbidigo // a test's own patience
		last = call("GET", banks+"/"+bank+"/operations", "")
		if strings.Contains(last, `"completed"`) || strings.Contains(last, `"failed"`) {
			break
		}
	}
	if !strings.Contains(last, `"completed"`) {
		t.Fatal(last)
	}
}
