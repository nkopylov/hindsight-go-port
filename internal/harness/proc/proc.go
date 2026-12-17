// Package proc starts harness children by direct exec under libfaketime (14 §6.1-6.2): on macOS a
// /bin/sh, env, pg_ctl or uv in the exec chain makes SIP strip DYLD_* and the child runs on real time.
package proc

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Preload makes a child read the harness clock file through libfaketime.
type Preload struct {
	Lib       string // libfaketime shared library
	Shim      string // macOS only: BuildDarwinShim output, inserted after Lib
	ClockFile string // absolute path of the clock file
}

// FindFaketime locates libfaketime: $HSRUN_FAKETIME_LIB, then the thread-safe build that
// scripts/harness/build-faketime.sh puts in cacheDir, then the Homebrew / Debian locations. Only the
// thread-safe ("MT") library is deterministic: the plain one lets a thread read real time (P0.27).
func FindFaketime(cacheDir string) (string, error) {
	if p := os.Getenv("HSRUN_FAKETIME_LIB"); p != "" {
		return p, nil
	}
	var cands []string
	if runtime.GOOS == "darwin" {
		cands = []string{filepath.Join(cacheDir, "libfaketimeMT.1.dylib"),
			"/opt/homebrew/lib/faketime/libfaketime.1.dylib", "/usr/local/lib/faketime/libfaketime.1.dylib"}
	} else {
		cands = []string{
			filepath.Join(cacheDir, "libfaketimeMT.so.1"),
			"/usr/lib/x86_64-linux-gnu/faketime/libfaketimeMT.so.1",
			"/usr/lib/aarch64-linux-gnu/faketime/libfaketimeMT.so.1",
			"/usr/local/lib/faketime/libfaketimeMT.so.1",
			"/usr/lib/x86_64-linux-gnu/faketime/libfaketime.so.1",
			"/usr/lib/aarch64-linux-gnu/faketime/libfaketime.so.1",
			"/usr/lib/faketime/libfaketime.so.1",
			"/usr/local/lib/faketime/libfaketime.so.1",
		}
	}
	for _, c := range cands {
		if _, err := os.Stat(c); err == nil {
			return c, nil
		}
	}
	return "", fmt.Errorf("libfaketime not found (set HSRUN_FAKETIME_LIB); looked in %s", strings.Join(cands, ", "))
}

// Env returns the preload variables for goos.
func (p Preload) Env(goos string) []string {
	env := []string{
		"FAKETIME_TIMESTAMP_FILE=" + p.ClockFile,
		"FAKETIME_NO_CACHE=1",
		"FAKETIME_DONT_FAKE_MONOTONIC=1",
		// Real file times: on Linux a faked mtime makes Python treat every .pyc as stale (H-71).
		"NO_FAKE_STAT=1",
		"TZ=UTC",
	}
	if goos != "darwin" {
		return append(env, "LD_PRELOAD="+p.Lib)
	}
	libs := p.Lib
	if p.Shim != "" && p.Lib != "" {
		libs += ":" + p.Shim
	}
	return append(env, "DYLD_INSERT_LIBRARIES="+libs, "DYLD_FORCE_FLAT_NAMESPACE=1")
}

// BuildDarwinShim compiles harness/faketime/darwin_condwait.c into outDir when the source is newer.
func BuildDarwinShim(src, outDir string) (string, error) {
	out := filepath.Join(outDir, "libhscondwait.dylib")
	si, err := os.Stat(src)
	if err != nil {
		return "", err
	}
	if oi, err := os.Stat(out); err == nil && !oi.ModTime().Before(si.ModTime()) {
		return out, nil
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", err
	}
	if b, err := exec.Command("cc", "-dynamiclib", "-O2", "-Wall", "-Werror", "-o", out, src).CombinedOutput(); err != nil {
		return "", fmt.Errorf("build %s: %w\n%s", src, err, b)
	}
	return out, nil
}

// PreloadVar is the loader variable that injects a library on goos.
func PreloadVar(goos string) string {
	if goos == "darwin" {
		return "DYLD_INSERT_LIBRARIES"
	}
	return "LD_PRELOAD"
}

// Sabotage deliberately breaks the preload; only the H2 negative check uses it.
type Sabotage string

const (
	SabotageNone         Sabotage = ""
	SabotageShell        Sabotage = "shell"         // exec through /bin/sh -c (macOS SIP strips DYLD_*)
	SabotageEmptyPreload Sabotage = "empty-preload" // preload variable set to an empty path
)

// DefaultSabotage is the breakage that defeats the preload on this platform: the shell on macOS,
// an empty preload path on Linux (where the shell keeps LD_PRELOAD).
func DefaultSabotage() Sabotage {
	if runtime.GOOS == "darwin" {
		return SabotageShell
	}
	return SabotageEmptyPreload
}

