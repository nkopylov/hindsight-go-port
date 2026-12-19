package pg0

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const fakePG0 = `#!/bin/sh
echo "$*" >> "$FAKE_DIR/log"
case "$1" in
info)
  if [ -f "$FAKE_DIR/info-fails" ]; then rm "$FAKE_DIR/info-fails"; echo "pg0 info failed" >&2; exit 1; fi
  if [ -f "$FAKE_DIR/state" ]; then cat "$FAKE_DIR/state"; else echo '{"name":"x","running":false}'; fi ;;
start)
  case "$(cat "$FAKE_DIR/mode")" in
  fail) echo "  boom  " >&2; exit 1 ;;
  silent) exit 3 ;;
  already)
    echo '{"name":"x","running":true,"uri":"postgresql://other@localhost:1/db","data_dir":"/d"}' > "$FAKE_DIR/state"
    echo "Error: Instance 'x' is already running" >&2; exit 1 ;;
  already-unknown)
    echo ok > "$FAKE_DIR/mode"; touch "$FAKE_DIR/info-fails"
    echo "Error: Instance 'x' is already running" >&2; exit 1 ;;
  nouri) echo '{"name":"x","running":true,"data_dir":"/d"}' > "$FAKE_DIR/state" ;;
  *) echo '{"name":"x","running":true,"uri":"postgresql://hindsight:hindsight@localhost:55499/hindsight","data_dir":"/d"}' > "$FAKE_DIR/state" ;;
  esac ;;
stop)
  if [ -f "$FAKE_DIR/state" ]; then rm "$FAKE_DIR/state"; else echo "Error: No running instance found" >&2; exit 1; fi ;;
esac
`

type fake struct {
	dir   string
	slept []time.Duration
}

func newFake(t *testing.T, mode string) *fake {
	t.Helper()
	f := &fake{dir: t.TempDir()}
	bin := filepath.Join(f.dir, "pg0")
	if err := os.WriteFile(bin, []byte(fakePG0), 0o755); err != nil {
		t.Fatal(err)
	}
	f.mode(t, mode)
	t.Setenv("PG0_EXECUTABLE", bin)
	t.Setenv("FAKE_DIR", f.dir)
	return f
}

func (f *fake) mode(t *testing.T, m string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, "mode"), []byte(m), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *fake) log(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.dir, "log"))
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func (f *fake) instance(name string) *Instance {
	return &Instance{Name: name, Username: DefaultUsername, Password: DefaultPassword, Database: DefaultDatabase,
		Sleep: func(_ context.Context, d time.Duration) error { f.slept = append(f.slept, d); return nil }}
}

func TestStartRetriesWithBackoff(t *testing.T) {
	f := newFake(t, "fail")
	_, err := f.instance("x").Start(context.Background())
	if err == nil || err.Error() != "Failed to start embedded PostgreSQL after 5 attempts. Last error: boom" {
		t.Fatalf("err %v", err)
	}
	if want := []time.Duration{4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second}; !slices.Equal(f.slept, want) {
		t.Errorf("slept %v, want %v", f.slept, want)
	}
	f.mode(t, "silent")
	f.slept = nil
	if _, err := f.instance("x").Start(context.Background()); err == nil || !strings.HasSuffix(err.Error(), "Last error: pg0 command failed with code 3") {
		t.Errorf("silent failure: %v", err)
	}
	f.mode(t, "nouri")
	if _, err := f.instance("x").Start(context.Background()); err == nil || !strings.HasSuffix(err.Error(), "Last error: pg0 reported a start but returned no connection URI") {
		t.Errorf("no uri: %v", err)
	}
}

func TestStartUsesInstanceAlreadyRunning(t *testing.T) {
	f := newFake(t, "already")
	uri, err := f.instance("x").Start(context.Background())
	if err != nil || uri != "postgresql://other@localhost:1/db" || len(f.slept) != 0 {
		t.Fatalf("uri %q, err %v, slept %v", uri, err, f.slept)
	}
}

// A status check that fails after "already running" does not fail the start: the normal retry runs.
func TestStartAlreadyRunningWithFailingStatusCheckRetries(t *testing.T) {
	f := newFake(t, "already-unknown")
	uri, err := f.instance("x").Start(context.Background())
	if err != nil || uri != "postgresql://hindsight:hindsight@localhost:55499/hindsight" {
		t.Fatalf("uri %q, err %v", uri, err)
	}
	starts := slices.DeleteFunc(f.log(t), func(l string) bool { return !strings.HasPrefix(l, "start ") })
	if len(starts) != 2 || !slices.Equal(f.slept, []time.Duration{4 * time.Second}) {
		t.Fatalf("starts %q, slept %v", starts, f.slept)
	}
}

