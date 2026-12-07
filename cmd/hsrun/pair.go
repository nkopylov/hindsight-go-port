package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/harness/scenario"
)

// pair: two servers under test (plan phase 1 §4.0), each on its own Postgres restored from the same
// pg_dump seed (or, with --shared-db, both on side A's Postgres), all under one clock file; the command after "--" talks to both (httpdiff and the
// Python-vs-Go tests never start servers themselves). LLM calls are refused (mock provider only);
// embeddings go to devstub on loopback.

type pairSide struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	URL         string `json:"url"`
	DatabaseURL string `json:"database_url"`
	Dir         string `json:"dir"`

	pg  *pgctl.Server
	srv *proc.Server
}

type pairRun struct {
	Profile   string            `json:"profile"`
	Seed      string            `json:"seed,omitempty"`
	SharedDB  bool              `json:"shared_db,omitempty"`
	T0        string            `json:"t0,omitempty"`
	Overrides map[string]string `json:"overrides,omitempty"`
	Sides     []*pairSide       `json:"sides"`
	Command   []string          `json:"command"`
	ExitCode  int               `json:"exit_code"`
	Seconds   float64           `json:"seconds"`
	Error     string            `json:"error,omitempty"`
}

func pairCmd(args []string) error {
	fs := flag.NewFlagSet("pair", flag.ExitOnError)
	profile := fs.String("profile", "p1-ref", "env profile in harness/profiles (LLM provider mock)")
	servers := fs.String("server", "python,go", "servers A,B: python | go")
	seed := fs.String("seed", "", "pg_dump -Fc archive restored into both databases before the servers start")
	out := fs.String("out", "", "output directory, recreated and kept (default: a temporary directory under runs/, removed on success)")
	goBin := fs.String("go-bin", "", "the Go server binary (default: go build ./cmd/hindsight-api)")
	t0 := fs.String("t0", scenario.DefaultT0, "clock-file start (harness-clock profiles)")
	locale := fs.String("pg-locale", "en_US.UTF-8", "initdb locale")
	keepPG := fs.Bool("keep-pgdata", false, "keep both pgdata directories")
	sharedDB := fs.Bool("shared-db", false, "side B runs on side A's Postgres (A starts first and bootstraps the schema)")
	sets := setFlag{}
	fs.Var(sets, "set", "server env override KEY=VALUE for both sides (repeatable; empty value removes the key)")
	_ = fs.Parse(args)
	command := fs.Args()
	kinds := strings.Split(*servers, ",")
	if len(command) == 0 || len(kinds) != 2 {
		return errors.New("usage: hsrun pair [--profile P] [--server A,B] [--seed DUMP] [flags] -- command [args...]")
	}
	for _, k := range kinds {
		if err := checkKind(k); err != nil {
			return err
		}
	}
	tl, errs := findTools()
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	prof, err := proc.LoadProfile(filepath.Join(tl.Root, "harness", "profiles"), *profile)
	if err != nil {
		return err
	}
	if p := prof.Vals["HINDSIGHT_API_LLM_PROVIDER"]; p != "mock" {
		return fmt.Errorf("profile %s: LLM provider %q; pair runs only the mock provider (no paid calls)", *profile, p)
	}
	var start time.Time
	switch prof.Meta("CLOCK") {
	case "file":
		if start, err = clock.Parse(*t0); err != nil {
			return fmt.Errorf("--t0: %w", err)
		}
	case "real":
	default:
		return fmt.Errorf("profile %s: HSRUN_CLOCK must be file or real", *profile)
	}
	seedPath := *seed
	if seedPath != "" {
		if seedPath, err = filepath.Abs(seedPath); err != nil {
			return err
		}
	}
	outDir, temp := *out, *out == ""
	if temp {
		if err := os.MkdirAll(filepath.Join(tl.Root, "runs"), 0o755); err != nil {
			return err
		}
		if outDir, err = os.MkdirTemp(filepath.Join(tl.Root, "runs"), "pair-"); err != nil {
			return err
		}
	} else {
		if outDir, err = filepath.Abs(outDir); err != nil {
			return err
		}
		if err := os.RemoveAll(outDir); err != nil {
			return err
		}
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return err
		}
	}
	rec := &pairRun{Profile: *profile, Seed: seedPath, SharedDB: *sharedDB, Overrides: sets, Command: command, ExitCode: -1}
	if !start.IsZero() {
		rec.T0 = clock.Format(start)
	}
	ctx, stop := signalContext()
	defer stop()
	began := clock.MonoNow()
	runErr := pairInner(ctx, tl, prof, rec, kinds, outDir, start, *goBin, *locale, sets, *keepPG)
	rec.Seconds = clock.Since(began).Seconds()
	if runErr != nil {
		rec.Error = runErr.Error()
	}
	if err := writeFile(filepath.Join(outDir, "pair.json"), rec); err != nil {
		runErr = errors.Join(runErr, err)
	}
	if runErr == nil && temp {
		return os.RemoveAll(outDir)
	}
	fmt.Printf("pair: exit %d, %.0f s (%s)\n", rec.ExitCode, rec.Seconds, filepath.Join(outDir, "pair.json"))
	return runErr
}

