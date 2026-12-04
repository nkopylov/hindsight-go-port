package proc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

// ErrClockMismatch means a child does not see the clock file: the preload did not take.
var ErrClockMismatch = errors.New("clock mismatch: preload not in effect")

// ServerSpec describes the server under test (the Python reference now, the Go port later).
type ServerSpec struct {
	Name     string
	Path     string
	Args     []string
	Env      []string // complete env, profile already expanded
	WorkDir  string   // created empty with an empty .env (load_dotenv(override=True), 13 §8)
	Port     int
	Preload  *Preload
	LogPath  string
	Sabotage Sabotage
	Ready    time.Duration // GET /health deadline; default 180 s as system-tests (13 §1.2)
}

// Server is a running server under test.
type Server struct {
	*Process
	BaseURL string
	client  *http.Client
}

// StartServer launches the server, waits for GET /health = 200 and, under a preload, refuses to
// continue unless the HTTP Date header equals the clock file (gate H2).
func StartServer(ctx context.Context, s ServerSpec) (*Server, error) {
	if s.Ready == 0 {
		s.Ready = 180 * time.Second
	}
	if err := os.MkdirAll(s.WorkDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(s.WorkDir, ".env"), nil, 0o644); err != nil {
		return nil, err
	}
	p, err := Start(Spec{Name: s.Name, Path: s.Path, Args: s.Args, Env: s.Env, Dir: s.WorkDir,
		Preload: s.Preload, LogPath: s.LogPath, Sabotage: s.Sabotage})
	if err != nil {
		return nil, err
	}
	srv := &Server{Process: p, BaseURL: "http://127.0.0.1:" + strconv.Itoa(s.Port), client: &http.Client{Timeout: 10 * time.Second}}
	if err := srv.waitHealthy(ctx, s.Ready, s.LogPath); err != nil {
		_ = srv.Stop()
		return nil, err
	}
	if s.Preload != nil {
		if err := srv.VerifyClock(ctx, s.Preload.ClockFile, 3*time.Second); err != nil {
			_ = srv.Stop()
			return nil, err
		}
	}
	return srv, nil
}

func (s *Server) waitHealthy(ctx context.Context, timeout time.Duration, logPath string) error {
	start := clock.MonoNow()
	for {
		resp, err := s.get(ctx, "/health")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		if exit := s.ExitErr(); exit != nil {
			return fmt.Errorf("%w (see %s)", exit, logPath)
		}
		if clock.Since(start) > timeout {
			return fmt.Errorf("%s: /health not 200 after %s (see %s)", s.Name, timeout, logPath)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (s *Server) get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.BaseURL+path, nil)
	if err != nil {
		return nil, err
	}
	return s.client.Do(req)
}

// Date returns the HTTP Date header of GET /health: the server process's own wall clock, to the second.
func (s *Server) Date(ctx context.Context) (time.Time, error) {
	resp, err := s.get(ctx, "/health")
	if err != nil {
		return time.Time{}, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return http.ParseTime(resp.Header.Get("Date"))
}

// VerifyClock polls the Date header until it equals the clock file (uvicorn refreshes it once a
// second) and fails with ErrClockMismatch after timeout.
func (s *Server) VerifyClock(ctx context.Context, clockFile string, timeout time.Duration) error {
	c, err := clock.NewFile(clockFile)
	if err != nil {
		return err
	}
	want := c.Now().Truncate(time.Second)
	start := clock.MonoNow()
	for {
		got, err := s.Date(ctx)
		if err == nil && got.Equal(want) {
			return nil
		}
		if clock.Since(start) > timeout {
			if err != nil {
				return fmt.Errorf("%s: Date header: %w", s.Name, err)
			}
			return fmt.Errorf("%s: %w: Date = %s, clock file = %s", s.Name, ErrClockMismatch, got.Format(time.RFC3339), want.Format(time.RFC3339))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Stop sends SIGTERM and waits up to 30 s (system-tests grace, 13 §1.2).
func (s *Server) Stop() error { return s.Process.Stop(syscall.SIGTERM, 30*time.Second) }
