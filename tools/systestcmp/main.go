// Command systestcmp compares system-test runs of the Go server with the Python baseline over the frozen
// scope (gate G5.6): every in-scope element that passed in all baseline runs must pass in every Go run.
//
//	systestcmp --python baselines/python-1.3.3/systest.json --go runs/systest-go-1.xml,runs/systest-go-2.xml \
//	  --scope harness/systest/scope.yaml [--strict]
//
// An invalid scope (an element without a verdict, an unknown deviation row, a hash other than scope.lock's)
// always exits 1; regressions exit 1 with --strict only.
package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

func main() {
	var out bytes.Buffer
	code := run(os.Args[1:], &out)
	fmt.Print(out.String())
	os.Exit(code)
}

func run(args []string, w *bytes.Buffer) int {
	fs := flag.NewFlagSet("systestcmp", flag.ContinueOnError)
	fs.SetOutput(w)
	python := fs.String("python", "baselines/python-1.3.3/systest.json", "Python baseline")
	goRuns := fs.String("go", "", "junit XML files of the Go runs, comma-separated")
	scopePath := fs.String("scope", "harness/systest/scope.yaml", "scope of every collected element")
	lockPath := fs.String("lock", "", "sha256 of the scope (default: scope.lock next to it)")
	deviations := fs.String("deviations", "docs/deviations.md", "rows an out_of_scope verdict may name")
	strict := fs.Bool("strict", false, "exit 1 on a regression")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *goRuns == "" {
		fmt.Fprintln(w, "systestcmp: --go is required")
		return 2
	}
	if *lockPath == "" {
		*lockPath = filepath.Join(filepath.Dir(*scopePath), "scope.lock")
	}
	base, err := readBaseline(*python)
	if err != nil {
		fmt.Fprintln(w, "systestcmp:", err)
		return 1
	}
	scope, err := readScope(*scopePath, *lockPath, *deviations, base)
	if err != nil {
		fmt.Fprintln(w, "systestcmp:", err)
		return 1
	}
	var runs []map[string]result
	for p := range strings.SplitSeq(*goRuns, ",") {
		r, err := readJUnit(p)
		if err != nil {
			fmt.Fprintln(w, "systestcmp:", err)
			return 1
		}
		for id := range r {
			if _, ok := base[id]; !ok {
				fmt.Fprintf(w, "systestcmp: %s: %s is not in the baseline\n", p, id)
				return 1
			}
		}
		runs = append(runs, r)
	}
	regressions := report(w, base, scope, runs)
	if *strict && regressions > 0 {
		return 1
	}
	return 0
}

