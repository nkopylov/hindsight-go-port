// Command devcheck is the hygiene check of gate G1.10: docs/deviations.md, the deviation ids the gates and the
// tree cite, docs/unstable-orders.tsv, and port-map coverage of docs/plan/phase-1-functions.tsv.
package main

import (
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type config struct {
	deviations, plan, functions, exclude, portmap, unstable, ref string
	scan                                                         []string
}

type result struct {
	problems                                     []string
	deviations, referenced, unstable             int
	functions, covered, excluded, portmapEntries int
}

var (
	devIDRe   = regexp.MustCompile(`^(DV[46]?|H[12]?|RP4?|P3|DF-DV|P2-DV|P2-FC|P5-DV|FC[45])-[0-9A-Z]+[a-z]?$`)
	citedIDRe = regexp.MustCompile(`(?:^|[^\w-])((?:DV|H1)-[0-9]+)`)
	planRowRe = regexp.MustCompile(`^\|\s*((?:DV|H1)-[0-9]+)\s*\|`)
	defRe     = regexp.MustCompile(`^\s*(?:async\s+)?def\s`)
	cellSepRe = regexp.MustCompile(`(^|[^\\])\|`)
)

func main() {
	var c config
	flag.StringVar(&c.deviations, "deviations", "docs/deviations.md", "")
	flag.StringVar(&c.plan, "plan", "docs/plan/phase-1-foundation-schema-api.md", "plan whose §6 lists expected rows")
	flag.StringVar(&c.functions, "functions", "docs/plan/phase-1-functions.tsv", "")
	flag.StringVar(&c.exclude, "exclude", "docs/plan/phase-1-functions.exclude.tsv", "")
	flag.StringVar(&c.portmap, "portmap", "docs/port-map.tsv", "")
	flag.StringVar(&c.unstable, "unstable", "docs/unstable-orders.tsv", "")
	flag.StringVar(&c.ref, "ref", "reference/hindsight-api-slim/hindsight_api", "reference package dir")
	scan := flag.String("scan", "docs/routes.tsv,docs/unstable-orders.tsv,docs/port-map.tsv,docs/reports/phase-1,"+
		"scripts/gate,testdata/http,harness/profiles,internal,cmd,tools", "comma-separated files and dirs whose deviation ids must exist")
	flag.Parse()
	c.scan = strings.Split(*scan, ",")
	res := check(c)
	for _, p := range res.problems {
		fmt.Fprintln(os.Stderr, "devcheck:", p)
	}
	fmt.Printf("devcheck: %d deviation rows, %d cited ids, %d unstable orders; port-map covers %d of %d phase-1 functions "+
		"(%d excluded); %d problems\n", res.deviations, res.referenced, res.unstable, res.covered,
		res.functions-res.excluded, res.excluded, len(res.problems))
	if len(res.problems) > 0 {
		os.Exit(1)
	}
}

func check(c config) result {
	var r result
	fail := func(format string, a ...any) { r.problems = append(r.problems, fmt.Sprintf(format, a...)) }
	ids := checkDeviations(c.deviations, &r, fail)
	checkPlan(c.plan, ids, fail)
	checkCited(c.scan, ids, &r, fail)
	checkUnstable(c.unstable, ids, &r, fail)
	checkPortmap(c, &r, fail)
	return r
}

func readLines(path string, fail func(string, ...any)) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		fail("%v", err)
		return nil
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

func cells(row string) []string {
	row = strings.TrimSpace(row)
	marked := cellSepRe.ReplaceAllString(row, "$1\x00")
	parts := strings.Split(marked, "\x00")
	if len(parts) < 2 {
		return nil
	}
	parts = parts[1 : len(parts)-1]
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func checkDeviations(path string, r *result, fail func(string, ...any)) map[string]bool {
	ids := map[string]bool{}
	for n, line := range readLines(path, fail) {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cs := cells(line)
		if len(cs) > 0 && (cs[0] == "#" || strings.HasPrefix(cs[0], "---")) {
			continue
		}
		where := fmt.Sprintf("%s:%d", path, n+1)
		if len(cs) != 6 {
			fail("%s: want 6 cells (id, area, original, port, reason, test), got %d", where, len(cs))
			continue
		}
		if !devIDRe.MatchString(cs[0]) {
			fail("%s: bad id %q", where, cs[0])
			continue
		}
		if ids[cs[0]] {
			fail("%s: %s listed twice", where, cs[0])
		}
		ids[cs[0]] = true
		if cs[5] == "" {
			fail("%s: %s has no test cell", where, cs[0])
		}
		r.deviations++
	}
	return ids
}

func checkPlan(path string, ids map[string]bool, fail func(string, ...any)) {
	in := false
	for _, line := range readLines(path, fail) {
		if strings.HasPrefix(line, "## ") {
			in = strings.HasPrefix(line, "## 6.")
			continue
		}
		if m := planRowRe.FindStringSubmatch(line); in && m != nil && !ids[m[1]] {
			fail("%s from plan §6 has no row in deviations", m[1])
		}
	}
}

func checkCited(roots []string, ids map[string]bool, r *result, fail func(string, ...any)) {
	where := map[string]string{}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, m := range citedIDs(string(data)) {
				if _, ok := where[m]; !ok {
					where[m] = p
				}
			}
			return nil
		})
		if err != nil {
			fail("%v", err)
		}
	}
	cited := make([]string, 0, len(where))
	for k := range where {
		cited = append(cited, k)
	}
	sort.Strings(cited)
	for _, k := range cited {
		if !ids[k] {
			fail("%s is referenced in %s but has no row in deviations", k, where[k])
		}
	}
	r.referenced = len(cited)
}

