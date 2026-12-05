//go:build integration

package pg0

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
)

// pg0://hs-go-test:55499 starts a real instance (the reference venv's pg0 0.18.1 binary unless
// PG0_EXECUTABLE is set), accepts connections, is used as is while running, and stops.
func TestRealInstance(t *testing.T) {
	if os.Getenv("PG0_EXECUTABLE") == "" {
		bin := filepath.Join(dbtest.RepoRoot(), ".venv-ref", "lib", "python3.12", "site-packages", "pg0", "bin", "pg0")
		if _, err := os.Stat(bin); err != nil {
			t.Skip("no pg0 binary: set PG0_EXECUTABLE")
		}
		abs, err := filepath.Abs(bin)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("PG0_EXECUTABLE", abs)
	}
	bin, err := Executable()
	if err != nil {
		t.Fatal(err)
	}
	drop := func() { _ = exec.Command(bin, "drop", "--name", "hs-go-test", "--force").Run() }
	drop()
	t.Cleanup(drop)

	ctx := context.Background()
	uri, started, err := Resolve(ctx, "pg0://hs-go-test:55499")
	if err != nil {
		t.Fatal(err)
	}
	if started == nil {
		t.Fatal("a stopped instance was not reported as started")
	}
	conn, err := pgx.Connect(ctx, uri)
	if err != nil {
		t.Fatal(err)
	}
	var port int
	if err := conn.QueryRow(ctx, "SELECT current_setting('port')::int").Scan(&port); err != nil || port != 55499 {
		t.Errorf("port %d, %v", port, err)
	}
	_ = conn.Close(ctx)

	again, second, err := Resolve(ctx, "pg0://hs-go-test:55499")
	if err != nil || second != nil || again != uri {
		t.Errorf("running instance: uri %q, started %v, err %v", again, second, err)
	}
	if err := started.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if started.IsRunning(ctx) {
		t.Error("still running after Stop")
	}
	if err := started.Stop(ctx); err != nil {
		t.Errorf("second Stop: %v", err)
	}
}