// Resolve starts a stopped instance with the URL's settings and reports it as started; an
// instance that already runs is used and not reported, so shutdown leaves it alone.
func TestResolve(t *testing.T) {
	f := newFake(t, "ok")
	ctx := context.Background()
	uri, started, err := Resolve(ctx, "pg0://hs-go-test:55499?max_connections=300&shared_buffers=64MB")
	if err != nil || uri != "postgresql://hindsight:hindsight@localhost:55499/hindsight" || started == nil {
		t.Fatalf("uri %q, started %v, err %v", uri, started, err)
	}
	wantLog := []string{
		"info --name hs-go-test -o json",
		"info --name hs-go-test -o json",
		"info --name hs-go-test -o json",
		"start --name hs-go-test --username hindsight --password hindsight --database hindsight --port 55499 -c max_connections=300 -c shared_buffers=64MB",
		"info --name hs-go-test -o json",
	}
	if got := f.log(t); !slices.Equal(got, wantLog) {
		t.Errorf("pg0 calls\n%q\nwant\n%q", got, wantLog)
	}
	uri, again, err := Resolve(ctx, "pg0://u:@hs-go-test")
	if err != nil || again != nil || uri == "" {
		t.Fatalf("second resolve: uri %q, started %v, err %v", uri, again, err)
	}
	if err := started.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := started.Stop(ctx); err != nil {
		t.Errorf("stopping a stopped instance: %v", err)
	}
	if u, s, err := Resolve(ctx, "postgresql://h/db"); u != "postgresql://h/db" || s != nil || err != nil {
		t.Errorf("plain URL: %q %v %v", u, s, err)
	}
}

func TestExecutable(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "pg0")
	if err := os.WriteFile(plain, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for env, want := range map[string]string{
		"pg0": "PG0_EXECUTABLE must be an absolute path to an existing pg0 executable",
		dir:   "PG0_EXECUTABLE must be an absolute path to an existing pg0 executable",
		plain: "PG0_EXECUTABLE is not executable",
		"":    "PG0_EXECUTABLE must be an absolute path to an existing pg0 executable",
	} {
		t.Setenv("PG0_EXECUTABLE", env)
		if _, err := Executable(); err == nil || err.Error() != want {
			t.Errorf("PG0_EXECUTABLE=%q: %v", env, err)
		}
	}
	t.Setenv("PG0_EXECUTABLE", plain)
	in := &Instance{Name: "x"}
	if in.IsRunning(context.Background()) {
		t.Error("running without a binary")
	}
	if err := in.Stop(context.Background()); err == nil || err.Error() != "Failed to stop PostgreSQL: PG0_EXECUTABLE is not executable" {
		t.Errorf("stop: %v", err)
	}
}

// Watch closes its channel when the postmaster that "pg0 info" names exits, and not before;
// an instance without a pid cannot be watched.
func TestWatch(t *testing.T) {
	f := newFake(t, "ok")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in := f.instance("x")
	if _, err := in.Watch(ctx, 10*time.Millisecond); err == nil {
		t.Error("watching a stopped instance")
	}
	post := exec.Command("sleep", "60")
	if err := post.Start(); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"name":"x","running":true,"pid":%d,"uri":"postgresql://h/db"}`, post.Process.Pid)
	if err := os.WriteFile(filepath.Join(f.dir, "state"), []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}
	lost, err := in.Watch(ctx, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-lost:
		t.Fatal("lost while the postmaster runs")
	case <-time.After(100 * time.Millisecond):
	}
	_ = post.Process.Kill()
	_ = post.Wait()
	select {
	case <-lost:
	case <-time.After(5 * time.Second):
		t.Fatal("the exit of the postmaster was not seen")
	}

	other := exec.Command("sleep", "60")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Process.Kill(); _ = other.Wait() }()
	state = fmt.Sprintf(`{"name":"x","running":true,"pid":%d,"uri":"postgresql://h/db"}`, other.Process.Pid)
	if err := os.WriteFile(filepath.Join(f.dir, "state"), []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}
	wctx, wcancel := context.WithCancel(ctx)
	lost, err = in.Watch(wctx, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	wcancel()
	select {
	case <-lost:
		t.Fatal("a cancelled watch reported a loss")
	case <-time.After(100 * time.Millisecond):
	}
}