// citedIDs returns the DV-n and H1-n ids cited in s; an id with a prefix (P2-DV-n, DF-DV-n) is not one of them.
func citedIDs(s string) []string {
	var ids []string
	for _, m := range citedIDRe.FindAllStringSubmatch(s, -1) {
		ids = append(ids, m[1])
	}
	return ids
}

func checkUnstable(path string, ids map[string]bool, r *result, fail func(string, ...any)) {
	for n, line := range readLines(path, fail) {
		if n == 0 || line == "" {
			continue
		}
		cs := strings.Split(line, "\t")
		cited := citedIDs(cs[len(cs)-1])
		ok := len(cited) > 0
		for _, k := range cited {
			ok = ok && ids[k]
		}
		if !ok {
			fail("%s:%d cites no deviation with a row: %q", path, n+1, line)
		}
		r.unstable++
	}
}

func tsvRows(path string, fail func(string, ...any)) [][]string {
	var rows [][]string
	for _, line := range readLines(path, fail) {
		if line != "" && !strings.HasPrefix(line, "#") {
			rows = append(rows, strings.Split(line, "\t"))
		}
	}
	return rows
}

// checkPortmap counts a port-map row that points at a decorator as the def it decorates, since the function
// list names def lines.
func checkPortmap(c config, r *result, fail func(string, ...any)) {
	mapped := map[string]bool{}
	sources := map[string][]string{}
	for i, row := range tsvRows(c.portmap, fail) {
		if i == 0 {
			continue
		}
		if len(row) != 3 || row[0] == "" || row[1] == "" || row[2] == "" {
			fail("%s: row %d: want go_symbol\\tpython_file:line\\ttask_id, got %q", c.portmap, i+1, strings.Join(row, "\t"))
			continue
		}
		r.portmapEntries++
		mapped[row[1]] = true
		file, line, ok := splitLoc(row[1])
		if !ok {
			continue
		}
		src, seen := sources[file]
		if !seen {
			src = readSource(filepath.Join(c.ref, file))
			sources[file] = src
		}
		if line < 1 || line > len(src) || !strings.HasPrefix(strings.TrimSpace(src[line-1]), "@") {
			continue
		}
		for j := line - 1; j < len(src); j++ {
			if defRe.MatchString(src[j]) {
				mapped[fmt.Sprintf("%s:%d", file, j+1)] = true
				break
			}
		}
	}
	excluded := map[string]bool{}
	for _, row := range tsvRows(c.exclude, fail) {
		if len(row) >= 2 {
			excluded[row[0]+"\t"+row[1]] = true
		}
	}
	for _, row := range tsvRows(c.functions, fail) {
		if len(row) < 2 {
			continue
		}
		r.functions++
		switch {
		case excluded[row[0]+"\t"+row[1]]:
			r.excluded++
		case mapped[row[0]]:
			r.covered++
		default:
			fail("%s %s has no port-map row and no exclusion", row[0], row[1])
		}
	}
}

func splitLoc(loc string) (string, int, bool) {
	i := strings.LastIndexByte(loc, ':')
	if i < 0 {
		return "", 0, false
	}
	var n int
	if _, err := fmt.Sscanf(loc[i+1:], "%d", &n); err != nil {
		return "", 0, false
	}
	return loc[:i], n, true
}

func readSource(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return strings.Split(string(data), "\n")
}
