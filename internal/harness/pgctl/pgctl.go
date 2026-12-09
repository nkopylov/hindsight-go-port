// Package pgctl creates and runs the harness Postgres cluster: initdb, then the postgres binary
// exec'd directly under the clock preload (never pg_ctl, which goes through /bin/sh; 14 §6.2).
package pgctl

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
)

// PGVersionDir is the pg0 0.18.1 installation the production instance runs (17 §2).
const PGVersionDir = "18.7.0"

// FindBinDir resolves the Postgres bin directory the same way scripts/harness/refenv.py does.
func FindBinDir() (string, error) {
	if p := os.Getenv("HSREF_PG_BIN"); p != "" {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	for _, d := range []string{filepath.Join(home, ".pg0", "installation", PGVersionDir, "bin"), "/usr/lib/postgresql/18/bin"} {
		if _, err := os.Stat(filepath.Join(d, "postgres")); err == nil {
			return d, nil
		}
	}
	return "", errors.New("postgres 18 not found: run scripts/harness/setup-ref.sh or set HSREF_PG_BIN")
}

// DefaultDatabase is the database handed to the server under test unless Config.Database is set.
const DefaultDatabase = "hindsight"

// Config describes one cluster.
type Config struct {
	BinDir   string
	DataDir  string // created by Initdb; must not exist
	ConfFile string // harness/pg/postgresql.exact.conf
	Port     int
	Locale   string // production: en_US.UTF-8 (03 §3)
	User     string
	Database string
	LogPath  string
	Settings []string // extra postgres -c settings, key=value
	Preload  *proc.Preload
	Sabotage proc.Sabotage
}

func (c Config) withDefaults() Config {
	if c.Locale == "" {
		c.Locale = "en_US.UTF-8"
	}
	if c.User == "" {
		c.User = "hindsight"
	}
	if c.Database == "" {
		c.Database = DefaultDatabase
	}
	return c
}

// Initdb creates the data directory and includes the exact conf. It runs on the real clock: initdb
// starts postgres through popen, and nothing it writes is compared.
func Initdb(ctx context.Context, c Config) error {
	c = c.withDefaults()
	if _, err := os.Stat(c.DataDir); err == nil {
		return fmt.Errorf("initdb: %s exists", c.DataDir)
	}
	cmd := exec.CommandContext(ctx, filepath.Join(c.BinDir, "initdb"),
		"-D", c.DataDir, "-U", c.User, "--auth=trust", "--encoding=UTF8", "--locale="+c.Locale, "--no-sync")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "TZ=UTC", "LC_ALL=" + c.Locale}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("initdb: %w\n%s", err, out)
	}
	conf, err := os.ReadFile(c.ConfFile)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(c.DataDir, "harness-exact.conf"), conf, 0o644); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(c.DataDir, "postgresql.conf"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if _, err := f.WriteString("\ninclude 'harness-exact.conf'\n"); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// Server is a running cluster.
type Server struct {
	cfg  Config
	proc *proc.Process
}

// URL is the libpq URL of db on this server.
func (s *Server) URL(db string) string {
	return fmt.Sprintf("postgresql://%s@127.0.0.1:%d/%s", s.cfg.User, s.cfg.Port, db)
}

// DatabaseURL is the URL handed to the server under test.
func (s *Server) DatabaseURL() string { return s.URL(s.cfg.Database) }

// Start execs postgres, waits until it accepts connections, creates the database, and, when a
// preload is configured, refuses to continue unless SELECT now() equals the clock file (gate H2).
func Start(ctx context.Context, c Config) (*Server, error) {
	c = c.withDefaults()
	args := []string{"-D", c.DataDir, "-c", "port=" + strconv.Itoa(c.Port),
		"-c", "listen_addresses=127.0.0.1", "-c", "unix_socket_directories="}
	for _, kv := range c.Settings {
		args = append(args, "-c", kv)
	}
	p, err := proc.Start(proc.Spec{
		Name:     "postgres",
		Path:     filepath.Join(c.BinDir, "postgres"),
		Args:     args,
		Env:      []string{"PATH=/usr/bin:/bin", "TZ=UTC", "LC_ALL=" + c.Locale},
		Preload:  c.Preload,
		LogPath:  c.LogPath,
		Sabotage: c.Sabotage,
	})
	if err != nil {
		return nil, err
	}
	s := &Server{cfg: c, proc: p}
	if err := s.waitReady(ctx, 60*time.Second); err != nil {
		_ = s.Stop()
		return nil, err
	}
	if c.Preload != nil {
		if err := s.VerifyClock(ctx, c.Preload.ClockFile); err != nil {
			_ = s.Stop()
			return nil, err
		}
	}
	if err := s.ensureDatabase(ctx); err != nil {
		_ = s.Stop()
		return nil, err
	}
	return s, nil
}

func (s *Server) waitReady(ctx context.Context, timeout time.Duration) error {
	deadline := clock.MonoNow().Add(timeout)
	for {
		conn, err := pgx.Connect(ctx, s.URL("postgres"))
		if err == nil {
			return conn.Close(ctx)
		}
		if exit := s.proc.ExitErr(); exit != nil {
			return fmt.Errorf("%w (see %s)", exit, s.cfg.LogPath)
		}
		if clock.Since(deadline) > 0 {
			return fmt.Errorf("postgres not ready after %s: %w", timeout, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (s *Server) ensureDatabase(ctx context.Context) error {
	conn, err := pgx.Connect(ctx, s.URL("postgres"))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	var exists bool
	if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", s.cfg.Database).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	_, err = conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{s.cfg.Database}.Sanitize())
	return err
}

// Now returns SELECT now() from a fresh transaction.
func (s *Server) Now(ctx context.Context) (time.Time, error) {
	conn, err := pgx.Connect(ctx, s.URL("postgres"))
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	var t time.Time
	if err := conn.QueryRow(ctx, "SELECT now()").Scan(&t); err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

// VerifyClock compares SELECT now() with the clock file.
func (s *Server) VerifyClock(ctx context.Context, clockFile string) error {
	want, err := clock.NewFile(clockFile)
	if err != nil {
		return err
	}
	got, err := s.Now(ctx)
	if err != nil {
		return err
	}
	if w := want.Now(); !got.Equal(w) {
		return fmt.Errorf("postgres: %w: now() = %s, clock file = %s", proc.ErrClockMismatch, got.Format(time.RFC3339Nano), w.Format(time.RFC3339Nano))
	}
	return nil
}

// Stop requests a fast shutdown (SIGINT) and waits.
func (s *Server) Stop() error { return s.proc.Stop(syscall.SIGINT, 30*time.Second) }

// FreePort returns a TCP port that was free a moment ago on 127.0.0.1.
func FreePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port, nil
}
