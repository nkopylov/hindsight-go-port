package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
)

// check-clock is gates H1 and H2 (14 §12): Postgres, the Python reference and the Go clock all see
// the clock file at T0 and after a one-day advance, and a launch that defeats the preload is refused.

type clockCheck struct {
	Name string `json:"name"`
	Want string `json:"want"`
	Got  string `json:"got"`
	OK   bool   `json:"ok"`
}

type clockReport struct {
	Platform string       `json:"platform"`
	Profile  string       `json:"profile"`
	Server   string       `json:"server"`
	Sabotage string       `json:"sabotage"`
	T0       string       `json:"t0"`
	T1       string       `json:"t1"`
	Checks   []clockCheck `json:"checks"`
	Error    string       `json:"error,omitempty"`
	OK       bool         `json:"ok"`
}

func (r *clockReport) add(name string, want, got time.Time, gotErr error) {
	c := clockCheck{Name: name, Want: want.UTC().Format(time.RFC3339Nano)}
	if gotErr != nil {
		c.Got = "error: " + gotErr.Error()
	} else {
		c.Got = got.UTC().Format(time.RFC3339Nano)
		c.OK = got.Equal(want)
	}
	r.Checks = append(r.Checks, c)
}

func (r *clockReport) refused(name string, err error) {
	c := clockCheck{Name: name, Want: "refused: " + proc.ErrClockMismatch.Error()}
	if err == nil {
		c.Got = "started"
	} else {
		c.Got = err.Error()
		c.OK = errors.Is(err, proc.ErrClockMismatch)
	}
	r.Checks = append(r.Checks, c)
}

