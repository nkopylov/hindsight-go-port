// Command g4capture records the reference's answers to the G4 error-shape suite (package
// internal/httpapi/binding/g4) for every phase-1 route into testdata/golden/422/<index>-<name>.json.
// The reference runs under the p1-ref profile (mock LLM, devstub embeddings) on a fresh Postgres at
// the harness clock; the fixture bank g4bank is recreated before each route's cases. Bodies are kept
// for non-2xx answers only: 2xx bodies carry ids and timestamps, and binding never produces them.
//
//	go run ./tools/g4capture [-out testdata/golden/422] [-run runs/g4capture]
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding/g4"
)

// Host is the Host header of every request, so redirect locations do not depend on the port.
const Host = "testserver"

// Response is the recorded answer.
type Response struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    *string           `json:"body,omitempty"`
}

// Entry is one case with its answer.
type Entry struct {
	g4.Case
	Response Response `json:"response"`
}

// Golden is one route's file.
type Golden struct {
	Route   int      `json:"route"`
	Name    string   `json:"name"`
	Methods []string `json:"methods"`
	Path    string   `json:"path"`
	Cases   []Entry  `json:"cases"`
}

// KeptHeaders are the response headers recorded.
var KeptHeaders = []string{"content-type", "x-ignored-params", "allow", "location"}

func main() {
	out := flag.String("out", "testdata/golden/422", "golden directory")
	runDir := flag.String("run", "runs/g4capture", "scratch directory, recreated")
	flag.Parse()
	if err := run(*out, *runDir); err != nil {
		fmt.Fprintln(os.Stderr, "g4capture:", err)
		os.Exit(1)
	}
}

func run(out, runDir string) error {
	ctx := context.Background()
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(root, "harness", "profiles")); err != nil {
		return errors.New("run from the repository root")
	}
	runDir, _ = filepath.Abs(runDir)
	if err := os.RemoveAll(runDir); err != nil {
		return err
	}
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return err
	}
	refPy := filepath.Join(root, ".venv-ref", "bin", "python")
	pre, err := preload(root, runDir)
	if err != nil {
		return err
	}
	pg, err := startPG(ctx, root, runDir, pre)
	if err != nil {
		return err
	}
	defer func() { _ = pg.Stop() }()
	dev, devURL, err := startDevstub(ctx, root, runDir, refPy)
	if err != nil {
		return err
	}
	defer func() { _ = dev.Stop(syscall.SIGTERM, 5*time.Second) }()
	ref, err := startRef(ctx, root, runDir, refPy, pg.DatabaseURL(), devURL, pre)
	if err != nil {
		return err
	}
	defer func() { _ = ref.Stop() }()

	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	client := &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	files, cases := 0, 0
	for _, r := range g4.PhaseRoutes() {
		rs, err := binding.Route(r.Index)
		if err != nil {
			return err
		}
		if err := ensureBank(ctx, client, ref.BaseURL); err != nil {
			return err
		}
		g := Golden{Route: r.Index, Name: r.Name, Methods: r.Methods, Path: r.Path}
		for _, c := range g4.Cases(r, rs) {
			res, err := send(ctx, client, ref.BaseURL, c)
			if err != nil {
				return fmt.Errorf("route %d %s: %w", r.Index, c.Name, err)
			}
			g.Cases = append(g.Cases, Entry{Case: c, Response: res})
		}
		data, err := json.MarshalIndent(g, "", " ")
		if err != nil {
			return err
		}
		name := fmt.Sprintf("%03d-%s.json", r.Index, r.Name)
		if err := os.WriteFile(filepath.Join(out, name), append(data, '\n'), 0o644); err != nil {
			return err
		}
		files++
		cases += len(g.Cases)
	}
	fmt.Printf("g4capture: %d routes, %d cases -> %s\n", files, cases, out)
	return nil
}

func ensureBank(ctx context.Context, client *http.Client, base string) error {
	res, err := send(ctx, client, base, g4.Case{Method: "PUT", Path: "/v1/default/banks/" + g4.Bank,
		Headers: [][2]string{{"Content-Type", "application/json"}}, Body: strPtr("{}")})
	if err != nil {
		return err
	}
	if res.Status/100 != 2 {
		return fmt.Errorf("create bank %s: %d", g4.Bank, res.Status)
	}
	return nil
}

func strPtr(s string) *string { return &s }

