// Package pg0 runs the embedded PostgreSQL of pg0 URLs by exec'ing the pg0 CLI
// (start / info / stop), the way the server's embedded-database support does.
package pg0

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/dburl"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// Defaults for credentials and database when a pg0 URL names none.
const (
	DefaultUsername = "hindsight"
	DefaultPassword = "hindsight"
	DefaultDatabase = "hindsight"
)

// Errors of the CLI, classified by its stderr.
var (
	ErrNotFound       = errors.New("pg0 binary not found")
	ErrAlreadyRunning = errors.New("pg0: instance already running")
	ErrNotRunning     = errors.New("pg0: instance not running")
)

// CLIError is a failed pg0 command; Kind is ErrAlreadyRunning, ErrNotRunning or nil.
type CLIError struct {
	Msg  string
	Kind error
}

func (e *CLIError) Error() string { return e.Msg }
func (e *CLIError) Unwrap() error { return e.Kind }

// StartError is a start that failed every attempt.
type StartError struct{ Msg string }

func (e *StartError) Error() string { return e.Msg }

// StopError is a stop the CLI could not carry out.
type StopError struct {
	Msg string
	Err error
}

func (e *StopError) Error() string { return e.Msg }
func (e *StopError) Unwrap() error { return e.Err }

type notFoundError struct{ msg string }

func (e *notFoundError) Error() string { return e.msg }
func (e *notFoundError) Unwrap() error { return ErrNotFound }

// Info is the output of "pg0 info -o json".
type Info struct {
	Name     string  `json:"name"`
	Running  bool    `json:"running"`
	PID      *int    `json:"pid"`
	Port     *int    `json:"port"`
	Version  *string `json:"version"`
	Username *string `json:"username"`
	Database *string `json:"database"`
	DataDir  *string `json:"data_dir"`
	URI      *string `json:"uri"`
}

