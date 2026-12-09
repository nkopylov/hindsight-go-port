package main

import (
	"flag"
	"fmt"
	"maps"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/harness/scenario"
)

// lintCorpusCmd: hsrun lint-corpus [dir] — corpus rules of plans P0.14 and P2.1 (scenario.Lint). A
// corpus directory (corpus/retain) lints the whole corpus it belongs to.
func lintCorpusCmd(args []string) error {
	fs := flag.NewFlagSet("lint-corpus", flag.ExitOnError)
	_ = fs.Parse(args)
	root := "corpus"
	if fs.NArg() > 0 {
		root = fs.Arg(0)
	}
	rep, err := scenario.Lint(root)
	if err != nil {
		return err
	}
	for _, p := range rep.Problems {
		fmt.Println(p)
	}
	fmt.Printf("%d scenarios, %d steps, %d hermes steps checked against SDK captures, %d banks\n",
		rep.Scenarios, rep.Steps, rep.Hermes, len(rep.Banks))
	for _, d := range slices.Sorted(maps.Keys(rep.Dirs)) {
		mark := ""
		if d == rep.Dir {
			mark = " (named)"
		}
		fmt.Printf("%s/: %d scenarios%s\n", d, rep.Dirs[d], mark)
	}
	for _, f := range slices.Sorted(maps.Keys(rep.Queries)) {
		fmt.Printf("queries/%s: %d\n", f, rep.Queries[f])
	}
	if len(rep.Problems) > 0 {
		return fmt.Errorf("%d problems", len(rep.Problems))
	}
	fmt.Println("ok")
	return nil
}
