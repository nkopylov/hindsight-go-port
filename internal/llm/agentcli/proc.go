// Package agentcli is the providers that use a subscription through its vendor's program: claude-code,
// cursor, antigravity and github-copilot. Each runs the program as a child process in directories of its
// own, so that the operator's settings, hooks and files stay out of the calls.
package agentcli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// exitGrace is how long a program may take to end by itself, or its output to close after it ended.
const exitGrace = 5 * time.Second

var children struct {
	sync.Mutex
	running map[*exec.Cmd]bool
	stop    []func()
}

// start starts cmd in a process group of its own; reap must follow.
func start(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	children.Lock()
	defer children.Unlock()
	if err := cmd.Start(); err != nil {
		return err
	}
	if children.running == nil {
		children.running = map[*exec.Cmd]bool{}
	}
	children.running[cmd] = true
	return nil
}

func reap(cmd *exec.Cmd) error {
	err := cmd.Wait()
	children.Lock()
	delete(children.running, cmd)
	children.Unlock()
	if errors.Is(err, exec.ErrWaitDelay) {
		_ = killGroup(cmd)
		err = nil
	}
	return err
}

// killGroup kills the program and everything it started.
func killGroup(cmd *exec.Cmd) error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

// command is a program that dies with ctx, along with what it started.
func command(ctx context.Context, argv []string, dir string, env []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, env
	cmd.Cancel = func() error { return killGroup(cmd) }
	cmd.WaitDelay = exitGrace
	return cmd
}

type output struct {
	stdout, stderr string
	// code is the exit status, minus the signal number for a killed program.
	code int
}

// run runs a program to its end with input on its stdin.
func run(ctx context.Context, argv []string, dir string, env []string, input string) (output, error) {
	cmd := command(ctx, argv, dir, env)
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(input), &stdout, &stderr
	if err := start(cmd); err != nil {
		return output{}, err
	}
	err := reap(cmd)
	if ctx.Err() != nil {
		return output{}, ctx.Err()
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return output{}, err
	}
	return output{stdout: text(stdout.Bytes()), stderr: text(stderr.Bytes()), code: exitCode(cmd)}, nil
}

func text(b []byte) string { return strings.ToValidUTF8(string(b), "\uFFFD") }

func exitCode(cmd *exec.Cmd) int {
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return -int(ws.Signal())
	}
	return cmd.ProcessState.ExitCode()
}

// environ is the server's environment with set's variables ("NAME=value") and without those of unset.
func environ(set []string, unset ...string) []string {
	name := func(kv string) string { n, _, _ := strings.Cut(kv, "="); return n }
	for _, kv := range set {
		unset = append(unset, name(kv))
	}
	return append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return slices.Contains(unset, name(kv)) }), set...)
}

// scratch is a temporary directory of the process, made on first use and again when a cleaner of the
// temporary directory took it. file (optional) is written into it.
type scratch struct {
	prefix, file, content string

	mu   sync.Mutex
	path string
}

func (s *scratch) dir() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path != "" {
		if _, err := os.Stat(filepath.Join(s.path, s.file)); err == nil {
			return s.path, nil
		}
	}
	dir, err := os.MkdirTemp("", s.prefix)
	if err != nil {
		return "", err
	}
	atShutdown(func() { _ = os.RemoveAll(dir) })
	if s.file != "" {
		if err := os.WriteFile(filepath.Join(dir, s.file), []byte(s.content), 0o600); err != nil {
			return "", err
		}
	}
	s.path = dir
	return dir, nil
}

func atShutdown(f func()) {
	children.Lock()
	defer children.Unlock()
	children.stop = append(children.stop, f)
}

// Kill kills the programs that still run, for an exit that cannot wait.
func Kill() {
	children.Lock()
	defer children.Unlock()
	for cmd := range children.running {
		_ = killGroup(cmd)
	}
}

// Shutdown ends the programs that still run and removes the temporary directories.
func Shutdown() {
	stopCopilot()
	Kill()
	children.Lock()
	stop := children.stop
	children.stop = nil
	children.Unlock()
	for _, f := range stop {
		f()
	}
}
