package proc

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

func TestProfile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("base.env", "# comment\nHSRUN_CLOCK=file\nA=1\nURL=${HSRUN_PROXY_URL}/v1\nB=x=y\n")
	write("child.env", "include base.env\n\nA=2\nC=3\n")
	p, err := LoadProfile(dir, "child")
	if err != nil {
		t.Fatal(err)
	}
	if p.Meta("CLOCK") != "file" {
		t.Errorf("meta = %q", p.Meta("CLOCK"))
	}
	env, err := p.Expand(map[string]string{"HSRUN_PROXY_URL": "http://h:1"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"A=2", "URL=http://h:1/v1", "B=x=y", "C=3"}
	if !slices.Equal(env, want) {
		t.Errorf("env = %q, want %q", env, want)
	}
	if got := p.ServerKeys(); !slices.Equal(got, []string{"A", "B", "C", "URL"}) {
		t.Errorf("keys = %q", got)
	}
	if _, err := p.Expand(nil); err == nil || !strings.Contains(err.Error(), "HSRUN_PROXY_URL") {
		t.Errorf("unset placeholder: %v", err)
	}
	write("bad.env", "not a pair\n")
	if _, err := LoadProfile(dir, "bad"); err == nil {
		t.Error("malformed line accepted")
	}
}

func TestRepoProfiles(t *testing.T) {
	vars := map[string]string{"HSRUN_PORT": "1", "HSRUN_DATABASE_URL": "postgresql://x", "HSRUN_PROXY_URL": "http://p", "HSRUN_FLASHRANK_CACHE": "/c"}
	for _, name := range []string{"exact", "exact-mock", "prod", "exact-retain", "exact-retain-mock"} {
		p, err := LoadProfile("../../../harness/profiles", name)
		if err != nil {
			t.Fatal(err)
		}
		env, err := p.Expand(vars)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		for _, kv := range env {
			k, v, _ := strings.Cut(kv, "=")
			m[k] = v
		}
		if m["TZ"] != "UTC" || m["PYTHONHASHSEED"] != "0" || m["HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL"] != "http://p/v1" {
			t.Errorf("%s: TZ/PYTHONHASHSEED/embeddings base URL wrong: %v", name, m)
		}
		wantClock := map[string]string{"exact": "file", "exact-mock": "file", "prod": "real", "exact-retain": "file", "exact-retain-mock": "file"}[name]
		if p.Meta("CLOCK") != wantClock {
			t.Errorf("%s: HSRUN_CLOCK = %q", name, p.Meta("CLOCK"))
		}
		if retain := strings.HasPrefix(name, "exact-retain"); retain != (m["HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION"] == "false") || retain != (p.Meta("SQL_LOG") == "all") {
			t.Errorf("%s: ENABLE_AUTO_CONSOLIDATION = %q, HSRUN_SQL_LOG = %q", name, m["HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION"], p.Meta("SQL_LOG"))
		}
		if wantMock := strings.HasSuffix(name, "-mock"); wantMock != (m["HINDSIGHT_API_LLM_PROVIDER"] == "mock") {
			t.Errorf("%s: LLM provider %q", name, m["HINDSIGHT_API_LLM_PROVIDER"])
		}
		if _, leaked := m["HSRUN_SQL_LOG"]; leaked {
			t.Errorf("%s: HSRUN_SQL_LOG reaches the server env", name)
		}
	}
}

func TestPreloadEnv(t *testing.T) {
	p := Preload{Lib: "/l/libfaketime", Shim: "/s/shim.dylib", ClockFile: "/c/clock.txt"}
	linux := p.Env("linux")
	if !slices.Contains(linux, "LD_PRELOAD=/l/libfaketime") || !slices.Contains(linux, "FAKETIME_TIMESTAMP_FILE=/c/clock.txt") ||
		!slices.Contains(linux, "FAKETIME_NO_CACHE=1") || !slices.Contains(linux, "FAKETIME_DONT_FAKE_MONOTONIC=1") ||
		!slices.Contains(linux, "NO_FAKE_STAT=1") {
		t.Errorf("linux env %q", linux)
	}
	darwin := p.Env("darwin")
	if !slices.Contains(darwin, "NO_FAKE_STAT=1") {
		t.Errorf("darwin env %q", darwin)
	}
	if !slices.Contains(darwin, "DYLD_INSERT_LIBRARIES=/l/libfaketime:/s/shim.dylib") || !slices.Contains(darwin, "DYLD_FORCE_FLAT_NAMESPACE=1") {
		t.Errorf("darwin env %q", darwin)
	}
}