func checkClock(args []string) error {
	fs := flag.NewFlagSet("check-clock", flag.ExitOnError)
	profileName := fs.String("profile", "exact-mock", "env profile in harness/profiles")
	server := fs.String("server", "python", "server under test (python; go once it exists)")
	t0s := fs.String("t0", "2026-03-01 09:00:00", "initial clock-file value (UTC)")
	out := fs.String("out", "runs/check-clock", "run directory (recreated)")
	proxy := fs.String("proxy", "", "running hsreplay base URL; default: built-in embeddings sink (exact-mock only)")
	locale := fs.String("pg-locale", "en_US.UTF-8", "initdb locale")
	_ = fs.Parse(args)

	if *server != "python" {
		return fmt.Errorf("--server %s: only python exists in phase 0", *server)
	}
	t0, err := clock.Parse(*t0s)
	if err != nil {
		return fmt.Errorf("--t0: %w", err)
	}
	tl, errs := findTools()
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	prof, err := proc.LoadProfile(filepath.Join(tl.Root, "harness", "profiles"), *profileName)
	if err != nil {
		return err
	}
	if prof.Meta("CLOCK") != "file" {
		return fmt.Errorf("profile %s runs on the real clock (HSRUN_CLOCK=%q)", *profileName, prof.Meta("CLOCK"))
	}
	if *proxy == "" && prof.Vals["HINDSIGHT_API_LLM_PROVIDER"] != "mock" {
		return fmt.Errorf("profile %s calls a real LLM: pass --proxy with a running hsreplay", *profileName)
	}

	runDir, err := filepath.Abs(filepath.Join(tl.Root, *out))
	if err != nil {
		return err
	}
	if err := os.RemoveAll(runDir); err != nil {
		return err
	}
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return err
	}
	rep := &clockReport{Platform: platform(), Profile: *profileName, Server: *server,
		Sabotage: string(proc.DefaultSabotage()), T0: clock.Format(t0), T1: clock.Format(t0.Add(24 * time.Hour))}
	cc := &clockRun{tools: tl, profile: prof, runDir: runDir, proxy: *proxy, locale: *locale, rep: rep}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runErr := cc.run(ctx, t0)
	if runErr != nil {
		rep.Error = runErr.Error()
	}
	rep.OK = runErr == nil && len(rep.Checks) > 0
	for _, c := range rep.Checks {
		rep.OK = rep.OK && c.OK
		mark := "ok  "
		if !c.OK {
			mark = "FAIL"
		}
		fmt.Printf("%s %-28s want %-32s got %s\n", mark, c.Name, c.Want, c.Got)
	}
	data, _ := json.MarshalIndent(rep, "", "  ")
	if err := os.WriteFile(filepath.Join(runDir, "report.json"), append(data, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Printf("report: %s\n", filepath.Join(runDir, "report.json"))
	if runErr != nil {
		return runErr
	}
	if !rep.OK {
		return errors.New("check-clock failed")
	}
	fmt.Println("check-clock: ok")
	return nil
}

type clockRun struct {
	tools   *tools
	profile *proc.Profile
	runDir  string
	proxy   string
	locale  string
	rep     *clockReport

	clockFile string
	preload   *proc.Preload
	pgCfg     pgctl.Config
	probe     string
}

func (c *clockRun) run(ctx context.Context, t0 time.Time) (err error) {
	t1 := t0.Add(24 * time.Hour)
	c.clockFile = filepath.Join(c.runDir, "clock.txt")
	if err := clock.WriteFile(c.clockFile, t0); err != nil {
		return err
	}
	c.preload = &proc.Preload{Lib: c.tools.Faketime, Shim: c.tools.Shim, ClockFile: c.clockFile}

	if c.proxy == "" {
		s, err := startSink()
		if err != nil {
			return err
		}
		defer func() { _ = s.Close() }()
		c.proxy = s.URL
	}
	if c.probe, err = c.buildProbe(ctx); err != nil {
		return err
	}

	pgPort, err := pgctl.FreePort()
	if err != nil {
		return err
	}
	c.pgCfg = pgctl.Config{
		BinDir: c.tools.PGBin, DataDir: filepath.Join(c.runDir, "pgdata"),
		ConfFile: filepath.Join(c.tools.Root, "harness", "pg", "postgresql.exact.conf"),
		Port:     pgPort, Locale: c.locale, LogPath: filepath.Join(c.runDir, "postgres.log"), Preload: c.preload,
	}
	if err := pgctl.Initdb(ctx, c.pgCfg); err != nil {
		return err
	}
	pg, err := pgctl.Start(ctx, c.pgCfg)
	if err != nil {
		return err
	}
	defer func() {
		if pg != nil {
			_ = pg.Stop()
		}
	}()
	db, err := pgx.Connect(ctx, pg.DatabaseURL())
	if err != nil {
		return err
	}
	defer func() { _ = db.Close(ctx) }()

	now, err := pg.Now(ctx)
	c.rep.add("t0/postgres now()", t0, now, err)
	pt, err := c.runProbe(ctx)
	c.rep.add("t0/hsclockprobe", t0, pt, err)

	py, err := c.startPython(ctx, pg.DatabaseURL(), proc.SabotageNone)
	if err != nil {
		return err
	}
	defer func() {
		if py != nil {
			_ = py.Stop()
		}
	}()
	d, err := py.Date(ctx)
	c.rep.add("t0/python Date header", t0, d, err)

	if err := createBank(ctx, py.BaseURL, "clock-a"); err != nil {
		return err
	}
	ca, err := bankCreatedAt(ctx, db, "clock-a")
	c.rep.add("t0/banks.created_at", t0, ca, err)

	if err := retainUndated(ctx, py.BaseURL, "clock-a"); err != nil {
		return err
	}
	u, err := undatedUnits(ctx, db, "clock-a")
	c.rep.add("t0/memory_units.event_date", t0, u.firstEvent, err)
	c.rep.add("t0/python = db (created_at)", u.firstEvent, u.createdMin, err)
	c.rep.add("t0/created_at one instant", u.createdMin, u.createdMax, err)

	if err := clock.WriteFile(c.clockFile, t1); err != nil {
		return err
	}
	now, err = pg.Now(ctx)
	c.rep.add("t1/postgres now()", t1, now, err)
	pt, err = c.runProbe(ctx)
	c.rep.add("t1/hsclockprobe", t1, pt, err)
	err = py.VerifyClock(ctx, c.clockFile, 5*time.Second)
	d, derr := py.Date(ctx)
	c.rep.add("t1/python Date header", t1, d, errors.Join(err, derr))
	if err := createBank(ctx, py.BaseURL, "clock-b"); err != nil {
		return err
	}
	cb, err := bankCreatedAt(ctx, db, "clock-b")
	c.rep.add("t1/banks.created_at", t1, cb, err)

	// H2: the same launches with the preload defeated must be refused.
	err = py.Stop()
	py = nil
	if err != nil {
		return err
	}
	bad, err := c.startPython(ctx, pg.DatabaseURL(), proc.DefaultSabotage())
	if bad != nil {
		_ = bad.Stop()
	}
	c.rep.refused("h2/python "+string(proc.DefaultSabotage()), err)

	err = pg.Stop()
	pg = nil
	if err != nil {
		return err
	}
	badCfg := c.pgCfg
	badCfg.Sabotage = proc.DefaultSabotage()
	badPG, err := pgctl.Start(ctx, badCfg)
	if badPG != nil {
		_ = badPG.Stop()
	}
	c.rep.refused("h2/postgres "+string(proc.DefaultSabotage()), err)
	return nil
}

func (c *clockRun) startPython(ctx context.Context, dbURL string, sab proc.Sabotage) (*proc.Server, error) {
	port, err := pgctl.FreePort()
	if err != nil {
		return nil, err
	}
	cache, err := c.tools.flashrankCache()
	if err != nil {
		return nil, err
	}
	env, err := c.profile.Expand(map[string]string{
		"HSRUN_PORT": strconv.Itoa(port), "HSRUN_DATABASE_URL": dbURL, "HSRUN_PROXY_URL": c.proxy,
		"HSRUN_FLASHRANK_CACHE": cache,
	})
	if err != nil {
		return nil, err
	}
	name := "python"
	if sab != proc.SabotageNone {
		name += "-" + string(sab)
	}
	return proc.StartServer(ctx, proc.ServerSpec{
		Name: name, Path: c.tools.RefPy, Args: []string{"-m", "hindsight_api.main"},
		Env: append(baseEnv(), env...), WorkDir: filepath.Join(c.runDir, name+"-cwd"), Port: port,
		Preload: c.preload, LogPath: filepath.Join(c.runDir, name+".log"), Sabotage: sab,
	})
}

func (c *clockRun) buildProbe(ctx context.Context) (string, error) {
	bin := filepath.Join(c.runDir, "bin", "hsclockprobe")
	cmd := exec.CommandContext(ctx, "go", "build", "-o", bin, "./cmd/hsclockprobe")
	cmd.Dir = c.tools.Root
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build hsclockprobe: %w\n%s", err, out)
	}
	return bin, nil
}

