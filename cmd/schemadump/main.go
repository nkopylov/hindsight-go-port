// Command schemadump prints the canonical pg_dump --schema-only of a database (03 §7) or the
// catalog fingerprint of one schema.
//
//	schemadump --url URL [--schema S]... [--exclude-schema S]...
//	schemadump --file dump.sql
//	schemadump --url URL --fingerprint [--with-banks] [--schema S]
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/schema/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/schemadump"
)

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "schemadump:", err)
		os.Exit(1)
	}
}

func run() error {
	var schemas, excludes list
	url := flag.String("url", "", "libpq URL of the database")
	file := flag.String("file", "", "canonicalise this plain pg_dump instead (per-bank uids → <BANKUID>)")
	fp := flag.Bool("fingerprint", false, "print the catalog fingerprint of --schema (default public)")
	withBanks := flag.Bool("with-banks", false, "--fingerprint: add the per-bank HNSW index lines (testdata/schema/familyclaw.fingerprint)")
	pgBin := flag.String("pg-bin", "", "Postgres bin directory (default: the harness PG 18.7)")
	flag.Var(&schemas, "schema", "dump only this schema (repeatable)")
	flag.Var(&excludes, "exclude-schema", "do not dump this schema (repeatable)")
	flag.Parse()
	ctx := context.Background()

	if *file != "" {
		raw, err := os.ReadFile(*file)
		if err != nil {
			return err
		}
		out, err := schemadump.Canonical(raw, nil)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(out)
		return err
	}
	if *url == "" {
		return fmt.Errorf("--url or --file is required")
	}
	conn, err := pgx.Connect(ctx, *url)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()

	if *fp {
		s := "public"
		if len(schemas) > 1 {
			return fmt.Errorf("--fingerprint takes one --schema")
		} else if len(schemas) == 1 {
			s = schemas[0]
		}
		fingerprint := catalog.Fingerprint
		if *withBanks {
			fingerprint = catalog.FingerprintWithBanks
		}
		text, sum, err := fingerprint(ctx, conn, s)
		if err != nil {
			return err
		}
		fmt.Printf("%ssha256\t%s\n", text, sum)
		return nil
	}
	if *pgBin == "" {
		if *pgBin, err = pgctl.FindBinDir(); err != nil {
			return err
		}
	}
	var args []string
	for _, s := range schemas {
		args = append(args, "--schema="+s)
	}
	for _, s := range excludes {
		args = append(args, "--exclude-schema="+s)
	}
	banks, err := schemadump.LoadBankNames(ctx, conn)
	if err != nil {
		return err
	}
	raw, err := schemadump.Run(ctx, *pgBin, *url, args...)
	if err != nil {
		return err
	}
	out, err := schemadump.Canonical(raw, banks)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(out)
	return err
}
