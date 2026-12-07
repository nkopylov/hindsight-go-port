//go:build integration

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
)

func buildFakeGo(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fakego")
	if b, err := exec.Command("go", "build", "-o", bin, "./testdata/fakego").CombinedOutput(); err != nil {
		t.Fatalf("build fakego: %v\n%s", err, b)
	}
	return bin
}

// Both sides on their own Postgres under the shared clock file; the command sees both URLs and both
// servers report the clock-file instant as their database's now().
func TestPairGoMode(t *testing.T) {
	bin := buildFakeGo(t)
	out := filepath.Join(t.TempDir(), "pair")
	check := `set -e
a=$(/usr/bin/curl -sf "$HSRUN_A_URL/health"); b=$(/usr/bin/curl -sf "$HSRUN_B_URL/health")
test "$a" = '{"status":"healthy","db_started":"2026-03-01T09:00:00Z"}'
test "$a" = "$b"
test "$HSRUN_A_KIND,$HSRUN_B_KIND" = go,go
test "$HSRUN_A_DATABASE_URL" != "$HSRUN_B_DATABASE_URL"
test "$HSRUN_T0" = "2026-03-01 09:00:00"`
	if err := pairCmd([]string{"--server", "go,go", "--go-bin", bin, "--out", out, "--", "/bin/sh", "-c", check}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "a-go", "pgdata")); !os.IsNotExist(err) {
		t.Errorf("pgdata kept without --keep-pgdata: %v", err)
	}
}

// --shared-db: side B runs on side A's Postgres (the split-proxy lists, P1.32); one pgdata only.
func TestPairSharedDB(t *testing.T) {
	bin := buildFakeGo(t)
	out := filepath.Join(t.TempDir(), "pair")
	check := `set -e
test -n "$HSRUN_A_DATABASE_URL"
test "$HSRUN_A_DATABASE_URL" = "$HSRUN_B_DATABASE_URL"
/usr/bin/curl -sf "$HSRUN_A_URL/health" >/dev/null; /usr/bin/curl -sf "$HSRUN_B_URL/health" >/dev/null`
	if err := pairCmd([]string{"--server", "go,go", "--go-bin", bin, "--out", out, "--shared-db", "--keep-pgdata",
		"--", "/bin/sh", "-c", check}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "a-go", "pgdata")); err != nil {
		t.Errorf("side A pgdata: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "b-go", "pgdata")); !os.IsNotExist(err) {
		t.Errorf("side B has its own pgdata: %v", err)
	}
}

// A Go server whose Date header is not the clock file is refused (gate H2 for the Go side).
func TestPairRefusesGoOffTheClock(t *testing.T) {
	bin := buildFakeGo(t)
	err := pairCmd([]string{"--server", "go,go", "--go-bin", bin, "--out", filepath.Join(t.TempDir(), "pair"),
		"--set", "FAKEGO_REAL_DATE=1", "--", "/usr/bin/true"})
	if err == nil || !strings.Contains(err.Error(), proc.ErrClockMismatch.Error()) {
		t.Fatalf("want a clock mismatch, got %v", err)
	}
}

// p1-ref is accepted; the same profile with a maintenance interval switched on is refused.
func TestMaintenanceProbe(t *testing.T) {
	tl, errs := findTools()
	if len(errs) > 0 {
		t.Skip(errs)
	}
	prof, err := proc.LoadProfile(filepath.Join(tl.Root, "harness", "profiles"), "p1-ref")
	if err != nil {
		t.Fatal(err)
	}
	if prof.Meta("MAINTENANCE") != "off" {
		t.Fatal("p1-ref does not declare HSRUN_MAINTENANCE=off")
	}
	env, err := prof.Expand(map[string]string{"HSRUN_PORT": "1", "HSRUN_DATABASE_URL": "postgresql://x@127.0.0.1:1/x",
		"HSRUN_PROXY_URL": "http://127.0.0.1:1", "HSRUN_FLASHRANK_CACHE": "/nonexistent"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := tl.checkMaintenanceOff(ctx, env, t.TempDir()); err != nil {
		t.Fatalf("p1-ref refused: %v", err)
	}
	for _, kv := range []string{"HINDSIGHT_API_RETENTION_SWEEP_INTERVAL_SECONDS=3600",
		"HINDSIGHT_API_CONSOLIDATION_RECONCILE_INTERVAL_SECONDS=1000000000"} {
		k, v, _ := strings.Cut(kv, "=")
		on := applyOverrides(append([]string(nil), env...), map[string]string{k: v})
		if err := tl.checkMaintenanceOff(ctx, on, t.TempDir()); err == nil || !strings.Contains(err.Error(), "refusing") {
			t.Errorf("%s: want a refusal, got %v", kv, err)
		}
	}
}
