// Command specdiff checks docs/routes.tsv and the httpdiff observations against the served OpenAPI
// snapshot (plan phase 1 G1.5).
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/harness/specdiff"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "specdiff:", err)
		os.Exit(1)
	}
}

type report struct {
	Completeness []string       `json:"completeness"`
	Observations []string       `json:"observations"`
	Stats        specdiff.Stats `json:"stats"`
}

func run() error {
	spec := flag.String("spec", "testdata/openapi/served.json", "served OpenAPI snapshot (C3)")
	routes := flag.String("routes", "docs/routes.tsv", "route table")
	observed := flag.String("observed", "", "httpdiff output directory (observations.jsonl); empty: completeness only")
	check := flag.String("check", "implemented", "route statuses whose observations are checked, comma-separated, or all")
	sides := flag.String("sides", "A,B", "observation sides to check")
	out := flag.String("out", "", "write the report as JSON to this file")
	flag.Parse()
	s, err := specdiff.LoadSpec(*spec)
	if err != nil {
		return err
	}
	rs, err := specdiff.LoadRoutes(*routes)
	if err != nil {
		return err
	}
	rep := report{Completeness: specdiff.Completeness(s, rs)}
	if *observed != "" {
		all, err := specdiff.LoadObservations(filepath.Join(*observed, "observations.jsonl"))
		if err != nil {
			return err
		}
		want := strings.Split(*sides, ",")
		obs := all[:0]
		for _, o := range all {
			for _, w := range want {
				if strings.TrimSpace(w) == o.Side {
					obs = append(obs, o)
				}
			}
		}
		var statuses []string
		if *check != "all" {
			statuses = strings.Split(*check, ",")
		}
		rep.Observations, rep.Stats = specdiff.CheckObservations(s, rs, obs, statuses)
	}
	for _, v := range rep.Completeness {
		fmt.Println("route table:", v)
	}
	for _, v := range rep.Observations {
		fmt.Println("observed:", v)
	}
	fmt.Printf("specdiff: %d route-table violations; %d observations, %d checked on %d operations (%d bodies validated, %d unrouted), %d violations\n",
		len(rep.Completeness), rep.Stats.Observations, rep.Stats.Checked, rep.Stats.Operations, rep.Stats.Validated,
		rep.Stats.Unrouted, len(rep.Observations))
	if *out != "" {
		b, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(*out, append(b, '\n'), 0o644); err != nil {
			return err
		}
	}
	if len(rep.Completeness)+len(rep.Observations) > 0 {
		return errors.New("violations found")
	}
	return nil
}
