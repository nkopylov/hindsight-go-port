// Command upstreamdiff classifies an upstream Hindsight range for the monthly catch-up (plan phase 6, P6.19):
// commits and files of the server package mapped to port areas, new alembic revisions, prompt, openapi.json,
// config.py and Hermes-plugin changes, and a proposal per commit. It only reads git.
//
//	go run ./tools/upstreamdiff --from v1.2.1 --to v1.3.0 --out out/p6/upstream
//
// Exit 0: report written. Exit 1: an error, or files no area covers (the report is still written).
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/harness/specdiff"
)

func main() {
	code, err := run(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "upstreamdiff:", err)
	}
	os.Exit(code)
}

func fileRef(r string) string {
	return strings.NewReplacer("/", "_", ":", "_", " ", "_").Replace(r)
}

func run(args []string) (int, error) {
	fs := flag.NewFlagSet("upstreamdiff", flag.ContinueOnError)
	repo := fs.String("repo", "reference", "upstream git checkout")
	from := fs.String("from", "", "base ref (the current pin)")
	to := fs.String("to", "", "target ref")
	out := fs.String("out", "out/p6/upstream", "output directory")
	areaMap := fs.String("area-map", "harness/upstream/area-map.yaml", "area map")
	lock := fs.String("prompts-lock", "prompts/manifest.lock.json", "phase-0 prompt lock")
	manifest := fs.String("prompts-manifest", "prompts/manifest.yaml", "prompt manifest (check_modules)")
	routesPath := fs.String("routes", "docs/routes.tsv", "route table")
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	if *from == "" || *to == "" {
		return 2, fmt.Errorf("--from and --to are required")
	}
	m, err := LoadAreaMap(*areaMap)
	if err != nil {
		return 1, err
	}
	pr, err := LoadPrompts(*lock, *manifest, m)
	if err != nil {
		return 1, err
	}
	routes, err := specdiff.LoadRoutes(*routesPath)
	if err != nil {
		return 1, err
	}
	a, err := Analyze(Options{Repo: *repo, From: *from, To: *to, AreaMap: m, Prompts: pr, Routes: routes})
	if err != nil {
		return 1, err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return 1, err
	}
	base := filepath.Join(*out, "upstream-"+fileRef(*from)+"-"+fileRef(*to))
	if err := os.WriteFile(base+".md", []byte(a.Markdown(m)), 0o644); err != nil {
		return 1, err
	}
	js, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return 1, err
	}
	if err := os.WriteFile(base+".json", append(js, '\n'), 0o644); err != nil {
		return 1, err
	}
	fmt.Printf("upstreamdiff: %s..%s: %d commits, %d files, %d unknown, %d new revisions (%s), %d prompts, %d openapi ops -> %s.md\n",
		*from, *to, len(a.Commits), len(a.Files), len(a.Unknown), len(a.NewRevisions),
		strings.Join(revIDs(a.NewRevisions), ","), len(a.Prompts), a.openAPIOps(), base)
	if len(a.Unknown) > 0 {
		return 1, fmt.Errorf("%d files outside harness/upstream/area-map.yaml: %s", len(a.Unknown),
			strings.Join(a.Unknown, ", "))
	}
	return 0, nil
}
