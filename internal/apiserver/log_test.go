package apiserver

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestJSONLog: every log line of the server and the worker is JSON on stdout, the one about .env included.
func TestJSONLog(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, ".env"), "HINDSIGHT_API_LOG_FORMAT=JSON\nHINDSIGHT_API_LLM_HTTP_LOG_LEVEL=x\n")
	for _, args := range [][]string{nil, {"worker"}} {
		cmd := exec.Command(os.Args[0], args...)
		cmd.Args[0] = "hindsight-api"
		cmd.Dir = dir
		cmd.Env = []string{runMainEnv + "=main", "HOME=" + dir, "HINDSIGHT_API_LLM_PROVIDER=mock", noDatabase, "HINDSIGHT_API_PORT=0",
			"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=x", "HINDSIGHT_API_ENABLE_RERANKING=false"}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err == nil {
			t.Fatal("started without a database")
		}
		var messages []string
		for l := range strings.Lines(stdout.String()) {
			var e struct{ Severity, Message, Timestamp, Logger string }
			if err := json.Unmarshal([]byte(l), &e); err != nil {
				if len(args) > 0 && !strings.HasPrefix(l, "{") { // the worker's banner
					continue
				}
				t.Fatalf("%v: %s: %v", args, l, err)
			}
			if e.Severity == "" || e.Timestamp == "" || e.Logger == "" {
				t.Errorf("%v: %s", args, l)
			}
			messages = append(messages, e.Message)
		}
		if len(messages) < 3 || !strings.HasPrefix(messages[0], "Read ") || !strings.Contains(stdout.String(), "startup failed") {
			t.Errorf("%v: messages %q", args, messages)
		}
		if strings.Contains(stderr.String(), "level=") {
			t.Errorf("%v: text log on stderr:\n%s", args, stderr.String())
		}
	}
}
