package pgctl

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
)

func TestClusterOnHarnessClock(t *testing.T) {
	bin, err := FindBinDir()
	if err != nil {
		t.Skip(err)
	}
	root, _ := filepath.Abs("../../..")
	lib, err := proc.FindFaketime(filepath.Join(root, "runs", "cache", "faketime"))
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	pre := &proc.Preload{Lib: lib, ClockFile: filepath.Join(dir, "clock.txt")}
	if runtime.GOOS == "darwin" {
		if pre.Shim, err = proc.BuildDarwinShim(filepath.Join(root, "harness", "faketime", "darwin_condwait.c"), dir); err != nil {
			t.Fatal(err)
		}
	}
	t0 := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	if err := clock.WriteFile(pre.ClockFile, t0); err != nil {
		t.Fatal(err)
	}
	port, err := FreePort()
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{BinDir: bin, DataDir: filepath.Join(dir, "data"), ConfFile: filepath.Join(root, "harness", "pg", "postgresql.exact.conf"),
		Port: port, LogPath: filepath.Join(dir, "pg.log"), Preload: pre}
	ctx := context.Background()
	if err := Initdb(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	srv, err := Start(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, srv.DatabaseURL())
	if err != nil {
		t.Fatal(err)
	}
	settings := map[string]string{
		"TimeZone": "UTC", "autovacuum": "off", "synchronize_seqscans": "off", "max_parallel_workers_per_gather": "0",
		"jit": "off", "statement_timeout": "0", "fsync": "off", "server_encoding": "UTF8", "shared_buffers": "256MB", "work_mem": "64MB",
	}
	for name, want := range settings {
		var got string
		if err := conn.QueryRow(ctx, "SELECT current_setting($1)", name).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	var collate string
	if err := conn.QueryRow(ctx, "SELECT datcollate FROM pg_database WHERE datname = current_database()").Scan(&collate); err != nil || collate != "en_US.UTF-8" {
		t.Errorf("datcollate = %q, %v", collate, err)
	}
	var created time.Time
	for _, q := range []string{"CREATE TABLE x (at timestamptz DEFAULT now())", "INSERT INTO x DEFAULT VALUES"} {
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.QueryRow(ctx, "SELECT at FROM x").Scan(&created); err != nil {
		t.Fatal(err)
	}
	if !created.Equal(t0) {
		t.Errorf("DEFAULT now() = %v, want %v", created, t0)
	}
	t1 := t0.Add(24 * time.Hour)
	if err := clock.WriteFile(pre.ClockFile, t1); err != nil {
		t.Fatal(err)
	}
	var now time.Time
	if err := conn.QueryRow(ctx, "SELECT now()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	if !now.Equal(t1) {
		t.Errorf("pooled backend after advance: now() = %v, want %v", now, t1)
	}
	_ = conn.Close(ctx)
	if err := srv.Stop(); err != nil {
		t.Fatal(err)
	}

	bad := cfg
	bad.Sabotage = proc.DefaultSabotage()
	if srv, err := Start(ctx, bad); !errors.Is(err, proc.ErrClockMismatch) {
		if srv != nil {
			_ = srv.Stop()
		}
		t.Fatalf("sabotage %s: err = %v, want ErrClockMismatch", bad.Sabotage, err)
	}
}
