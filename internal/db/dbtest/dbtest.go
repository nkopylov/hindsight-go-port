// Package dbtest gives integration tests a Postgres: HS_PG_URL, or a temporary pg0 18.7 cluster
// with the harness's exact configuration.
package dbtest

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
)

// RepoRoot is the repository root.
func RepoRoot() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..")
}

// URL is a database URL for the test; a temporary cluster is stopped at cleanup.
func URL(t testing.TB) string {
	t.Helper()
	if u := os.Getenv("HS_PG_URL"); u != "" {
		return u
	}
	bin, err := pgctl.FindBinDir()
	if err != nil {
		t.Skip(err)
	}
	port, err := pgctl.FreePort()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cfg := pgctl.Config{BinDir: bin, DataDir: filepath.Join(dir, "data"), Port: port, LogPath: filepath.Join(dir, "postgres.log"),
		ConfFile: filepath.Join(RepoRoot(), "harness", "pg", "postgresql.exact.conf")}
	ctx := context.Background()
	if err := pgctl.Initdb(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	s, err := pgctl.Start(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop() })
	return s.DatabaseURL()
}
