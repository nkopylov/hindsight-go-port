package apiserver

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/worker"
)

func checkConfig(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	code := runCheckConfig(args, []string{"HINDSIGHT_API_LLM_PROVIDER=bogus"}, &out, &out)
	return code, out.String()
}

func writeFile(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCheckConfigProdEnv(t *testing.T) {
	prod := filepath.Join("..", "..", "testdata", "prod.env")
	goEnv := filepath.Join("..", "..", "deploy", "familyclaw", "env", "hindsight-go.env")
	for _, args := range [][]string{
		{"--env-file", prod},
		{"--env-file", prod, "--env-file", goEnv},
		{"--env-file", prod, "--env-file", goEnv, "--working-dir", t.TempDir()},
	} {
		if code, out := checkConfig(t, args...); code != 0 || !strings.Contains(out, "check-config: ok") {
			t.Errorf("%v: exit %d\n%s", args, code, out)
		}
	}
	if code := run([]string{"check-config", "--env-file", prod}, nil, io.Discard); code != 0 {
		t.Errorf("run check-config: exit %d", code)
	}
}

func TestCheckConfigNeedsOnlyAnLLMKey(t *testing.T) {
	f := writeFile(t, filepath.Join(t.TempDir(), "key.env"), "HINDSIGHT_API_LLM_API_KEY=placeholder\n")
	if code, out := checkConfig(t, "--env-file", f); code != 0 {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestCheckConfigRefusals(t *testing.T) {
	dir := t.TempDir()
	base := "HINDSIGHT_API_LLM_PROVIDER=openrouter\nHINDSIGHT_API_LLM_API_KEY=placeholder\n" +
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openrouter\nHINDSIGHT_API_EMBEDDINGS_OPENROUTER_MODEL=openai/text-embedding-3-small\n" +
		"HINDSIGHT_API_ENABLE_RERANKING=false\n"
	chain := base + "HINDSIGHT_API_LLM_STRATEGY={\"mode\":\"failover\"}\n"
	member := base + "HINDSIGHT_API_LLM_1_PROVIDER=ollama\n"
	batch := base + "HINDSIGHT_API_RETAIN_BATCH_ENABLED=true\n"
	for name, c := range map[string]struct {
		env  string
		want string
	}{
		"flashrank enabled": {base + "HINDSIGHT_API_RERANKER_PROVIDER=flashrank\nHINDSIGHT_API_ENABLE_RERANKING=true\n", "flashrank"},
		"unknown llm":       {"HINDSIGHT_API_LLM_PROVIDER=nope\n", "Invalid LLM provider: nope. Must be one of: openai, "},
		"llm not ported":    {"HINDSIGHT_API_LLM_PROVIDER=litellm\n", "LLM provider 'litellm' is not available in this port. Use one of: openai, "},
		"claim needs id":    {base + "HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY=true\n", "HINDSIGHT_API_WORKER_ID"},
		"serve mcp":         {base + "HINDSIGHT_GO_SERVE_MCP=maybe\n", "HINDSIGHT_GO_SERVE_MCP"},
		"retain llm":        {base + "HINDSIGHT_API_RETAIN_LLM_PROVIDER=litellm\n", "HINDSIGHT_API_RETAIN_LLM_PROVIDER: unsupported configuration: LLM provider 'litellm'"},
		"reflect llm":       {base + "HINDSIGHT_API_REFLECT_LLM_PROVIDER=nope\n", "HINDSIGHT_API_REFLECT_LLM_PROVIDER: Invalid LLM provider: nope."},
		"consolidation llm": {base + "HINDSIGHT_API_CONSOLIDATION_LLM_PROVIDER=litellm\n", "HINDSIGHT_API_CONSOLIDATION_LLM_PROVIDER: unsupported"},
		"refresh llm":       {base + "HINDSIGHT_API_MENTAL_MODEL_REFRESH_LLM_PROVIDER=litellm\n", "HINDSIGHT_API_MENTAL_MODEL_REFRESH_LLM_PROVIDER: unsupported"},
		"tokenizer":         {base + "HINDSIGHT_API_TOKENIZER_ENCODING=qwen3.5\n", "HINDSIGHT_API_TOKENIZER_ENCODING: Unknown tokenizer encoding 'qwen3.5'"},
		"chain member":      {chain + "HINDSIGHT_API_LLM_1_PROVIDER=litellm\n", "HINDSIGHT_API_LLM_1_PROVIDER: unsupported configuration: LLM provider 'litellm'"},
		"operation member": {base + "HINDSIGHT_API_RETAIN_LLM_1_PROVIDER=litellm\nHINDSIGHT_API_RETAIN_LLM_1_API_KEY=k\n" +
			"HINDSIGHT_API_RETAIN_LLM_STRATEGY={\"mode\":\"failover\"}\n", "HINDSIGHT_API_RETAIN_LLM_1_PROVIDER: unsupported"},
		"member tier":      {chain + "HINDSIGHT_API_LLM_1_PROVIDER=bedrock\nHINDSIGHT_API_LLM_1_BEDROCK_SERVICE_TIER=fast\n", "HINDSIGHT_API_LLM_1_BEDROCK_SERVICE_TIER: invalid service tier 'fast'"},
		"member project":   {chain + "HINDSIGHT_API_LLM_1_PROVIDER=vertexai\n", "HINDSIGHT_API_LLM_1_VERTEXAI_PROJECT_ID is required"},
		"member key":       {chain + "HINDSIGHT_API_LLM_1_PROVIDER=openai\n", "HINDSIGHT_API_LLM_1_API_KEY is required for provider 'openai'"},
		"weights":          {member + "HINDSIGHT_API_LLM_STRATEGY={\"mode\":\"round-robin\",\"weights\":[1]}\n", "LLM strategy 'weights' has 1 entries but the chain has 2 members"},
		"reflect metadata": {member + "HINDSIGHT_API_REFLECT_LLM_STRATEGY={\"mode\":\"metadata\",\"routes\":[{\"key\":\"k\",\"value\":\"v\",\"member\":1}]}\n", "The 'metadata' LLM strategy is only supported for retain"},
		"strategy mode":    {base + "HINDSIGHT_API_LLM_STRATEGY={\"mode\":\"random\"}\n", "Invalid LLM strategy mode 'random'"},
		"batch":            {batch, "HINDSIGHT_API_RETAIN_BATCH_ENABLED=true but the retain LLM provider 'openrouter' does not support the batch API. Either switch"},
		"batch chain": {batch + "HINDSIGHT_API_LLM_1_PROVIDER=ollama\nHINDSIGHT_API_LLM_STRATEGY={\"mode\":\"failover\"}\n",
			"but no member of the retain LLM chain ('openrouter', 'ollama') supports the batch API. Either switch"},
		"batch metadata": {batch + "HINDSIGHT_API_LLM_1_PROVIDER=openai\nHINDSIGHT_API_LLM_1_API_KEY=k\nHINDSIGHT_API_RETAIN_LLM_STRATEGY={\"mode\":\"metadata\",\"routes\":[{\"key\":\"k\",\"value\":\"v\",\"member\":1}]}\n",
			"HINDSIGHT_API_RETAIN_BATCH_ENABLED=true is not compatible with the 'metadata' LLM strategy. Batch retain submits"},
		"bad port": {base + "HINDSIGHT_API_PORT=x\n", "invalid literal for int()"},
	} {
		f := writeFile(t, filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".env"), c.env)
		code, out := checkConfig(t, "--env-file", f)
		if code == 0 || !strings.Contains(out, c.want) {
			t.Errorf("%s: exit %d, want != 0 and %q in\n%s", name, code, c.want, out)
		}
	}
	if code, _ := checkConfig(t, "--env-file", filepath.Join(dir, "missing.env")); code == 0 {
		t.Error("missing env file: exit 0")
	}
}

// A subscription provider is accepted; a missing login is a warning, as at the start of the server, and a login that is
// there is not printed.
func TestCheckConfigSubscriptions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "")
	log := slog.Default()
	defer slog.SetDefault(log)
	files := map[string][2]string{
		"openai-codex": {".codex/auth.json", `{"auth_mode":"chatgpt","tokens":{"access_token":"secret","refresh_token":"secret","account_id":"secret"}}`},
		"chatgpt": {".hindsight/chatgpt/credentials.json", `{"email":"secret","client_id":"c","access_token":"secret","refresh_token":"secret",` +
			`"expires_in":3600,"scopes":["chatgpt.tokens.use.direct"],"saved_at":"2026-12-07T11:00:00Z"}`},
		"xai-oauth": {".hindsight/xai_oauth.json", `{"tokens":{"access_token":"secret","refresh_token":"secret"}}`},
		"nous":      {".hermes/auth.json", `{"providers":{"nous":{"access_token":"secret","refresh_token":"secret"}}}`},
	}
	for provider, file := range files {
		var logged bytes.Buffer
		slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
		env := writeFile(t, filepath.Join(home, provider+".env"), "HINDSIGHT_API_DATABASE_URL=postgresql://h@127.0.0.1:1/x\nHINDSIGHT_API_LLM_PROVIDER="+provider+
			"\nHINDSIGHT_API_RETAIN_LLM_1_PROVIDER="+provider+"\nHINDSIGHT_API_RETAIN_LLM_STRATEGY={\"mode\":\"failover\"}\n")
		code, out := checkConfig(t, "--env-file", env)
		// xai-oauth reads its store at every call, so it says nothing here.
		if warned := strings.Contains(logged.String(), "is unavailable"); code != 0 || warned != (provider != "xai-oauth") {
			t.Errorf("%s without a login: exit %d, warned %v\n%s", provider, code, warned, out)
		}
		logged.Reset()
		path := filepath.Join(home, file[0])
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, path, file[1])
		if code, out = checkConfig(t, "--env-file", env); code != 0 || logged.Len() > 0 || strings.Contains(out, "secret") {
			t.Errorf("%s with a login: exit %d\n%s%s", provider, code, out, logged.String())
		}
	}
}

