package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/harness/scenario"
)

// validateCmd: hsrun validate --scenarios DIR|FILE[,...] — every scenario under the paths parses (schema,
// step kinds, fault rules and barriers) and passes the corpus rules of lint-corpus (plan P4.1).
func validateCmd(args []string) error {
	fs := flag.NewFlagSet("validate", flag.ExitOnError)
	var paths stringsFlag
	fs.Var(&paths, "scenarios", "scenario directory or file (repeatable, comma-separated)")
	root := fs.String("corpus", "corpus", "corpus root the lint rules run over")
	_ = fs.Parse(args)
	files, err := scenarioFiles(paths)
	if err != nil {
		return err
	}
	steps := 0
	for _, f := range files {
		sc, err := scenario.Load(f)
		if err != nil {
			return err
		}
		steps += len(sc.Steps)
	}
	rep, err := scenario.Lint(*root)
	if err != nil {
		return err
	}
	problems := problemsFor(rep.Problems, files)
	for _, p := range problems {
		fmt.Println(p)
	}
	fmt.Printf("%d scenarios, %d steps\n", len(files), steps)
	if n := len(problems); n > 0 {
		return fmt.Errorf("%d problems", n)
	}
	fmt.Println("ok")
	return nil
}

// problemsFor keeps the lint problems located in one of files ("<path>" or "<path> <step>"), compared as
// absolute paths so a --scenarios path need not be spelled like the lint root.
func problemsFor(problems []scenario.Problem, files []string) []scenario.Problem {
	want := map[string]bool{}
	for _, f := range files {
		if abs, err := filepath.Abs(f); err == nil {
			want[abs] = true
		}
	}
	var out []scenario.Problem
	for _, p := range problems {
		path, _, _ := strings.Cut(p.Where, " ")
		if abs, err := filepath.Abs(path); err == nil && want[abs] {
			out = append(out, p)
		}
	}
	return out
}

// scenarioFiles expands --scenarios entries (comma-separated files or directories) to *.yaml paths.
func scenarioFiles(entries []string) ([]string, error) {
	var files []string
	for _, e := range entries {
		for _, p := range strings.Split(e, ",") {
			p = filepath.Clean(p)
			st, err := os.Stat(p)
			if err != nil {
				return nil, err
			}
			if !st.IsDir() {
				files = append(files, p)
				continue
			}
			err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() && filepath.Ext(path) == ".yaml" {
					files = append(files, path)
				}
				return err
			})
			if err != nil {
				return nil, err
			}
		}
	}
	if len(files) == 0 {
		return nil, errors.New("validate: no scenario files (--scenarios)")
	}
	return files, nil
}