func TestCheckDirectExec(t *testing.T) {
	pre := &Preload{Lib: "/l", Shim: "/s", ClockFile: "/c"}
	bad := []Spec{
		{Name: "rel", Path: "python"},
		{Name: "sh", Path: "/usr/local/bin/bash", Preload: pre},
		{Name: "env", Path: "/opt/x/env", Preload: pre},
		{Name: "pg_ctl", Path: "/opt/pg/bin/pg_ctl", Preload: pre},
		{Name: "uv", Path: "/opt/uv/uv", Preload: pre},
		{Name: "relclock", Path: "/opt/x/python", Preload: &Preload{Lib: "/l", Shim: "/s", ClockFile: "c"}},
	}
	if runtime.GOOS == "darwin" {
		bad = append(bad, Spec{Name: "sip", Path: "/usr/bin/python3", Preload: pre},
			Spec{Name: "noshim", Path: "/opt/x/python", Preload: &Preload{Lib: "/l", ClockFile: "/c"}})
	}
	for _, s := range bad {
		if err := s.Check(); err == nil {
			t.Errorf("%s: accepted", s.Name)
		}
	}
	if err := (Spec{Name: "ok", Path: "/opt/x/python", Preload: pre}).Check(); err != nil {
		t.Error(err)
	}
	if err := (Spec{Name: "real", Path: "/bin/sh"}).Check(); err != nil {
		t.Errorf("no preload: %v", err)
	}
}

// harnessPreload returns a preload for tests that need libfaketime and the reference Python.
func harnessPreload(t *testing.T) (*Preload, string) {
	t.Helper()
	root, _ := filepath.Abs("../../..")
	py := filepath.Join(root, ".venv-ref", "bin", "python")
	if _, err := os.Stat(py); err != nil {
		t.Skip("no .venv-ref (scripts/harness/setup-ref.sh)")
	}
	lib, err := FindFaketime(filepath.Join(root, "runs", "cache", "faketime"))
	if err != nil {
		t.Skip(err)
	}
	pre := &Preload{Lib: lib, ClockFile: filepath.Join(t.TempDir(), "clock.txt")}
	if runtime.GOOS == "darwin" {
		if pre.Shim, err = BuildDarwinShim(filepath.Join(root, "harness", "faketime", "darwin_condwait.c"), t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	return pre, py
}

// probe prints the faked wall clock and how long Event.wait(0.3) really took.
const probe = `import threading, time
t = time.time(); s = time.monotonic(); threading.Event().wait(0.3)
print(repr(t), round(time.monotonic() - s, 3))`

func runProbe(t *testing.T, pre *Preload, py string, sab Sabotage) (float64, float64) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "out")
	p, err := Start(Spec{Name: "probe", Path: py, Args: []string{"-I", "-c", probe}, Env: []string{"PATH=/usr/bin:/bin"},
		Preload: pre, LogPath: log, Sabotage: sab})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.Done():
	case <-time.After(60 * time.Second):
		t.Fatal("probe hung")
	}
	out, _ := os.ReadFile(log)
	f := strings.Fields(string(out))
	if len(f) != 2 {
		t.Fatalf("probe output %q", out)
	}
	ts, err1 := strconv.ParseFloat(f[0], 64)
	waited, err2 := strconv.ParseFloat(f[1], 64)
	if err1 != nil || err2 != nil {
		t.Fatalf("probe output %q", out)
	}
	return ts, waited
}

const threadProbe = `
import threading
from datetime import datetime, UTC
bad = []
def work():
    for _ in range(20000):
        if datetime.now(UTC).year != 2026 or datetime.now(UTC).month != 3:
            bad.append(1)
ts = [threading.Thread(target=work) for _ in range(8)]
[t.start() for t in ts]
[t.join() for t in ts]
print(len(bad))
`

// Threads reading the clock at once all read the frozen clock (H-73: the plain libfaketime leaked
// real time in about 15 of 160,000 reads).
func TestPythonThreadsStayOnTheFrozenClock(t *testing.T) {
	pre, py := harnessPreload(t)
	if err := clock.WriteFile(pre.ClockFile, time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "out")
	p, err := Start(Spec{Name: "threads", Path: py, Args: []string{"-I", "-c", threadProbe}, Env: []string{"PATH=/usr/bin:/bin"},
		Preload: pre, LogPath: log})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.Done():
	case <-time.After(120 * time.Second):
		t.Fatal("probe hung")
	}
	if out, _ := os.ReadFile(log); strings.TrimSpace(string(out)) != "0" {
		t.Errorf("real-time reads: %q", out)
	}
}

func TestPythonUnderPreload(t *testing.T) {
	pre, py := harnessPreload(t)
	t0 := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	if err := clock.WriteFile(pre.ClockFile, t0); err != nil {
		t.Fatal(err)
	}
	ts, waited := runProbe(t, pre, py, SabotageNone)
	if ts != float64(t0.Unix()) {
		t.Errorf("python time.time() = %v, want %v", ts, t0.Unix())
	}
	// Timed waits must still wait (on macOS this is the shim's job).
	if waited < 0.25 || waited > 5 {
		t.Errorf("Event.wait(0.3) took %vs", waited)
	}
	if err := clock.WriteFile(pre.ClockFile, t0.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if ts, _ := runProbe(t, pre, py, SabotageNone); ts != float64(t0.Add(24*time.Hour).Unix()) {
		t.Errorf("after advance: %v", ts)
	}
	// H2 negative: the platform's preload-defeating launch runs on the real clock.
	if ts, _ := runProbe(t, pre, py, DefaultSabotage()); ts == float64(t0.Add(24*time.Hour).Unix()) {
		t.Errorf("sabotage %s still faked", DefaultSabotage())
	}
}
