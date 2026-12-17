package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	baselineJSON = `{"tests": {
 "tests/test_a.py::test_ok": {"status": "passed", "statuses": ["passed", "passed"]},
 "tests/test_a.py::test_flaky": {"status": "passed", "statuses": ["passed", "failed"]},
 "tests/test_a.py::test_param[x.y]": {"status": "passed", "statuses": ["passed", "passed"]},
 "tests/test_b.py::test_red": {"status": "failed", "statuses": ["failed", "failed"]},
 "tests/test_b.py::test_kb": {"status": "passed", "statuses": ["passed", "passed"]}}}`
	scopeYAML = `"tests/test_a.py::test_ok": in_scope
"tests/test_a.py::test_flaky": in_scope
"tests/test_a.py::test_param[x.y]": in_scope
"tests/test_b.py::test_red": in_scope
"tests/test_b.py::test_kb": {out_of_scope: DV-04, reason: knowledge banks}
`
	deviations = "| # | Area |\n|---|---|\n| DV-04 | Routes |\n"
	junitGreen = `<testsuites><testsuite>
<testcase classname="tests.test_a" name="test_ok"/>
<testcase classname="tests.test_a" name="test_flaky"><failure message="m">t</failure></testcase>
<testcase classname="tests.test_a" name="test_param[x.y]"/>
<testcase classname="tests.test_b" name="test_red"><skipped message="s"/></testcase>
<testcase classname="tests.test_b" name="test_kb"><error message="setup"/></testcase>
</testsuite></testsuites>`
)

type files struct{ baseline, scope, lock, deviations string }

func (f files) run(t *testing.T, strict bool, junit ...string) (string, int) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	var runs []string
	for i, x := range junit {
		runs = append(runs, write(string(rune('a'+i))+".xml", x))
	}
	args := []string{
		"--python", write("py.json", f.baseline), "--go", strings.Join(runs, ","),
		"--scope", write("scope.yaml", f.scope), "--lock", write("scope.lock", f.lock),
		"--deviations", write("dev.md", f.deviations),
	}
	if strict {
		args = append(args, "--strict")
	}
	var out bytes.Buffer
	code := run(args, &out)
	return out.String(), code
}

func lockOf(scope string) string {
	s := sha256.Sum256([]byte(scope))
	return hex.EncodeToString(s[:]) + "  scope.yaml\n"
}

func good() files {
	return files{baselineJSON, scopeYAML, lockOf(scopeYAML), deviations}
}

func TestGreen(t *testing.T) {
	out, code := good().run(t, true, junitGreen, junitGreen)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	for _, want := range []string{"5 elements: 4 in scope, 1 out of scope", "required 2, passed in every Go run 2, regressions 0"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
}

func TestRegression(t *testing.T) {
	red := strings.Replace(junitGreen, `name="test_ok"/>`, `name="test_ok"><failure message="boom&#10;tail">x</failure></testcase>`, 1)
	for _, c := range []struct {
		strict bool
		want   int
	}{{false, 0}, {true, 1}} {
		out, code := good().run(t, c.strict, junitGreen, red)
		if code != c.want || !strings.Contains(out, "tests/test_a.py::test_ok  passed,failed  boom") {
			t.Errorf("strict %v: exit %d\n%s", c.strict, code, out)
		}
	}
	missing := strings.Replace(junitGreen, `<testcase classname="tests.test_a" name="test_param[x.y]"/>`, "", 1)
	if out, code := good().run(t, true, missing); code != 1 || !strings.Contains(out, "test_param[x.y]  missing") {
		t.Errorf("missing element: exit %d\n%s", code, out)
	}
	teardown := strings.Replace(junitGreen, `name="test_ok"/>`, `name="test_ok"/><testcase classname="tests.test_a" name="test_ok"><error message="teardown"/></testcase>`, 1)
	if out, code := good().run(t, true, teardown); code != 1 {
		t.Errorf("teardown error: exit %d\n%s", code, out)
	}
}

func TestInvalidScope(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*files)
		want string
	}{
		"element without a verdict": {func(f *files) {
			f.scope = strings.Replace(f.scope, "\"tests/test_a.py::test_ok\": in_scope\n", "", 1)
		}, "not in the scope"},
		"unknown element": {func(f *files) { f.scope += "\"tests/test_z.py::test_z\": in_scope\n" }, "not collected"},
		"no reason":       {func(f *files) { f.scope = strings.Replace(f.scope, ", reason: knowledge banks", "", 1) }, "reason"},
		"unknown row":     {func(f *files) { f.scope = strings.Replace(f.scope, "DV-04", "DV-"+"99", 1) }, "DV-" + "99"},
		"unknown verdict": {func(f *files) { f.scope = strings.Replace(f.scope, "test_ok\": in_scope", "test_ok\": maybe", 1) }, "maybe"},
		"duplicate":       {func(f *files) { f.scope += "\"tests/test_a.py::test_ok\": in_scope\n" }, "already defined"},
	} {
		f := good()
		c.edit(&f)
		f.lock = lockOf(f.scope)
		if out, code := f.run(t, false, junitGreen); code != 1 || !strings.Contains(out, c.want) {
			t.Errorf("%s: exit %d\n%s", name, code, out)
		}
	}
	f := good()
	f.scope += "# edited\n"
	if out, code := f.run(t, false, junitGreen); code != 1 || !strings.Contains(out, "differs from") {
		t.Errorf("lock: exit %d\n%s", code, out)
	}
}

func TestUnknownRunElement(t *testing.T) {
	extra := strings.Replace(junitGreen, "</testsuite>", `<testcase classname="tests.test_z" name="test_z"/></testsuite>`, 1)
	if out, code := good().run(t, false, extra); code != 1 || !strings.Contains(out, "tests/test_z.py::test_z") {
		t.Errorf("exit %d\n%s", code, out)
	}
}