func TestCheckConfigChain(t *testing.T) {
	prod := filepath.Join("..", "..", "testdata", "prod.env")
	for name, env := range map[string]string{
		"failover": "HINDSIGHT_API_LLM_1_PROVIDER=ollama\nHINDSIGHT_API_LLM_STRATEGY={\"mode\":\"failover\"}\n",
		"batch member": "HINDSIGHT_API_RETAIN_BATCH_ENABLED=true\nHINDSIGHT_API_RETAIN_BATCH_POLL_INTERVAL_SECONDS=5\nHINDSIGHT_API_LLM_1_PROVIDER=openai\n" +
			"HINDSIGHT_API_LLM_1_API_KEY=k\nHINDSIGHT_API_LLM_STRATEGY={\"mode\":\"failover\"}\n",
		"batch retain model": "HINDSIGHT_API_RETAIN_BATCH_ENABLED=true\nHINDSIGHT_API_RETAIN_LLM_PROVIDER=openai\nHINDSIGHT_API_RETAIN_LLM_API_KEY=k\n",
		"batch unchecked":    "HINDSIGHT_API_RETAIN_BATCH_ENABLED=true\nHINDSIGHT_API_SKIP_LLM_VERIFICATION=true\n",
		"bedrock":            "HINDSIGHT_API_LLM_1_PROVIDER=bedrock\nHINDSIGHT_API_LLM_1_BEDROCK_SERVICE_TIER=flex\nHINDSIGHT_API_LLM_STRATEGY={\"mode\":\"failover\"}\n",
		// Without a strategy the members are not called, so their providers do not matter.
		"no strategy": "HINDSIGHT_API_LLM_1_PROVIDER=litellm\n",
	} {
		f := writeFile(t, filepath.Join(t.TempDir(), "chain.env"), env)
		if code, out := checkConfig(t, "--env-file", prod, "--env-file", f); code != 0 || strings.Contains(out, "warning") {
			t.Errorf("%s: exit %d\n%s", name, code, out)
		}
	}
	f := writeFile(t, filepath.Join(t.TempDir(), "chain.env"), "HINDSIGHT_API_LLM_1_PROVIDER=litellm\nHINDSIGHT_API_LLM_STRATEGY={\"mode\":\"failover\"}\n")
	if _, out := checkConfig(t, "--env-file", prod, "--env-file", f); strings.Count(out, "'litellm'") != 1 {
		t.Errorf("a member every operation shares is not named once:\n%s", out)
	}
}

