// Command hsdump writes the canonical dump of a Hindsight database (research note 14 §8).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/harness/dump"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "dump":
		err = dumpCmd(os.Args[2:])
	case "diff":
		err = diffCmd(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "hsdump:", err)
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: hsdump dump --db URL --t0 RFC3339 --out DIR [--schema public] [--tables harness/dump/tables.yaml]")
	fmt.Fprintln(os.Stderr, "       hsdump diff [--tables harness/dump/tables.yaml] [--cross-platform] DIR_A DIR_B   (exit 1 if the dumps differ)")
	os.Exit(2)
}

func dumpCmd(args []string) error {
	fs := flag.NewFlagSet("dump", flag.ExitOnError)
	db := fs.String("db", "", "postgresql:// URL of the database to dump")
	schema := fs.String("schema", "public", "schema of the profile (HINDSIGHT_API_DATABASE_SCHEMA)")
	t0s := fs.String("t0", "", "initial harness clock value (RFC 3339)")
	tablesFile := fs.String("tables", "harness/dump/tables.yaml", "table policies")
	out := fs.String("out", "", "output directory")
	_ = fs.Parse(args)
	if *db == "" || *t0s == "" || *out == "" {
		return errors.New("dump: --db, --t0 and --out are required")
	}
	t0, err := time.Parse(time.RFC3339Nano, *t0s)
	if err != nil {
		return fmt.Errorf("--t0: %w", err)
	}
	cfg, err := dump.LoadConfig(*tablesFile)
	if err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, *db)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	res, err := dump.Dump(ctx, conn, dump.Options{Schema: *schema, T0: t0, Config: cfg})
	if err != nil {
		return err
	}
	return res.Write(*out)
}

func diffCmd(args []string) error {
	fs := flag.NewFlagSet("diff", flag.ExitOnError)
	tablesFile := fs.String("tables", "harness/dump/tables.yaml", "table policies (float_tol columns)")
	cross := fs.Bool("cross-platform", false, "dumps from different platforms: float_tol columns within 1e-6 absolute (D-XPLAT)")
	_ = fs.Parse(args)
	if fs.NArg() != 2 {
		return errors.New("diff: two dump directories required")
	}
	cfg, err := dump.LoadConfig(*tablesFile)
	if err != nil {
		return err
	}
	cfg.CrossPlatform = *cross
	a, err := dump.LoadResult(fs.Arg(0))
	if err != nil {
		return err
	}
	b, err := dump.LoadResult(fs.Arg(1))
	if err != nil {
		return err
	}
	rep, err := dump.Diff(a, b, cfg)
	if err != nil {
		return err
	}
	for _, n := range rep.Notes {
		fmt.Fprintln(os.Stderr, "note: "+n)
	}
	if !rep.Empty() {
		fmt.Print(rep.String())
		os.Exit(1)
	}
	return nil
}
