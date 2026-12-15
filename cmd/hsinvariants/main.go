// Command hsinvariants checks the invariants of a production database: read-only, with the SQL embedded, so it runs
// on a server without the repository. Exit code 1: a gate invariant has rows; 2: the check could not run.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/nkopylov/hindsight-go-port/internal/harness/invariants"
)

func main() {
	var o invariants.ProdOptions
	flag.StringVar(&o.URL, "url", "", "libpq URL of the database (required)")
	flag.StringVar(&o.Out, "out", "", "write the report as JSON to this file")
	flag.DurationVar(&o.Wait, "wait", 0, "keep trying to connect for this long")
	flag.Parse()
	if o.URL == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := invariants.ProdCheck(context.Background(), o, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "hsinvariants:", err)
		if errors.Is(err, invariants.ErrViolated) {
			os.Exit(1)
		}
		os.Exit(2)
	}
}