// Spec describes one child process. Env is the complete environment: nothing is inherited.
type Spec struct {
	Name     string
	Path     string // absolute path, exec'd directly
	Args     []string
	Env      []string
	Dir      string
	Preload  *Preload // nil: real clock
	LogPath  string   // stdout+stderr; empty discards
	Sabotage Sabotage
	Stdin    io.Reader // nil: none
	Stdout   io.Writer // nil: LogPath
}

var indirectLaunchers = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "env": true, "pg_ctl": true, "uv": true, "uvx": true,
}

// sipProtected reports paths whose binaries drop DYLD_* on macOS.
func sipProtected(path string) bool {
	for _, d := range []string{"/bin/", "/sbin/", "/usr/bin/", "/usr/sbin/", "/usr/libexec/", "/System/"} {
		if strings.HasPrefix(path, d) {
			return true
		}
	}
	return false
}

// Check enforces the direct-exec rule for a preloaded spec.
func (s Spec) Check() error {
	if !filepath.IsAbs(s.Path) {
		return fmt.Errorf("%s: executable path %q is not absolute", s.Name, s.Path)
	}
	if s.Preload == nil {
		return nil
	}
	if indirectLaunchers[filepath.Base(s.Path)] {
		return fmt.Errorf("%s: %s would launch the target indirectly; exec it directly", s.Name, s.Path)
	}
	if runtime.GOOS == "darwin" && sipProtected(s.Path) {
		return fmt.Errorf("%s: %s is SIP-protected; DYLD_* would be stripped", s.Name, s.Path)
	}
	if s.Preload.Lib == "" || !filepath.IsAbs(s.Preload.ClockFile) {
		return fmt.Errorf("%s: preload needs a library and an absolute clock file", s.Name)
	}
	if runtime.GOOS == "darwin" && s.Preload.Shim == "" {
		return fmt.Errorf("%s: macOS preload needs the timed-wait shim (BuildDarwinShim)", s.Name)
	}
	return nil
}

// Process is a running child in its own process group.
type Process struct {
	Name string
	cmd  *exec.Cmd
	done chan struct{}
	err  error
	log  *os.File
}

// Start launches the spec.
func Start(s Spec) (*Process, error) {
	if err := s.Check(); err != nil {
		return nil, err
	}
	path, args := s.Path, s.Args
	env := slices.Clone(s.Env)
	if s.Preload != nil {
		pre := *s.Preload
		if s.Sabotage == SabotageEmptyPreload {
			pre.Lib = ""
		}
		env = append(env, pre.Env(runtime.GOOS)...)
	}
	if s.Sabotage == SabotageShell {
		args = append([]string{"-c", `exec "$0" "$@"`, path}, args...)
		path = "/bin/sh"
	}
	cmd := exec.Command(path, args...)
	cmd.Env = env
	cmd.Dir = s.Dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p := &Process{Name: s.Name, cmd: cmd, done: make(chan struct{})}
	if s.LogPath != "" {
		f, err := os.OpenFile(s.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, err
		}
		p.log = f
		cmd.Stdout, cmd.Stderr = f, f
	}
	if s.Stdin != nil {
		cmd.Stdin = s.Stdin
	}
	if s.Stdout != nil {
		cmd.Stdout = s.Stdout
	}
	if err := cmd.Start(); err != nil {
		p.closeLog()
		return nil, fmt.Errorf("%s: %w", s.Name, err)
	}
	go func() {
		p.err = cmd.Wait()
		p.closeLog()
		close(p.done)
	}()
	return p, nil
}

func (p *Process) closeLog() {
	if p.log != nil {
		_ = p.log.Close()
	}
}

// Pid returns the child's pid.
func (p *Process) Pid() int { return p.cmd.Process.Pid }

// Done is closed when the child exits.
func (p *Process) Done() <-chan struct{} { return p.done }

// ExitErr returns the wait error after Done; nil while running or after a clean exit.
func (p *Process) ExitErr() error {
	select {
	case <-p.done:
		if p.err == nil {
			return fmt.Errorf("%s exited", p.Name)
		}
		return fmt.Errorf("%s exited: %w", p.Name, p.err)
	default:
		return nil
	}
}

// Stop sends sig to the process group, waits up to grace, then kills the group.
func (p *Process) Stop(sig syscall.Signal, grace time.Duration) error {
	select {
	case <-p.done:
		return nil
	default:
	}
	pgid := p.cmd.Process.Pid
	if err := syscall.Kill(-pgid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	select {
	case <-p.done:
		return nil
	case <-time.After(grace):
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	<-p.done
	return fmt.Errorf("%s: killed after %s", p.Name, grace)
}
