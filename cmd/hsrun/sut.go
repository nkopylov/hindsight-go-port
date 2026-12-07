package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
)

// The servers under test: the Python reference (direct exec under the preload) and the Go port
// (the clock file through HINDSIGHT_GO_CLOCK_FILE; the preload does not reach Go's clock).
const (
	kindPython = "python"
	kindGo     = "go"
)

func checkKind(k string) error {
	if k != kindPython && k != kindGo {
		return fmt.Errorf("server %q: want python or go", k)
	}
	return nil
}

type sutSpec struct {
	Kind        string
	Name        string
	Dir         string   // run directory; the server's cwd and log go here
	Env         []string // expanded profile env with overrides
	Port        int
	Pre         *proc.Preload // nil: real clock
	GoBin       string
	Maintenance string // the profile's HSRUN_MAINTENANCE
}

// startSUT starts one server under test and waits until it is healthy and on the harness clock.
func (t *tools) startSUT(ctx context.Context, s sutSpec) (*proc.Server, error) {
	workDir := filepath.Join(s.Dir, s.Name+"-cwd")
	logPath := filepath.Join(s.Dir, s.Name+".log")
	switch s.Kind {
	case kindPython:
		if s.Maintenance == "off" {
			if err := t.checkMaintenanceOff(ctx, s.Env, workDir); err != nil {
				return nil, err
			}
		}
		return proc.StartServer(ctx, proc.ServerSpec{
			Name: s.Name, Path: t.RefPy, Args: []string{"-m", "hindsight_api.main"},
			Env: append(baseEnv(), s.Env...), WorkDir: workDir, Port: s.Port, Preload: s.Pre, LogPath: logPath,
		})
	case kindGo:
		env := append(baseEnv(), s.Env...)
		if s.Pre != nil {
			env = append(env, clock.EnvFile+"="+s.Pre.ClockFile, "TZ=UTC")
		}
		srv, err := proc.StartServer(ctx, proc.ServerSpec{
			Name: s.Name, Path: s.GoBin, Env: env, WorkDir: workDir, Port: s.Port, LogPath: logPath,
		})
		if err != nil {
			return nil, err
		}
		if s.Pre != nil {
			if err := srv.VerifyClock(ctx, s.Pre.ClockFile, 3*time.Second); err != nil {
				_ = srv.Stop()
				return nil, err
			}
		}
		return srv, nil
	}
	return nil, checkKind(s.Kind)
}

const maintenanceProbe = "from hindsight_api.engine.maintenance import MaintenanceLoop\n" +
	"print('HSRUN_ANY_JOB_ENABLED=' + str(MaintenanceLoop._any_job_enabled()))\n"

// checkMaintenanceOff refuses a reference whose env would start the maintenance loop: the
// reference's own MaintenanceLoop._any_job_enabled() under exactly that env and cwd.
func (t *tools) checkMaintenanceOff(ctx context.Context, env []string, workDir string) error {
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(workDir, ".env"), nil, 0o644); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, t.RefPy, "-I", "-c", maintenanceProbe)
	cmd.Env = append(baseEnv(), env...)
	cmd.Dir = workDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("maintenance probe: %w\n%s", err, out)
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		v, ok := strings.CutPrefix(sc.Text(), "HSRUN_ANY_JOB_ENABLED=")
		if !ok {
			continue
		}
		if v == "False" {
			return nil
		}
		return errors.New("profile wants the maintenance loop off (HSRUN_MAINTENANCE=off), but the reference's " +
			"MaintenanceLoop._any_job_enabled() is " + v + " under this env: refusing to start it")
	}
	return fmt.Errorf("maintenance probe printed no result:\n%s", out)
}

// goBinary returns --go-bin, or builds ./cmd/hindsight-api into runs/cache/bin.
func (t *tools) goBinary(ctx context.Context, flagValue string) (string, error) {
	if flagValue != "" {
		return filepath.Abs(flagValue)
	}
	if _, err := os.Stat(filepath.Join(t.Root, "cmd", "hindsight-api")); err != nil {
		return "", fmt.Errorf("no cmd/hindsight-api to build (pass --go-bin): %w", err)
	}
	out := filepath.Join(t.Root, "runs", "cache", "bin", "hindsight-api")
	cmd := exec.CommandContext(ctx, "go", "build", "-o", out, "./cmd/hindsight-api")
	cmd.Dir = t.Root
	if b, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build ./cmd/hindsight-api: %w\n%s", err, b)
	}
	return out, nil
}

// startDevstub runs the deterministic embeddings upstream on loopback and returns its /v1 base URL.
func (t *tools) startDevstub(ctx context.Context, dir string) (*proc.Process, string, error) {
	port, err := pgctl.FreePort()
	if err != nil {
		return nil, "", err
	}
	p, err := proc.Start(proc.Spec{Name: "devstub", Path: t.RefPy,
		Args: []string{"-I", filepath.Join(t.Root, "harness", "devstub", "devstub.py"), "--port", strconv.Itoa(port)},
		Env:  baseEnv(), Dir: dir, LogPath: filepath.Join(dir, "devstub.log")})
	if err != nil {
		return nil, "", err
	}
	addr := "127.0.0.1:" + strconv.Itoa(port)
	start := clock.MonoNow()
	for {
		if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
			_ = c.Close()
			return p, "http://" + addr + "/v1", nil
		}
		if clock.Since(start) > 30*time.Second {
			return p, "", fmt.Errorf("devstub did not listen on %s (see %s)", addr, filepath.Join(dir, "devstub.log"))
		}
		select {
		case <-ctx.Done():
			return p, "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