func (c *clockRun) runProbe(ctx context.Context) (time.Time, error) {
	cmd := exec.CommandContext(ctx, c.probe)
	cmd.Env = append(baseEnv(), clock.EnvFile+"="+c.clockFile)
	out, err := cmd.Output()
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339Nano, strings.TrimSpace(string(out)))
}

var httpClient = &http.Client{Timeout: 10 * time.Minute}

func call(ctx context.Context, method, url string, body any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %d %s", method, url, resp.StatusCode, respBody)
	}
	return nil
}

func createBank(ctx context.Context, base, bank string) error {
	return call(ctx, http.MethodPut, base+"/v1/default/banks/"+bank, map[string]any{})
}

// retainUndated stores one item without a timestamp, synchronously: Python fills event_date with
// its own now() (orchestrator _build_contents).
func retainUndated(ctx context.Context, base, bank string) error {
	return call(ctx, http.MethodPost, base+"/v1/default/banks/"+bank+"/memories", map[string]any{
		"items": []map[string]any{{"content": "Alice moved to Berlin and opened a small bakery near the river."}},
	})
}

func bankCreatedAt(ctx context.Context, db *pgx.Conn, bank string) (time.Time, error) {
	var t time.Time
	err := db.QueryRow(ctx, "SELECT created_at FROM banks WHERE bank_id = $1", bank).Scan(&t)
	return t, err
}

type unitTimes struct {
	firstEvent, createdMin, createdMax time.Time
}

// undatedUnits reads the bank's world facts. Python stamps fact i with event_date + i*10 ms
// (fact_extraction SECONDS_PER_FACT), so fact 0 carries Python's now() unchanged.
func undatedUnits(ctx context.Context, db *pgx.Conn, bank string) (unitTimes, error) {
	var u unitTimes
	var n int
	err := db.QueryRow(ctx, `SELECT count(*), min(event_date), min(created_at), max(created_at)
		FROM memory_units WHERE bank_id = $1 AND fact_type = 'world'`, bank).Scan(&n, &u.firstEvent, &u.createdMin, &u.createdMax)
	if err == nil && n == 0 {
		err = errors.New("retain stored no world facts")
	}
	return u, err
}
