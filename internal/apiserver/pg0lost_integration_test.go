//go:build integration

package apiserver

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pg0"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
)

// A server that started its pg0 instance exits with exitPg0Lost when the postmaster is killed,
// after its normal shutdown; a supervisor's restart then starts the instance again.
func TestServerExitsWhenItsPg0Dies(t *testing.T) {
	bin := filepath.Join(dbtest.RepoRoot(), ".venv-ref", "lib", "python3.12", "site-packages", "pg0", "bin", "pg0")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("no pg0 binary in .venv-ref")
	}
	const name = "hs-go-lost"
	drop := func() { _ = exec.Command(bin, "drop", "--name", name, "--force").Run() }
	drop()
	t.Cleanup(drop)
	port, err := pgctl.FreePort()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "--host", "127.0.0.1", "--port", fmt.Sprint(port))
	cmd.Env = append(workerEnv("pg0://"+name+":55496"), "PG0_EXECUTABLE="+bin, runMainEnv+"=1")
	out := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { _ = cmd.Wait(); done <- cmd.ProcessState.ExitCode() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	url := fmt.Sprintf("http://127.0.0.1:%d/health", port)
	for deadline := time.Now().Add(120 * time.Second); ; {
		if r, err := http.Get(url); err == nil {
			_ = r.Body.Close()
			if r.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("not healthy:\n%s", out.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Setenv("PG0_EXECUTABLE", bin)
	info, err := (&pg0.Instance{Name: name}).Info(context.Background())
	if err != nil || info.PID == nil {
		t.Fatalf("info %+v %v", info, err)
	}
	if err := syscall.Kill(*info.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != exitPg0Lost {
			t.Errorf("exit %d, want %d:\n%s", code, exitPg0Lost, out.String())
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("still running 60 s after the postmaster died:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "Embedded PostgreSQL (name: "+name+") is no longer running; shutting down") {
		t.Errorf("no log line:\n%s", out.String())
	}
}
