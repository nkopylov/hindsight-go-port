package providers_test

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/agentcli"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
)

// withAgents puts programs that answer "from <name>" on PATH, and a home directory with a Copilot login in place of the
// machine's.
func withAgents(t *testing.T) (home string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", home+"/bin:/usr/bin:/bin")
	t.Setenv("COPILOT_CLI_PATH", home+"/bin/copilot-runtime")
	for _, v := range []string{"COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"} {
		t.Setenv(v, "")
	}
	files := map[string]string{".copilot/config.json": "{}", "bin/copilot-runtime": "#!/bin/sh\n"}
	for _, p := range []string{"claude", "cursor-agent", "agy"} {
		files["bin/"+p] = "#!/bin/sh\ncat > /dev/null\necho '{\"type\":\"result\",\"result\":\"from " + p + "\"}'\n"
	}
	for name, content := range files {
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(agentcli.Shutdown)
	return home
}

func load(t *testing.T, env ...string) *config.Config {
	t.Helper()
	c, err := config.Load(append([]string{"HINDSIGHT_API_LLM_MODEL=m"}, env...))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A chain whose first model has no login goes on to the next one, and the server starts.
func TestChainPassesOverAMissingLogin(t *testing.T) {
	home := withAgents(t)
	if err := os.Remove(home + "/.copilot/config.json"); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(old)
	p, err := providers.LLM(load(t, "HINDSIGHT_API_LLM_PROVIDER=github-copilot", "HINDSIGHT_API_LLM_1_PROVIDER=cursor",
		"HINDSIGHT_API_LLM_1_API_KEY=invented-cursor-key", `HINDSIGHT_API_LLM_STRATEGY={"mode":"failover"}`), providers.Default, clock.Real{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Call(context.Background(), llm.Request{Messages: []llm.Message{{Role: "user", Content: "x"}}, Scope: "test"})
	if err != nil || res.Content != "from cursor-agent" {
		t.Errorf("%v %v", res.Content, err)
	}
	if want := "LLM github-copilot/m is unavailable and will fail every call until it is fixed and the server restarted: " +
		"GitHub Copilot account metadata was not found at " + home; !strings.Contains(log.String(), want) {
		t.Errorf("log %s", &log)
	}
	if strings.Contains(log.String(), "invented-cursor-key") {
		t.Errorf("the key is in the log: %s", &log)
	}
}

func TestClaudeSettingsOfAChainMemberKeepTheirName(t *testing.T) {
	withAgents(t)
	_, err := providers.LLM(load(t, "HINDSIGHT_API_LLM_PROVIDER=cursor", "HINDSIGHT_API_LLM_1_PROVIDER=claude-code",
		"HINDSIGHT_API_LLM_CLAUDE_CODE_SETTINGS=/nowhere.json", `HINDSIGHT_API_LLM_STRATEGY={"mode":"failover"}`), providers.Default, clock.Real{}, nil)
	if err == nil || !strings.HasSuffix(err.Error(), "HINDSIGHT_API_LLM_CLAUDE_CODE_SETTINGS points at /nowhere.json, which is not a file.") {
		t.Errorf("got %v", err)
	}
}