func send(ctx context.Context, client *http.Client, base string, c g4.Case) (Response, error) {
	target := c.Path
	if c.Query != "" {
		target += "?" + c.Query
	}
	req, err := http.NewRequestWithContext(ctx, c.Method, base+target, bytes.NewReader(c.BodyBytes()))
	if err != nil {
		return Response{}, err
	}
	req.Host = Host
	if c.BodyBytes() == nil {
		req.Body, req.ContentLength = http.NoBody, 0
	}
	for _, kv := range c.Headers {
		req.Header.Add(kv[0], kv[1])
	}
	resp, err := client.Do(req)
	if err != nil {
		return Response{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return Response{}, err
	}
	res := Response{Status: resp.StatusCode, Headers: map[string]string{}}
	for _, k := range KeptHeaders {
		if v := resp.Header.Get(k); v != "" {
			res.Headers[k] = v
		}
	}
	if resp.StatusCode/100 != 2 {
		s := string(b)
		res.Body = &s
	}
	return res, nil
}

func preload(root, runDir string) (*proc.Preload, error) {
	cache := filepath.Join(root, "runs", "cache", "faketime")
	lib, err := proc.FindFaketime(cache)
	if err != nil {
		return nil, err
	}
	var shim string
	if runtime.GOOS == "darwin" {
		if shim, err = proc.BuildDarwinShim(filepath.Join(root, "harness", "faketime", "darwin_condwait.c"), cache); err != nil {
			return nil, err
		}
	}
	t, err := clock.Parse("2026-03-01 09:00:00")
	if err != nil {
		return nil, err
	}
	cf := filepath.Join(runDir, "clock.txt")
	if err := clock.WriteFile(cf, t); err != nil {
		return nil, err
	}
	return &proc.Preload{Lib: lib, Shim: shim, ClockFile: cf}, nil
}

func startPG(ctx context.Context, root, runDir string, pre *proc.Preload) (*pgctl.Server, error) {
	bin, err := pgctl.FindBinDir()
	if err != nil {
		return nil, err
	}
	port, err := pgctl.FreePort()
	if err != nil {
		return nil, err
	}
	cfg := pgctl.Config{BinDir: bin, DataDir: filepath.Join(runDir, "pgdata"),
		ConfFile: filepath.Join(root, "harness", "pg", "postgresql.exact.conf"), Port: port,
		LogPath: filepath.Join(runDir, "postgres.log"), Preload: pre}
	if err := pgctl.Initdb(ctx, cfg); err != nil {
		return nil, err
	}
	return pgctl.Start(ctx, cfg)
}

func startDevstub(ctx context.Context, root, runDir, refPy string) (*proc.Process, string, error) {
	port, err := pgctl.FreePort()
	if err != nil {
		return nil, "", err
	}
	p, err := proc.Start(proc.Spec{Name: "devstub", Path: refPy,
		Args: []string{"-I", filepath.Join(root, "harness", "devstub", "devstub.py"), "--port", strconv.Itoa(port)},
		Env:  []string{"PATH=/usr/bin:/bin"}, Dir: runDir, LogPath: filepath.Join(runDir, "devstub.log")})
	if err != nil {
		return nil, "", err
	}
	addr := "127.0.0.1:" + strconv.Itoa(port)
	start := clock.MonoNow()
	for clock.Since(start) < 30*time.Second {
		if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
			_ = c.Close()
			return p, "http://" + addr, nil
		}
		select {
		case <-ctx.Done():
			_ = p.Stop(syscall.SIGTERM, time.Second)
			return nil, "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	_ = p.Stop(syscall.SIGTERM, time.Second)
	return nil, "", fmt.Errorf("devstub did not listen on %s", addr)
}

func startRef(ctx context.Context, root, runDir, refPy, dbURL, upstream string, pre *proc.Preload) (*proc.Server, error) {
	prof, err := proc.LoadProfile(filepath.Join(root, "harness", "profiles"), "p1-ref")
	if err != nil {
		return nil, err
	}
	cache := filepath.Join(root, "runs", "cache", "flashrank")
	port, err := pgctl.FreePort()
	if err != nil {
		return nil, err
	}
	vals, err := prof.Expand(map[string]string{"HSRUN_PORT": strconv.Itoa(port), "HSRUN_DATABASE_URL": dbURL,
		"HSRUN_PROXY_URL": upstream, "HSRUN_FLASHRANK_CACHE": cache})
	if err != nil {
		return nil, err
	}
	envv := []string{"PATH=/usr/bin:/bin"}
	vals = append(vals, "HINDSIGHT_API_ENABLE_KB=true", "HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=text")
	if h, err := os.UserHomeDir(); err == nil {
		envv = append(envv, "HOME="+h)
	}
	return proc.StartServer(ctx, proc.ServerSpec{Name: "python", Path: refPy, Args: []string{"-m", "hindsight_api.main"},
		Env: append(envv, vals...), WorkDir: filepath.Join(runDir, "python-cwd"), Port: port, Preload: pre,
		LogPath: filepath.Join(runDir, "python.log")})
}
