package apiserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

// A pg0 CLI whose start takes longer than the model-init timeout, then leaves the instance running.
const slowPG0 = `#!/bin/sh
echo "$*" >> "$FAKE_DIR/log"
case "$1" in
info)
  if [ -f "$FAKE_DIR/state" ]; then cat "$FAKE_DIR/state"; else echo '{"name":"x","running":false}'; fi ;;
start)
  sleep 1
  echo '{"name":"x","running":true,"uri":"postgresql://h:h@127.0.0.1:1/h","data_dir":"/d"}' > "$FAKE_DIR/state" ;;
stop)
  rm -f "$FAKE_DIR/state" ;;
esac
`

// A startup that times out while pg0 is still starting waits for that start and stops the
// instance it started (upstream aac54f7f1, #7031).
func TestStartEngineTimeoutStopsThePg0ItStarted(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "pg0")
	if err := os.WriteFile(bin, []byte(slowPG0), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PG0_EXECUTABLE", bin)
	t.Setenv("FAKE_DIR", dir)
	env := []string{
		"HINDSIGHT_API_DATABASE_URL=pg0://hs-go-timeout",
		"HINDSIGHT_API_MODEL_INIT_TIMEOUT=0.2",
		"HINDSIGHT_API_LLM_PROVIDER=mock",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openrouter", "HINDSIGHT_API_EMBEDDINGS_OPENROUTER_MODEL=openai/text-embedding-3-small",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_DIMENSIONS=1536",
		"HINDSIGHT_API_ENABLE_RERANKING=false",
	}
	cfg := loadCfg(t, env...)
	_, _, _, pg, err := startEngine(context.Background(), cfg, env, apikey.None{}, clock.Real{})
	if err == nil || !strings.Contains(err.Error(), "did not complete within 0.2s") || pg != nil {
		t.Fatalf("startEngine: pg %v, err %v", pg, err)
	}
	log, _ := os.ReadFile(filepath.Join(dir, "log"))
	if !strings.Contains(string(log), "stop --name hs-go-timeout") {
		t.Fatalf("the pg0 this startup started was left running; pg0 calls:\n%s", log)
	}
	if _, err := os.Stat(filepath.Join(dir, "state")); err == nil {
		t.Fatal("instance still running")
	}
}
