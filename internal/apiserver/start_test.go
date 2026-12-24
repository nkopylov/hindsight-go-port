package apiserver

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// runMainEnv makes the test binary the program: "1" is run, "main" is main with the .env.
const runMainEnv = "HS_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	switch os.Getenv(runMainEnv) {
	case "1":
		os.Exit(run(os.Args[1:], os.Environ(), os.Stderr))
	case "main":
		Main()
	}
	os.Exit(m.Run())
}

// runMain runs the program in dir under the name argv0 against a database nobody listens on.
func runMain(t *testing.T, dir, argv0 string, args []string, env ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Args[0] = argv0
	cmd.Dir = dir
	cmd.Env = append([]string{runMainEnv + "=main", "HOME=" + dir, "PATH=" + os.Getenv("PATH"), "HINDSIGHT_API_LLM_PROVIDER=mock",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=x",
		"HINDSIGHT_API_ENABLE_RERANKING=false", "HINDSIGHT_API_PORT=0"}, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

const noDatabase = "HINDSIGHT_API_DATABASE_URL=postgresql://127.0.0.1:1/none"

func TestStartReadsDotenv(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "work")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, ".env"), "HINDSIGHT_API_LLM_PROVIDER=nope\nHINDSIGHT_API_LLM_HTTP_LOG_LEVEL=hidden\n")
	for _, args := range [][]string{nil, {"worker"}} {
		out, err := runMain(t, dir, "hindsight-api", args, noDatabase)
		if err == nil {
			t.Fatalf("%v: started\n%s", args, out)
		}
		for _, want := range []string{"level=WARN", filepath.Join(filepath.Base(root), ".env") + ": sets 2 variable(s) (HINDSIGHT_API_LLM_PROVIDER, HINDSIGHT_API_LLM_HTTP_LOG_LEVEL)",
			"it replaces these values of the environment: HINDSIGHT_API_LLM_PROVIDER", "Invalid LLM provider: nope"} {
			if !strings.Contains(out, want) {
				t.Errorf("%v: output lacks %q:\n%s", args, want, out)
			}
		}
	}
	writeFile(t, filepath.Join(root, ".env"), "HINDSIGHT_API_LLM_HTTP_LOG_LEVEL=hidden\nHINDSIGHT_API_LLM_PROVIDER=mock\n")
	for _, args := range [][]string{nil, {"worker"}} {
		out, _ := runMain(t, dir, "hindsight-api", args, noDatabase)
		if !strings.Contains(out, "HINDSIGHT_API_LLM_HTTP_LOG_LEVEL set without effect") || strings.Contains(out, "hidden") {
			t.Errorf("%v: %s", args, out)
		}
	}
}

func TestCommandNames(t *testing.T) {
	for _, c := range []struct {
		argv0 string
		args  []string
		want  string
	}{
		{"hindsight-worker", []string{"-h"}, "Usage of hindsight-api worker"},
		{"/usr/bin/hindsight-local-mcp", []string{"-h"}, "Usage of hindsight-api:"},
		{"hindsight-api", []string{"local-mcp", "-h"}, "Usage of hindsight-api:"},
	} {
		if out, _ := runMain(t, t.TempDir(), c.argv0, c.args); !strings.Contains(out, c.want) {
			t.Errorf("%s %v: output lacks %q:\n%s", c.argv0, c.args, c.want, out)
		}
	}
}

func TestLocalMCPDatabase(t *testing.T) {
	for _, c := range []struct {
		env  string
		want bool
	}{{"", true}, {noDatabase, false}} {
		dir := t.TempDir()
		pg0 := writeFile(t, filepath.Join(dir, "pg0"), "#!/bin/sh\necho \"$@\" >> \"$HOME/pg0.args\"\nkill -9 $PPID\n")
		if err := os.Chmod(pg0, 0o755); err != nil {
			t.Fatal(err)
		}
		out, err := runMain(t, dir, "hindsight-local-mcp", nil, "PG0_EXECUTABLE="+pg0, c.env)
		if err == nil {
			t.Fatalf("started\n%s", out)
		}
		asked, _ := os.ReadFile(filepath.Join(dir, "pg0.args"))
		if got := strings.Contains(string(asked), "hindsight-mcp"); got != c.want {
			t.Errorf("%q: embedded database asked for: %t, want %t\n%s\n%s", c.env, got, c.want, asked, out)
		}
	}
}

func TestDaemon(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	dir := t.TempDir()
	if out, err := runMain(t, dir, "hindsight-api", []string{"--daemon", "--port", port}, noDatabase, "HINDSIGHT_API_LLM_PROVIDER=nope"); err == nil {
		t.Errorf("a bad configuration went to the background:\n%s", out)
	}
	_ = ln.Close()
	for name, env := range map[string]string{".hindsight/daemon.log": "", "other/d.log": "HINDSIGHT_API_DAEMON_LOG=" + filepath.Join(dir, "other", "d.log")} {
		if out, err := runMain(t, dir, "hindsight-api", []string{"--daemon", "--port", port}, noDatabase, env); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		// The child cannot reach its database: its log ends with that error.
		var log []byte
		for i := 0; !strings.Contains(string(log), "Error:"); i++ {
			if time.Sleep(50 * time.Millisecond); i == 600 {
				t.Fatalf("%s: %s", name, log)
			}
			log, _ = os.ReadFile(filepath.Join(dir, name))
		}
	}
}
