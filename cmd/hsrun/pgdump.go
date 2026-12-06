package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/dump"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
)

// pg-dump: a pg_dump -Fc archive of a stopped run's pgdata (plan P0.23: the source database of the
// production-mode calibration, restored by hsrun serve --restore). The dump is taken from a template copy
// without the harness schema, so the restored database has no _status_log trigger.
func pgDumpCmd(args []string) error {
	fs := flag.NewFlagSet("pg-dump", flag.ExitOnError)
	pgdata := fs.String("pgdata", "", "data directory of a stopped harness cluster (required)")
	out := fs.String("out", "", "archive to write (required)")
	db := fs.String("db", "hindsight", "database to dump")
	locale := fs.String("pg-locale", "en_US.UTF-8", "locale the cluster was created with")
	var sqlFiles stringsFlag
	fs.Var(&sqlFiles, "sql", "SQL file run on the dumped copy before pg_dump, in order (repeatable)")
	hsdumpOut := fs.String("hsdump", "", "also write the canonical dump (hsdump) of the copy to this directory")
	t0 := fs.String("t0", "", "--hsdump: the run's initial clock-file value")
	uncompressed := fs.Bool("uncompressed", false, "pg_dump -Z0: table data stays readable to the private-data guard")
	_ = fs.Parse(args)
	if *hsdumpOut != "" && *t0 == "" {
		return errors.New("--hsdump needs --t0")
	}
	if *pgdata == "" || *out == "" {
		return errors.New("usage: hsrun pg-dump --pgdata DIR --out FILE [--sql FILE]... [--hsdump DIR --t0 T]")
	}
	bin, err := pgctl.FindBinDir()
	if err != nil {
		return err
	}
	port, err := pgctl.FreePort()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		return err
	}
	ctx := context.Background()
	pg, err := pgctl.Start(ctx, pgctl.Config{BinDir: bin, DataDir: *pgdata, Port: port, Locale: *locale,
		Database: *db, LogPath: *out + ".postgres.log"})
	if err != nil {
		return err
	}
	defer func() { _ = pg.Stop() }()

	const copyDB = "hsrun_pg_dump"
	conn, err := pgx.Connect(ctx, pg.URL("postgres"))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	ident := pgx.Identifier{copyDB}.Sanitize()
	for _, q := range []string{"DROP DATABASE IF EXISTS " + ident,
		"CREATE DATABASE " + ident + " TEMPLATE " + pgx.Identifier{*db}.Sanitize()} {
		if _, err := conn.Exec(ctx, q); err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	defer func() { _, _ = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+ident) }()
	cp, err := pgx.Connect(ctx, pg.URL(copyDB))
	if err != nil {
		return err
	}
	_, err = cp.Exec(ctx, "DROP SCHEMA IF EXISTS harness CASCADE")
	if err == nil {
		err = applySQL(ctx, cp, sqlFiles)
	}
	if err == nil && *hsdumpOut != "" {
		err = writeHsdump(ctx, cp, *t0, *hsdumpOut)
	}
	_ = cp.Close(ctx)
	if err != nil {
		return err
	}
	dumpArgs := []string{"-Fc", "--no-owner", "--no-privileges", "-f", *out, "-d", pg.URL(copyDB)}
	if *uncompressed {
		dumpArgs = append(dumpArgs, "-Z0")
	}
	cmd := exec.CommandContext(ctx, filepath.Join(bin, "pg_dump"), dumpArgs...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "TZ=UTC"}
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("pg_dump: %w\n%s", err, b)
	}
	fmt.Printf("pg-dump: %s\n", *out)
	return nil
}

// pgRestore loads a pg_dump -Fc archive into url; the output goes to logPath.
func pgRestore(ctx context.Context, bin, url, archive, logPath string) error {
	cmd := exec.CommandContext(ctx, filepath.Join(bin, "pg_restore"), "--no-owner", "--no-privileges",
		"--exit-on-error", "-d", url, archive)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "TZ=UTC"}
	b, err := cmd.CombinedOutput()
	if werr := os.WriteFile(logPath, b, 0o644); werr != nil && err == nil {
		err = werr
	}
	if err != nil {
		return fmt.Errorf("pg_restore %s: %w (see %s)", archive, err, logPath)
	}
	return nil
}

type stringsFlag []string

func (s *stringsFlag) String() string     { return strings.Join(*s, ",") }
func (s *stringsFlag) Set(v string) error { *s = append(*s, v); return nil }

// applySQL runs each file in one transaction of its own.
func applySQL(ctx context.Context, conn *pgx.Conn, files []string) error {
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(b)); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("%s: %w", f, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

func writeHsdump(ctx context.Context, conn *pgx.Conn, t0s, out string) error {
	t0, err := clock.Parse(t0s)
	if err != nil {
		return fmt.Errorf("--t0: %w", err)
	}
	root, err := repoRoot()
	if err != nil {
		return err
	}
	cfg, err := dump.LoadConfig(filepath.Join(root, "harness", "dump", "tables.yaml"))
	if err != nil {
		return err
	}
	res, err := dump.Dump(ctx, conn, dump.Options{Schema: "public", T0: t0, Config: cfg})
	if err != nil {
		return err
	}
	return res.Write(out)
}