func TestCheckConfigDotenv(t *testing.T) {
	prod := filepath.Join("..", "..", "testdata", "prod.env")
	root := t.TempDir()
	wd := filepath.Join(root, "srv", "hindsight")
	if err := os.MkdirAll(wd, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, out := checkConfig(t, "--env-file", prod, "--working-dir", wd); code != 0 {
		t.Fatalf("no .env: exit %d\n%s", code, out)
	}
	writeFile(t, filepath.Join(root, "srv", ".env"),
		"# comment\nexport HINDSIGHT_API_LLM_MODEL=secret-model-value\nHINDSIGHT_API_PORT = 9999\n\nnot a pair\n")
	code, out := checkConfig(t, "--env-file", prod, "--working-dir", wd)
	if code != 0 {
		t.Fatalf(".env in a parent: exit %d\n%s", code, out)
	}
	for _, want := range []string{filepath.Join("srv", ".env"), "HINDSIGHT_API_LLM_MODEL", "HINDSIGHT_API_PORT"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "secret-model-value") || strings.Contains(out, "9999") {
		t.Errorf("output shows a .env value:\n%s", out)
	}
}

// Without arguments the check sees what a start in the same directory would.
func TestCheckConfigReadsDotenvLikeStart(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, ".env"), "HINDSIGHT_API_LLM_PROVIDER=nope\n")
	t.Chdir(dir)
	var out bytes.Buffer
	if code := run([]string{"check-config"}, []string{"HINDSIGHT_API_LLM_PROVIDER=mock"}, &out); code == 0 || !strings.Contains(out.String(), "Invalid LLM provider: nope") {
		t.Errorf("exit %d\n%s", code, out.String())
	}
	prod, err := filepath.Abs(writeFile(t, filepath.Join(dir, "service.env"), "HINDSIGHT_API_LLM_PROVIDER=mock\nHINDSIGHT_API_ENABLE_RERANKING=false\n"))
	if err != nil {
		t.Fatal(err)
	}
	if code, out := checkConfig(t, "--env-file", prod); code == 0 && strings.Contains(out, "reads") {
		t.Errorf("--env-file alone read the .env:\n%s", out)
	}
}

