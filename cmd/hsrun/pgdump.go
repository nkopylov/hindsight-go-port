package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/jackc/pgx/v5"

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
	_ = fs.Parse(args)
	if *pgdata == "" || *out == "" {
		return errors.New("usage: hsrun pg-dump --pgdata DIR --out FILE")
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
	_ = cp.Close(ctx)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, filepath.Join(bin, "pg_dump"), "-Fc", "--no-owner", "--no-privileges",
		"-f", *out, "-d", pg.URL(copyDB))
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
