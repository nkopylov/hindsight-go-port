package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/invariants"
)

// invariantsCmd runs harness/sql/invariants in a read-only transaction (plan P0.9, gate G0.11).
func invariantsCmd(args []string) error {
	fs := flag.NewFlagSet("invariants", flag.ExitOnError)
	url := fs.String("url", "", "libpq URL of the database (required)")
	phase := fs.String("phase", "", "after-quiescence: also run I9 and the future next_retry_at check")
	clockFile := fs.String("clock-file", "", "harness clock file for harness.now (default: the database's now())")
	dims := fs.Int("dims", 1536, "embedding dimension of the profile")
	vecIdx := fs.Bool("vector-indexes", false, "the server ran with VECTOR_INDEX_MIN_ROWS=0 (production default)")
	lazyIdx := fs.Bool("lazy-vector-indexes", false, "the server ran with VECTOR_INDEX_MIN_ROWS >= 1e9 (exact profiles)")
	schemas := fs.String("schema", "", "comma-separated schemas (default: every schema with Hindsight tables)")
	jsonOut := fs.String("json", "", "also write the report as JSON to this file")
	violations := fs.Bool("violations", false, "print only FAIL and WARN results, one JSON object per line (systest hook)")
	install := fs.Bool("install-status-log", false, "install harness._status_log and its trigger (harness databases only), then exit")
	prod := fs.Bool("prod", false, "the production set (cmd/hsinvariants): read-only session, quiescence taken from the queue; only --url, --out and --wait apply")
	out := fs.String("out", "", "with --prod: write the report as JSON to this file")
	wait := fs.Duration("wait", 0, "with --prod: keep trying to connect for this long")
	_ = fs.Parse(args)
	if *url == "" {
		return errors.New("invariants: --url is required")
	}
	if *prod {
		return invariants.ProdCheck(context.Background(), invariants.ProdOptions{URL: *url, Out: *out, Wait: *wait}, os.Stdout)
	}
	root, err := repoRoot()
	if err != nil {
		return err
	}
	suite, err := invariants.LoadSuite(filepath.Join(root, "harness", "sql"))
	if err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, *url)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	if *install {
		return invariants.InstallStatusLog(ctx, conn, suite)
	}
	opts := invariants.Options{Phase: *phase, Dims: *dims, VectorIndexes: *vecIdx, LazyVectorIndexes: *lazyIdx}
	if *phase != "" && *phase != invariants.PhaseAfterQuiescence {
		return errors.New("invariants: --phase must be empty or " + invariants.PhaseAfterQuiescence)
	}
	if *schemas != "" {
		opts.Schemas = strings.Split(*schemas, ",")
	}
	if *clockFile != "" {
		c, err := clock.NewFile(*clockFile)
		if err != nil {
			return err
		}
		if opts.Now, err = c.Read(); err != nil {
			return err
		}
	}
	rep, err := invariants.Run(ctx, conn, suite, opts)
	if err != nil {
		return err
	}
	if *violations {
		enc := json.NewEncoder(os.Stdout)
		for _, res := range rep.Results {
			if st := res.Status(); st == "FAIL" || st == "WARN" {
				if err := enc.Encode(struct {
					Status string `json:"status"`
					invariants.Result
				}{st, res}); err != nil {
					return err
				}
			}
		}
	} else if err := rep.WriteText(os.Stdout); err != nil {
		return err
	}
	if *jsonOut != "" {
		b, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(*jsonOut, append(b, '\n'), 0o644); err != nil {
			return err
		}
	}
	if !rep.OK {
		return errors.New("invariants violated")
	}
	return nil
}