func pairInner(ctx context.Context, tl *tools, prof *proc.Profile, rec *pairRun, kinds []string, outDir string,
	start time.Time, goBinFlag, locale string, sets map[string]string, keepPG bool) (err error) {
	var pre *proc.Preload
	pgConf := "postgresql.prod.conf"
	clockFile := filepath.Join(outDir, "clock.txt")
	if !start.IsZero() {
		if err := clock.WriteFile(clockFile, start); err != nil {
			return err
		}
		pre = &proc.Preload{Lib: tl.Faketime, Shim: tl.Shim, ClockFile: clockFile}
		pgConf = "postgresql.exact.conf"
	}
	var goBin, cache string
	for _, k := range kinds {
		switch {
		case k == kindGo && goBin == "":
			if goBin, err = tl.goBinary(ctx, goBinFlag); err != nil {
				return err
			}
		case k == kindPython && cache == "":
			if cache, err = tl.flashrankCache(); err != nil {
				return err
			}
		}
	}
	devstub, devURL, err := tl.startDevstub(ctx, outDir)
	if devstub != nil {
		defer func() { _ = devstub.Stop(syscall.SIGTERM, 5*time.Second) }()
	}
	if err != nil {
		return err
	}
	proxyURL := strings.TrimSuffix(devURL, "/v1")

	for i, k := range kinds {
		name := string(rune('a'+i)) + "-" + k
		side := &pairSide{Name: strings.ToUpper(name[:1]), Kind: k, Dir: filepath.Join(outDir, name)}
		rec.Sides = append(rec.Sides, side)
		if err := os.MkdirAll(side.Dir, 0o755); err != nil {
			return err
		}
		if rec.SharedDB && i > 0 {
			side.DatabaseURL = rec.Sides[0].DatabaseURL
		} else {
			pgPort, err := pgctl.FreePort()
			if err != nil {
				return err
			}
			pgCfg := pgctl.Config{BinDir: tl.PGBin, DataDir: filepath.Join(side.Dir, "pgdata"),
				ConfFile: filepath.Join(tl.Root, "harness", "pg", pgConf), Port: pgPort, Locale: locale,
				LogPath: filepath.Join(side.Dir, "postgres.log"), Preload: pre}
			if err := pgctl.Initdb(ctx, pgCfg); err != nil {
				return err
			}
			if side.pg, err = pgctl.Start(ctx, pgCfg); err != nil {
				return err
			}
			defer func() {
				err = errors.Join(err, side.pg.Stop())
				if !keepPG {
					err = errors.Join(err, os.RemoveAll(pgCfg.DataDir))
				}
			}()
			side.DatabaseURL = side.pg.DatabaseURL()
			if rec.Seed != "" {
				if err := pgRestore(ctx, tl.PGBin, side.DatabaseURL, rec.Seed, filepath.Join(side.Dir, "pg_restore.log")); err != nil {
					return err
				}
			}
		}
		port, err := pgctl.FreePort()
		if err != nil {
			return err
		}
		env, err := prof.Expand(map[string]string{
			"HSRUN_PORT": strconv.Itoa(port), "HSRUN_DATABASE_URL": side.DatabaseURL, "HSRUN_PROXY_URL": proxyURL,
			"HSRUN_FLASHRANK_CACHE": cache,
		})
		if err != nil {
			return err
		}
		env = applyOverrides(env, sets)
		if side.srv, err = tl.startSUT(ctx, sutSpec{Kind: k, Name: k, Dir: side.Dir, Env: env, Port: port, Pre: pre,
			GoBin: goBin, Maintenance: prof.Meta("MAINTENANCE")}); err != nil {
			return fmt.Errorf("side %s: %w", side.Name, err)
		}
		defer func() { err = errors.Join(err, side.srv.Stop()) }()
		side.URL = side.srv.BaseURL
		fmt.Printf("pair: side %s %s %s (db %s)\n", side.Name, k, side.URL, side.DatabaseURL)
	}

	a, b := rec.Sides[0], rec.Sides[1]
	vars := map[string]string{
		"HSRUN_A_URL": a.URL, "HSRUN_B_URL": b.URL, "HSRUN_A_KIND": a.Kind, "HSRUN_B_KIND": b.Kind,
		"HS_PY_URL": a.URL, "HS_GO_URL": b.URL,
		"HSRUN_A_DATABASE_URL": a.DatabaseURL, "HSRUN_B_DATABASE_URL": b.DatabaseURL,
		"HSRUN_PAIR_DIR": outDir, "HSRUN_CLOCK_FILE": "", "HSRUN_T0": rec.T0,
	}
	if pre != nil {
		vars["HSRUN_CLOCK_FILE"] = clockFile
	}
	cmd := exec.CommandContext(ctx, rec.Command[0], rec.Command[1:]...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(e string) bool {
		k, _, _ := strings.Cut(e, "=")
		_, ours := vars[k]
		return ours
	})
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range vars {
			if !yield(k) {
				return
			}
		}
	}) {
		cmd.Env = append(cmd.Env, k+"="+vars[k])
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmdErr := cmd.Run()
	if cmd.ProcessState != nil {
		rec.ExitCode = cmd.ProcessState.ExitCode()
	}
	if cmdErr != nil {
		cmdErr = fmt.Errorf("%s: %w", strings.Join(rec.Command, " "), cmdErr)
	}
	for _, s := range rec.Sides {
		if exit := s.srv.ExitErr(); exit != nil {
			cmdErr = errors.Join(cmdErr, fmt.Errorf("side %s died during the command: %w", s.Name, exit))
		}
	}
	return cmdErr
}
