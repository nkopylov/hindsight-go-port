package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func id(prefix string, n int) string { return fmt.Sprintf("%s-%02d", prefix, n) }

const devHeader = "# Deviations\n\n| # | Area | Original behaviour | Port behaviour | Reason | Test that pins it |\n" +
	"|---|------|--------------------|----------------|--------|-------------------|\n"

func devRow(dv, test string) string {
	return "| " + dv + " | area | py | go \\| pipe | why | " + test + " |\n"
}

type fixture struct {
	deviations, plan, functions, exclude, portmap, unstable string
	refFiles                                                map[string]string
	scanned                                                 map[string]string
}

func goodFixture() fixture {
	return fixture{
		deviations: devHeader + devRow(id("DV", 1), "TestA") + devRow(id("DV", 8), "TestB") + devRow(id("H1", 1), "—"),
		plan: "## 5. Gates\n| " + id("DV", 77) + " | not in section 6 |\n## 6. Deviations\n| # | a |\n|---|---|\n| " +
			id("DV", 1) + " | x |\n| " + id("H1", 1) + " | y |\n## 7. Risks\n| " + id("DV", 78) + " | no |\n",
		functions: "# generated\tlocation\tsymbol\nmod.py:3\tdecorated\tGET /a\nmod.py:6\tplain\tGET /a\nmod.py:9\tskipped\tGET /b\n",
		exclude:   "# exclusions\nmod.py:9\tskipped\tflag off\n",
		portmap:   "go_symbol\tpython_file:line\ttask_id\npkg.Decorated\tmod.py:1\tP1.1\npkg.Plain\tmod.py:6\tP1.1\n",
		unstable:  "method\tpath\tjson_path\tkind\tsource\nGET\t/a\titems\tmultiset\tno tie-break (" + id("DV", 8) + ")\n",
		refFiles: map[string]string{
			"mod.py": "@app.get(\n    \"/a\")\nasync def decorated():\n    pass\n\ndef plain():\n    pass\n\ndef skipped():\n",
		},
		scanned: map[string]string{"corpus/a.jsonl": "{\"note\":\"" + id("DV", 8) + "\"}\n"},
	}
}

func (f fixture) write(t *testing.T) config {
	t.Helper()
	dir := t.TempDir()
	put := func(rel, body string) string {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	c := config{
		deviations: put("deviations.md", f.deviations),
		plan:       put("plan.md", f.plan),
		functions:  put("functions.tsv", f.functions),
		exclude:    put("exclude.tsv", f.exclude),
		portmap:    put("port-map.tsv", f.portmap),
		unstable:   put("unstable.tsv", f.unstable),
		ref:        filepath.Join(dir, "ref"),
	}
	for rel, body := range f.refFiles {
		put(filepath.Join("ref", rel), body)
	}
	for rel, body := range f.scanned {
		put(filepath.Join("scan", rel), body)
	}
	c.scan = []string{filepath.Join(dir, "scan")}
	return c
}

func TestGoodTreePasses(t *testing.T) {
	res := check(goodFixture().write(t))
	if len(res.problems) != 0 {
		t.Fatalf("problems: %q", res.problems)
	}
	if res.deviations != 3 || res.covered != 2 || res.excluded != 1 {
		t.Fatalf("counts: %+v", res)
	}
}

func TestProblemsAreReported(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*fixture)
		want   string
	}{
		{"duplicate id", func(f *fixture) { f.deviations += devRow(id("DV", 1), "TestC") }, "listed twice"},
		{"empty test cell", func(f *fixture) { f.deviations += devRow(id("DV", 2), " ") }, "no test"},
		{"wrong cell count", func(f *fixture) { f.deviations += "| " + id("DV", 3) + " | a | b |\n" }, "want 6 cells"},
		{"plan id missing", func(f *fixture) {
			f.plan = strings.Replace(f.plan, "## 7.", "| "+id("DV", 16)+" | z |\n## 7.", 1)
		}, id("DV", 16) + " from plan §6"},
		{"referenced id missing", func(f *fixture) { f.scanned["x.go"] = "// see " + id("H1", 9) + "\n" }, id("H1", 9) + " is referenced"},
		{"unstable order without id", func(f *fixture) { f.unstable += "GET\t/b\titems\tmultiset\tno reason\n" }, "cites no deviation"},
		{"function not mapped", func(f *fixture) {
			f.portmap = strings.Replace(f.portmap, "pkg.Plain\tmod.py:6\tP1.1\n", "", 1)
		}, "mod.py:6 plain"},
		{"malformed port-map row", func(f *fixture) { f.portmap += "pkg.X\tmod.py:6\n" }, "want go_symbol"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := goodFixture()
			tc.mutate(&f)
			res := check(f.write(t))
			for _, p := range res.problems {
				if strings.Contains(p, tc.want) {
					return
				}
			}
			t.Fatalf("want a problem containing %q, got %q", tc.want, res.problems)
		})
	}
}

func TestCitedIDsSkipsPrefixedIDs(t *testing.T) {
	got := citedIDs("DV" + "-1 and (H1" + "-2), not P2-DV" + "-8 or DF-DV" + "-3; xDV" + "-4 neither")
	if len(got) != 2 || got[0] != "DV"+"-1" || got[1] != "H1"+"-2" {
		t.Fatalf("citedIDs = %v", got)
	}
}
