// Command hscheck runs the Go-driven phase-0 empirical checks: group A of plan P0.16 (C1-C6, C8, C14,
// C17, C24: API and wire, see live.go) and group B of P0.17 (C20 HNSW exactness on mental_models, C22
// Postgres and session settings, C23 startup DDL and schema dump). Each check writes
// runs/checks/<ID>/result.json; an unexpected result is data (exit 0), a check that could not run exits 1.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	checks := map[string]func(context.Context, *env) (*result, error){"c20": c20, "c22": c22, "c23": c23,
		"c1": c1, "c2": c2, "c3": c3, "c3served": c3served, "c4": c4, "c5": c5, "c6": c6, "c8": c8, "c14": c14, "c17": c17, "c24": c24}
	fn, ok := checks[os.Args[1]]
	if !ok {
		usage()
	}
	e, err := newEnv("C" + os.Args[1][1:])
	if err == nil {
		var res *result
		if res, err = fn(ctx, e); err == nil {
			err = e.write(res)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "hscheck:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: hscheck c1 | c2 | c3 | c3served | c4 | c5 | c6 | c8 | c14 | c17 | c24 | c20 | c22 | c23")
	os.Exit(2)
}

// result is runs/checks/<ID>/result.json.
type result struct {
	ID       string `json:"id"`
	Platform string `json:"platform"`
	// Expected is the plan's expectation; false means a row in 18 and, if accepted, in deviations.md.
	Expected bool   `json:"expected"`
	Summary  string `json:"summary"`
	Details  any    `json:"details"`
}

type env struct {
	id       string
	root     string
	runDir   string
	refPy    string
	pgBin    string
	faketime string
	shim     string
}

func newEnv(id string) (*env, error) {
	root, err := repoRoot()
	if err != nil {
		return nil, err
	}
	e := &env{id: id, root: root, runDir: filepath.Join(root, "runs", "checks", id),
		refPy: filepath.Join(root, ".venv-ref", "bin", "python")}
	if e.pgBin, err = pgctl.FindBinDir(); err != nil {
		return nil, err
	}
	if err := os.RemoveAll(e.runDir); err != nil {
		return nil, err
	}
	return e, os.MkdirAll(e.runDir, 0o755)
}

// preload returns the libfaketime setup and a clock file at t0 (14 §6.2).
func (e *env) preload(t0 string) (*proc.Preload, error) {
	var err error
	if e.faketime, err = proc.FindFaketime(filepath.Join(e.root, "runs", "cache", "faketime")); err != nil {
		return nil, err
	}
	if runtime.GOOS == "darwin" {
		src := filepath.Join(e.root, "harness", "faketime", "darwin_condwait.c")
		if e.shim, err = proc.BuildDarwinShim(src, filepath.Join(e.root, "runs", "cache", "faketime")); err != nil {
			return nil, err
		}
	}
	t, err := clock.Parse(t0)
	if err != nil {
		return nil, err
	}
	cf := filepath.Join(e.runDir, "clock.txt")
	if err := clock.WriteFile(cf, t); err != nil {
		return nil, err
	}
	return &proc.Preload{Lib: e.faketime, Shim: e.shim, ClockFile: cf}, nil
}

// startPG runs initdb and postgres with harness/pg/postgresql.exact.conf plus extra lines.
func (e *env) startPG(ctx context.Context, pre *proc.Preload, extra string) (*pgctl.Server, error) {
	base, err := os.ReadFile(filepath.Join(e.root, "harness", "pg", "postgresql.exact.conf"))
	if err != nil {
		return nil, err
	}
	conf := filepath.Join(e.runDir, "postgresql.conf")
	if err := os.WriteFile(conf, append(base, "\n# hscheck "+e.id+"\n"+extra...), 0o644); err != nil {
		return nil, err
	}
	port, err := pgctl.FreePort()
	if err != nil {
		return nil, err
	}
	cfg := pgctl.Config{BinDir: e.pgBin, DataDir: filepath.Join(e.runDir, "pgdata"), ConfFile: conf, Port: port,
		LogPath: filepath.Join(e.runDir, "postgres.log"), Preload: pre}
	if err := pgctl.Initdb(ctx, cfg); err != nil {
		return nil, err
	}
	return pgctl.Start(ctx, cfg)
}

// startRef starts the Python reference (direct exec of .venv-ref) with a harness profile; upstream
// is the base URL of the LLM/embeddings endpoint.
func (e *env) startRef(ctx context.Context, profile, dbURL, upstream string, pre *proc.Preload) (*proc.Server, error) {
	return e.startRefWith(ctx, "python", profile, dbURL, upstream, pre, nil)
}

// startRefWith is startRef with env overrides (KEY -> value; "" removes the key); name names the
// log (<name>.log) and the working directory.
func (e *env) startRefWith(ctx context.Context, name, profile, dbURL, upstream string, pre *proc.Preload, overrides map[string]string) (*proc.Server, error) {
	prof, err := proc.LoadProfile(filepath.Join(e.root, "harness", "profiles"), profile)
	if err != nil {
		return nil, err
	}
	cache := filepath.Join(e.root, "runs", "cache", "flashrank")
	if _, err := os.Stat(filepath.Join(cache, "ms-marco-MiniLM-L-12-v2")); err != nil {
		return nil, fmt.Errorf("flashrank model not cached in %s: run hsrun check-clock once (H-14)", cache)
	}
	port, err := pgctl.FreePort()
	if err != nil {
		return nil, err
	}
	vals, err := prof.Expand(map[string]string{
		"HSRUN_PORT": strconv.Itoa(port), "HSRUN_DATABASE_URL": dbURL, "HSRUN_PROXY_URL": upstream,
		"HSRUN_FLASHRANK_CACHE": cache,
	})
	if err != nil {
		return nil, err
	}
	vals = applyOverrides(vals, overrides)
	envv := []string{"PATH=/usr/bin:/bin"}
	if h, err := os.UserHomeDir(); err == nil {
		envv = append(envv, "HOME="+h)
	}
	return proc.StartServer(ctx, proc.ServerSpec{
		Name: name, Path: e.refPy, Args: []string{"-m", "hindsight_api.main"},
		Env: append(envv, vals...), WorkDir: filepath.Join(e.runDir, name+"-cwd"), Port: port,
		Preload: pre, LogPath: filepath.Join(e.runDir, name+".log"),
	})
}

func (e *env) write(r *result) error {
	r.ID = e.id
	r.Platform = runtime.GOOS + "/" + runtime.GOARCH
	data, err := json.MarshalIndent(r, "", " ")
	if err != nil {
		return err
	}
	path := filepath.Join(e.runDir, "result.json")
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		return err
	}
	mark := "expected"
	if !r.Expected {
		mark = "UNEXPECTED"
	}
	fmt.Printf("%s %s: %s\nresult: %s\n", e.id, mark, r.Summary, path)
	return nil
}

func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			if _, err := os.Stat(filepath.Join(dir, "harness", "profiles")); err == nil {
				return dir, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("run hscheck inside the repository")
		}
		dir = parent
	}
}
