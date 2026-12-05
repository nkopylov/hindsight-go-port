// Command funcscan lists the Python functions reachable from the phase-1 route handlers.
//
//	go run ./tools/funcscan          # rewrite docs/plan/phase-1-functions.tsv
//	go run ./tools/funcscan --check  # fail unless the file matches byte for byte
//
// Both modes also validate docs/plan/phase-1-functions.exclude.tsv against the list.
// The walk itself is scan.py, run with $HS_REF_PY (default .venv-ref/bin/python).
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func main() {
	check := flag.Bool("check", false, "compare with -out instead of writing it")
	out := flag.String("out", "docs/plan/phase-1-functions.tsv", "generated list")
	exclude := flag.String("exclude", "docs/plan/phase-1-functions.exclude.tsv", "hand-kept exclusions")
	roots := flag.String("roots", "tools/funcscan/roots.tsv", "phase-1 routes and STOP lines")
	ref := flag.String("ref", "reference/hindsight-api-slim/hindsight_api", "reference package dir")
	flag.Parse()
	if err := run(*check, *out, *exclude, *roots, *ref); err != nil {
		fmt.Fprintln(os.Stderr, "funcscan:", err)
		os.Exit(1)
	}
}

func run(check bool, out, exclude, roots, ref string) error {
	py := os.Getenv("HS_REF_PY")
	if py == "" {
		py = ".venv-ref/bin/python"
	}
	cmd := exec.Command(py, "-I", "tools/funcscan/scan.py", ref, roots)
	cmd.Stderr = os.Stderr
	got, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("scan.py: %w", err)
	}
	if check {
		want, err := os.ReadFile(out)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, want) {
			return fmt.Errorf("%s is stale: %s; regenerate with go run ./tools/funcscan", out, firstDiff(want, got))
		}
	} else if err := os.WriteFile(out, got, 0o644); err != nil {
		return err
	}
	if err := checkExclude(got, exclude); err != nil {
		return err
	}
	fmt.Printf("funcscan: %d functions, %s ok\n", len(rows(got)), out)
	return nil
}

func rows(tsv []byte) [][]string {
	var rs [][]string
	for _, line := range strings.Split(string(tsv), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			rs = append(rs, strings.Split(line, "\t"))
		}
	}
	return rs
}

// checkExclude requires each exclusion to name a listed function (location and symbol) once, with a reason.
func checkExclude(list []byte, path string) error {
	listed := map[string]bool{}
	for _, r := range rows(list) {
		listed[r[0]+"\t"+r[1]] = true
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for i, r := range rows(data) {
		if len(r) != 3 || strings.TrimSpace(r[2]) == "" {
			return fmt.Errorf("%s: row %d: want location\\tsymbol\\treason", path, i+1)
		}
		key := r[0] + "\t" + r[1]
		if !listed[key] {
			return fmt.Errorf("%s: %s %s is not in the generated list", path, r[0], r[1])
		}
		if seen[key] {
			return fmt.Errorf("%s: %s %s listed twice", path, r[0], r[1])
		}
		seen[key] = true
	}
	return nil
}

func firstDiff(want, got []byte) string {
	w, g := strings.Split(string(want), "\n"), strings.Split(string(got), "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var a, b string
		if i < len(w) {
			a = w[i]
		}
		if i < len(g) {
			b = g[i]
		}
		if a != b {
			return fmt.Sprintf("line %d: file %q, scan %q", i+1, a, b)
		}
	}
	return "no line differs"
}