// readBaseline returns the statuses of every collected element, one per Python run.
func readBaseline(path string) (map[string][]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Tests map[string]struct {
			Status   string   `json:"status"`
			Statuses []string `json:"statuses"`
		} `json:"tests"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	out := map[string][]string{}
	for id, t := range doc.Tests {
		if len(t.Statuses) == 0 {
			t.Statuses = []string{t.Status}
		}
		out[id] = t.Statuses
	}
	return out, nil
}

// verdict is the scope of one element: the deviation row and the reason when it is out of scope.
type verdict struct {
	Ref    string `yaml:"out_of_scope"`
	Reason string `yaml:"reason"`
}

func (v *verdict) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		if n.Value != "in_scope" {
			return fmt.Errorf("line %d: verdict %q, want in_scope or {out_of_scope: row, reason: text}", n.Line, n.Value)
		}
		return nil
	}
	type plain verdict
	if err := n.Decode((*plain)(v)); err != nil {
		return err
	}
	if v.Ref == "" || v.Reason == "" {
		return fmt.Errorf("line %d: an out_of_scope verdict needs a deviation row and a reason", n.Line)
	}
	return nil
}

func readScope(path, lockPath, deviations string, base map[string][]string) (map[string]verdict, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lock, err := os.ReadFile(lockPath)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(b)
	if want, _, _ := strings.Cut(strings.TrimSpace(string(lock)), " "); want != hex.EncodeToString(sum[:]) {
		return nil, fmt.Errorf("%s differs from %s", path, lockPath)
	}
	var scope map[string]verdict
	if err := yaml.Unmarshal(b, &scope); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	rows, err := os.ReadFile(deviations)
	if err != nil {
		return nil, err
	}
	var problems []error
	for _, id := range slices.Sorted(maps.Keys(base)) {
		if _, ok := scope[id]; !ok {
			problems = append(problems, fmt.Errorf("%s: %s is not in the scope", path, id))
		}
	}
	for _, id := range slices.Sorted(maps.Keys(scope)) {
		if _, ok := base[id]; !ok {
			problems = append(problems, fmt.Errorf("%s: %s is not collected", path, id))
		}
		if ref := scope[id].Ref; ref != "" && !regexp.MustCompile(`(?m)^\| `+regexp.QuoteMeta(ref)+` \|`).Match(rows) {
			problems = append(problems, fmt.Errorf("%s: %s: no row %s in %s", path, id, ref, deviations))
		}
	}
	return scope, errors.Join(problems...)
}

type result struct{ status, message string }

type junitProblem struct {
	Message string `xml:"message,attr"`
}

// readJUnit returns the result of every element; an error in its setup or teardown counts as a failure.
func readJUnit(path string) (map[string]result, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Cases []struct {
			Class   string        `xml:"classname,attr"`
			Name    string        `xml:"name,attr"`
			Failure *junitProblem `xml:"failure"`
			Error   *junitProblem `xml:"error"`
			Skipped *junitProblem `xml:"skipped"`
		} `xml:"testsuite>testcase"`
	}
	if err := xml.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(doc.Cases) == 0 {
		return nil, fmt.Errorf("%s: no test cases", path)
	}
	out := map[string]result{}
	for _, c := range doc.Cases {
		id := strings.ReplaceAll(c.Class, ".", "/") + ".py::" + c.Name
		r := result{status: "passed"}
		switch {
		case c.Failure != nil:
			r = result{"failed", c.Failure.Message}
		case c.Error != nil:
			r = result{"error", c.Error.Message}
		case c.Skipped != nil:
			r = result{"skipped", c.Skipped.Message}
		}
		if old, ok := out[id]; ok && old.status != "passed" {
			continue
		}
		out[id] = r
	}
	return out, nil
}

type tally struct{ in, out, required, green, red int }

// report prints the table and returns the number of regressions.
func report(w *bytes.Buffer, base map[string][]string, scope map[string]verdict, runs []map[string]result) int {
	files := map[string]*tally{}
	var total tally
	var regressions, fixed, extra []string
	for _, id := range slices.Sorted(maps.Keys(base)) {
		file, _, _ := strings.Cut(id, "::")
		f := files[file]
		if f == nil {
			f = &tally{}
			files[file] = f
		}
		statuses := make([]string, len(runs))
		message := ""
		for i, r := range runs {
			res := r[id]
			statuses[i] = cmp.Or(res.status, "missing")
			if message == "" {
				message, _, _ = strings.Cut(res.message, "\n")
			}
		}
		pass := allPassed(statuses)
		line := strings.TrimRight(id+"  "+strings.Join(statuses, ",")+"  "+message, " ")
		if scope[id].Ref != "" {
			f.out++
			total.out++
			if pass {
				extra = append(extra, id+"  "+scope[id].Ref)
			}
			continue
		}
		f.in++
		total.in++
		switch py := allPassed(base[id]); {
		case py && pass:
			f.required++
			f.green++
			total.required++
			total.green++
		case py:
			f.required++
			f.red++
			total.required++
			total.red++
			regressions = append(regressions, line)
		default:
			fixed = append(fixed, "python "+strings.Join(base[id], ",")+"  "+line)
		}
	}
	const row = "%-62s  %8v  %12v  %8v  %6v  %11v\n"
	fmt.Fprintf(w, row, "file", "in scope", "out of scope", "required", "passed", "regressions")
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f := files[name]
		fmt.Fprintf(w, row, name, f.in, f.out, f.required, f.green, f.red)
	}
	for _, l := range []struct {
		title string
		lines []string
	}{
		{"regressions (passed in every Python run, not in every Go run)", regressions},
		{"in scope, not required (not passed in every Python run)", fixed},
		{"out of scope, passed in every Go run", extra},
	} {
		fmt.Fprintf(w, "\n%s: %d\n", l.title, len(l.lines))
		for _, s := range l.lines {
			fmt.Fprintln(w, "  "+s)
		}
	}
	fmt.Fprintf(w, "\n%d elements: %d in scope, %d out of scope\n", len(base), total.in, total.out)
	fmt.Fprintf(w, "%d Go runs: required %d, passed in every Go run %d, regressions %d\n", len(runs), total.required, total.green, total.red)
	return total.red
}

func allPassed(statuses []string) bool {
	return !slices.ContainsFunc(statuses, func(s string) bool { return s != "passed" })
}