func TestCheckConfigNamesIgnoredSettings(t *testing.T) {
	prod := filepath.Join("..", "..", "testdata", "prod.env")
	extra := writeFile(t, filepath.Join(t.TempDir(), "x.env"), "HINDSIGHT_API_LLM_HTTP_LOG_LEVEL=secret-level\n")
	code, out := checkConfig(t, "--env-file", prod, "--env-file", extra)
	if code != 0 || !strings.Contains(out, "warning: HINDSIGHT_API_LLM_HTTP_LOG_LEVEL set without effect") || strings.Contains(out, "secret-level") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestCheckConfigWarnsWithoutFFmpeg(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for provider, warned := range map[string]bool{"voyage": true, "cohere": false} {
		var out, errs bytes.Buffer
		code := runCheckConfig(nil, []string{"HINDSIGHT_API_LLM_API_KEY=k", "HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=" + provider, "HINDSIGHT_API_KB_EMBEDDINGS_API_KEY=k"}, &out, &errs)
		if code != 0 || strings.Contains(errs.String(), "ffmpeg") != warned {
			t.Errorf("%s: exit %d, %s", provider, code, errs.String())
		}
	}
}

func TestParseEnvFile(t *testing.T) {
	got, err := parseEnvFile([]byte("# c\n; c\nA=1\n B = two words \nC=\"\"\nD='q'\nE=\"x=y\"\nnoeq\nA=3\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"A=1", "B=two words", "C=", "D=q", "E=x=y", "A=3"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestStartRefusesBeforeDatabase: a setting the server cannot work with stops it before the database is
// opened, so nothing is migrated.
func TestStartRefusesBeforeDatabase(t *testing.T) {
	base := []string{"HINDSIGHT_API_LLM_PROVIDER=mock", "HINDSIGHT_API_ENABLE_RERANKING=false", "HINDSIGHT_API_PORT=0",
		"HINDSIGHT_API_DATABASE_URL=postgresql://127.0.0.1:1/none"}
	for _, extra := range []string{"HINDSIGHT_API_CONSOLIDATION_LLM_PROVIDER=litellm", "HINDSIGHT_API_TOKENIZER_ENCODING=qwen3.5"} {
		name, _, _ := strings.Cut(extra, "=")
		for _, args := range [][]string{nil, {"worker"}} {
			var out bytes.Buffer
			if code := run(args, append(base[:len(base):len(base)], extra), &out); code != exitStartup || !strings.Contains(out.String(), "Error: "+name+": ") {
				t.Errorf("%v %s: exit %d, want %d and the setting's name in\n%s", args, extra, code, exitStartup, out.String())
			}
		}
	}
}

// A worker that shares its queue leaves consolidation to the other one when its own LLM cannot do it.
func TestSharedQueueKeepsConsolidationWarning(t *testing.T) {
	cfg, err := loadConfig([]string{"HINDSIGHT_API_LLM_PROVIDER=mock", "HINDSIGHT_API_CONSOLIDATION_LLM_PROVIDER=litellm"})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkModels(cfg, worker.PortedOnly()); err != nil {
		t.Errorf("shared queue: %v", err)
	}
	if err := checkModels(cfg, nil); err == nil {
		t.Error("own queue: no error")
	}
}

// The providers of a vendor's program are accepted when the program is there; one that is missing stops the start.
func TestCheckConfigAgentProviders(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("COPILOT_CLI_PATH", bin+"/copilot-runtime")
	t.Setenv("GH_TOKEN", "invented-token")
	env := func(p string) string {
		return writeFile(t, filepath.Join(t.TempDir(), "env"), "HINDSIGHT_API_LLM_PROVIDER="+p+"\nHINDSIGHT_API_EMBEDDINGS_PROVIDER=openrouter\n"+
			"HINDSIGHT_API_EMBEDDINGS_OPENROUTER_API_KEY=k\nHINDSIGHT_API_RERANKER_PROVIDER=rrf\n")
	}
	for _, p := range []string{"cursor", "antigravity"} {
		if code, out := checkConfig(t, "--env-file", env(p)); code == 0 || !strings.Contains(out, "CLI not found on PATH.") {
			t.Errorf("%s without its program: exit %d\n%s", p, code, out)
		}
	}
	for _, p := range []string{"cursor-agent", "agy"} {
		writeFile(t, filepath.Join(bin, p), "#!/bin/sh\n")
		if err := os.Chmod(filepath.Join(bin, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"claude-code", "cursor", "antigravity", "github-copilot"} {
		if code, out := checkConfig(t, "--env-file", env(p)); code != 0 || strings.Contains(out, "invented-token") {
			t.Errorf("%s: exit %d\n%s", p, code, out)
		}
	}
}