// Instance is one named embedded PostgreSQL.
type Instance struct {
	Name     string
	Port     *int // nil: pg0 picks one
	Username string
	Password string
	Database string
	Config   [][2]string // postgresql.conf settings, passed as -c k=v

	// Sleep waits between start attempts; nil sleeps for real.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Executable finds the pg0 binary: PG0_EXECUTABLE (an absolute path to an executable file),
// then $PATH, then ~/.local/bin/pg0.
func Executable() (string, error) {
	if configured, ok := os.LookupEnv("PG0_EXECUTABLE"); ok {
		st, err := os.Stat(configured)
		if !filepath.IsAbs(configured) || err != nil || !st.Mode().IsRegular() {
			return "", &notFoundError{"PG0_EXECUTABLE must be an absolute path to an existing pg0 executable"}
		}
		if syscall.Access(configured, 0x1) != nil {
			return "", &notFoundError{"PG0_EXECUTABLE is not executable"}
		}
		return configured, nil
	}
	if p, err := exec.LookPath("pg0"); err == nil {
		return p, nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		p := filepath.Join(home, ".local", "bin", "pg0")
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", &notFoundError{"pg0 binary not found. Install it with:\n" +
		"  curl -fsSL https://raw.githubusercontent.com/vectorize-io/pg0/main/install.sh | bash\n" +
		"Or download from: https://github.com/vectorize-io/pg0/releases"}
}

// run execs pg0. Output goes through files, not pipes: the postgres that "pg0 start" spawns
// inherits them and would hold a pipe open forever.
func run(ctx context.Context, check bool, args ...string) (string, error) {
	bin, err := Executable()
	if err != nil {
		return "", err
	}
	outF, err := os.CreateTemp("", "pg0-out-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = outF.Close(); _ = os.Remove(outF.Name()) }()
	errF, err := os.CreateTemp("", "pg0-err-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = errF.Close(); _ = os.Remove(errF.Name()) }()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdout, cmd.Stderr = outF, errF
	runErr := cmd.Run()
	var exitErr *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exitErr) {
		if errors.Is(runErr, exec.ErrNotFound) || errors.Is(runErr, os.ErrNotExist) {
			return "", &notFoundError{"pg0 binary not found"}
		}
		return "", runErr
	}
	stdout, err := os.ReadFile(outF.Name())
	if err != nil {
		return "", err
	}
	stderrB, err := os.ReadFile(errF.Name())
	if err != nil {
		return "", err
	}
	if check && runErr != nil {
		stderr := pyfmt.Strip(string(stderrB))
		low := pyfmt.Lower(stderr)
		switch {
		case strings.Contains(low, "already running"):
			return "", &CLIError{Msg: stderr, Kind: ErrAlreadyRunning}
		case strings.Contains(low, "no running instance") || strings.Contains(low, "not running"):
			return "", &CLIError{Msg: stderr, Kind: ErrNotRunning}
		case stderr == "":
			return "", &CLIError{Msg: fmt.Sprintf("pg0 command failed with code %d", exitErr.ExitCode())}
		default:
			return "", &CLIError{Msg: stderr}
		}
	}
	return string(stdout), nil
}

// Info reports the instance's state.
func (in *Instance) Info(ctx context.Context) (Info, error) {
	out, err := run(ctx, false, "info", "--name", in.Name, "-o", "json")
	if err != nil {
		return Info{}, err
	}
	info := Info{Name: "default"}
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		return Info{}, err
	}
	return info, nil
}

func (in *Instance) startOnce(ctx context.Context) (Info, error) {
	args := []string{"start", "--name", in.Name, "--username", in.Username, "--password", in.Password, "--database", in.Database}
	if in.Port != nil {
		args = append(args, "--port", strconv.Itoa(*in.Port))
	}
	for _, kv := range in.Config {
		args = append(args, "-c", kv[0]+"="+kv[1])
	}
	if _, err := run(ctx, true, args...); err != nil {
		return Info{}, err
	}
	return in.Info(ctx)
}

// Start starts the instance, retrying 5 times with backoff 4 s × 2; an instance another
// process already started is used as is. It returns the connection URI.
func (in *Instance) Start(ctx context.Context) (string, error) {
	const maxRetries, retryDelay = 5, 4 * time.Second
	port := "port=auto"
	if in.Port != nil {
		port = fmt.Sprintf("port=%d", *in.Port)
	}
	slog.Info(fmt.Sprintf("Starting embedded PostgreSQL (name=%s, %s)...", in.Name, port))
	isNew := false
	if info, err := in.Info(ctx); err == nil {
		isNew = info.DataDir == nil
	}
	var lastErr string
	for attempt := 1; attempt <= maxRetries; attempt++ {
		info, err := in.startOnce(ctx)
		if err == nil && (info.URI == nil || *info.URI == "") {
			err = errors.New("pg0 reported a start but returned no connection URI")
		}
		if err == nil {
			slog.Info("PostgreSQL started: " + *info.URI)
			if isNew {
				slog.Warn(fmt.Sprintf("Created a NEW, EMPTY embedded PostgreSQL instance '%s'. If you meant to use an existing database, set HINDSIGHT_API_DATABASE_URL (or HINDSIGHT_EMBED_API_DATABASE_URL for hindsight-embed) and restart.", in.Name))
			}
			return *info.URI, nil
		}
		lastErr = err.Error()
		if strings.Contains(pyfmt.Lower(lastErr), "already running") {
			if running, ierr := in.Info(ctx); ierr == nil && running.Running && running.URI != nil && *running.URI != "" {
				slog.Info("PostgreSQL already running: " + *running.URI)
				return *running.URI, nil
			}
		}
		slog.Debug(fmt.Sprintf("pg0 start attempt %d/%d failed: %s", attempt, maxRetries, lastErr))
		if attempt < maxRetries {
			if err := in.sleep(ctx, retryDelay*time.Duration(1<<(attempt-1))); err != nil {
				return "", err
			}
		}
	}
	return "", &StartError{Msg: fmt.Sprintf("Failed to start embedded PostgreSQL after %d attempts. Last error: %s", maxRetries, lastErr)}
}

func (in *Instance) sleep(ctx context.Context, d time.Duration) error {
	if in.Sleep != nil {
		return in.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Stop stops the instance; an instance that is not running is not an error.
func (in *Instance) Stop(ctx context.Context) error {
	slog.Info(fmt.Sprintf("Stopping embedded PostgreSQL (name: %s)...", in.Name))
	if _, err := run(ctx, false, "stop", "--name", in.Name); err != nil {
		if strings.Contains(pyfmt.Lower(err.Error()), "not running") {
			return nil
		}
		return &StopError{Msg: "Failed to stop PostgreSQL: " + err.Error(), Err: err}
	}
	slog.Info("Embedded PostgreSQL stopped")
	return nil
}

// IsRunning reports whether the instance runs; a failing check counts as not running.
func (in *Instance) IsRunning(ctx context.Context) bool {
	info, err := in.Info(ctx)
	return err == nil && info.Running
}

// EnsureRunning returns the URI of the running instance, starting it if needed.
func (in *Instance) EnsureRunning(ctx context.Context) (string, error) {
	if in.IsRunning(ctx) {
		info, err := in.Info(ctx)
		if err != nil {
			return "", err
		}
		if info.URI == nil {
			return "", nil
		}
		return *info.URI, nil
	}
	return in.Start(ctx)
}

// Resolve turns a pg0 URL into the URI of its running instance, starting it when needed;
// started is the instance this call started (to stop at shutdown), nil otherwise. Any other
// URL is returned unchanged.
func Resolve(ctx context.Context, dbURL string) (uri string, started *Instance, err error) {
	u, err := dburl.ParsePg0URL(dbURL)
	if err != nil {
		return "", nil, err
	}
	if !u.IsPg0 {
		return dbURL, nil, nil
	}
	in := &Instance{Name: u.Instance, Port: u.Port, Username: DefaultUsername, Password: DefaultPassword, Database: DefaultDatabase, Config: u.Config}
	if u.Username != nil {
		in.Username = *u.Username
	}
	if u.Password != nil {
		in.Password = *u.Password
	}
	wasRunning := in.IsRunning(ctx)
	if uri, err = in.EnsureRunning(ctx); err != nil {
		return "", nil, err
	}
	if !wasRunning {
		started = in
	}
	return uri, started, nil
}

// Watch polls the postmaster that "pg0 info" names every interval; the returned channel is
// closed when that process is gone. Polling stops when ctx ends.
func (in *Instance) Watch(ctx context.Context, every time.Duration) (<-chan struct{}, error) {
	info, err := in.Info(ctx)
	if err != nil {
		return nil, err
	}
	if !info.Running || info.PID == nil || *info.PID <= 0 {
		return nil, fmt.Errorf("pg0: instance %s has no running postmaster to watch", in.Name)
	}
	pid := *info.PID
	lost := make(chan struct{})
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if !alive(pid) {
					close(lost)
					return
				}
			}
		}
	}()
	return lost, nil
}

func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
