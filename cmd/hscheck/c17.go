package main

import (
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// C17 (13 §2): the Python client's live tests (v1.3.0 tests/test_main_operations.py) against the
// reference on exact-mock (MockLLM). The pass/fail split decides whether mock is good enough for
// ladder level 2 in phase 1. Client (from the tag) and pytest live in runs/cache/c17-venv, built by
// harness/checks/C17-client-live-tests.sh.

type c17Case struct {
	ID      string `json:"id"`
	Outcome string `json:"outcome"` // passed | failed | error | skipped
	Message string `json:"message,omitempty"`
}

type c17Run struct {
	Name      string            `json:"name"`
	Overrides map[string]string `json:"server_env_overrides,omitempty"`
	Counts    map[string]int    `json:"counts"`
	Cases     []c17Case         `json:"cases"`
	ExitCode  int               `json:"pytest_exit_code"`
}

type c17Details struct {
	Profile string    `json:"profile"`
	Tests   string    `json:"tests"`
	Runs    []*c17Run `json:"runs"`
}

// c17Diagnostic separates the embedder from MockLLM: devstub vectors are lexical, so a paraphrased
// query can fall under semantic_min_similarity 0.3 (the default) although the facts are stored.
var c17Diagnostic = map[string]string{"HINDSIGHT_API_SEMANTIC_MIN_SIMILARITY": "0"}

func c17(ctx context.Context, e *env) (*result, error) {
	py := filepath.Join(e.root, "runs", "cache", "c17-venv", "bin", "python")
	tests := filepath.Join(e.root, ".ref-v1.3.0", "hindsight-clients", "python", "tests", "test_main_operations.py")
	for _, p := range []string{py, tests} {
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("%s missing: run harness/checks/C17-client-live-tests.sh", p)
		}
	}
	// The client's [tool.pytest.ini_options] without xdist (-n auto): the tests run serially.
	ini := filepath.Join(e.runDir, "pytest.ini")
	if err := os.WriteFile(ini, []byte("[pytest]\nasyncio_mode = auto\nasyncio_default_fixture_loop_scope = function\n"), 0o644); err != nil {
		return nil, err
	}
	l, err := startLive(ctx, e, "exact-mock", nil, "")
	if err != nil {
		return nil, err
	}
	defer l.close()
	d := c17Details{Profile: "exact-mock", Tests: "v1.3.0 hindsight-clients/python/tests/test_main_operations.py"}
	for i, v := range []struct {
		name      string
		overrides map[string]string
	}{{"exact-mock", nil}, {"exact-mock + SEMANTIC_MIN_SIMILARITY=0 (diagnostic)", c17Diagnostic}} {
		if i > 0 {
			if err := l.restart(ctx, "python-diagnostic", "exact-mock", v.overrides); err != nil {
				return nil, err
			}
		}
		l.cap.setPhase("tests")
		r, err := c17Pytest(ctx, e, l, py, ini, tests, fmt.Sprintf("run%d", i+1))
		if err != nil {
			return nil, err
		}
		r.Name, r.Overrides = v.name, v.overrides
		d.Runs = append(d.Runs, r)
	}
	var parts []string
	for _, r := range d.Runs {
		var failed []string
		for _, c := range r.Cases {
			if c.Outcome == "failed" || c.Outcome == "error" {
				failed = append(failed, c.ID[strings.LastIndex(c.ID, "::")+2:])
			}
		}
		p := fmt.Sprintf("%s: %d tests, %d passed, %d failed, %d errors, %d skipped", r.Name, len(r.Cases),
			r.Counts["passed"], r.Counts["failed"], r.Counts["error"], r.Counts["skipped"])
		if len(failed) > 0 {
			p += " (not passed: " + strings.Join(failed, ", ") + ")"
		}
		parts = append(parts, p)
	}
	first := d.Runs[0]
	// The plan records the split; mock is good enough as is when every test passes on exact-mock.
	ok := len(first.Cases) > 0 && first.Counts["passed"] == len(first.Cases)
	return &result{Expected: ok, Summary: strings.Join(parts, "; "), Details: d}, nil
}

func c17Pytest(ctx context.Context, e *env, l *live, py, ini, tests, tag string) (*c17Run, error) {
	junit := filepath.Join(e.runDir, tag+"-junit.xml")
	cmd := exec.CommandContext(ctx, py, "-m", "pytest", "-c", ini, "--rootdir", e.runDir, "-p", "no:cacheprovider",
		"--timeout", "300", "-q", "-rA", "--junitxml", junit, tests)
	cmd.Dir = e.runDir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HINDSIGHT_API_URL=" + l.ref.BaseURL, "TZ=UTC"}
	out, runErr := cmd.CombinedOutput()
	if err := os.WriteFile(filepath.Join(e.runDir, tag+"-pytest.log"), out, 0o644); err != nil {
		return nil, err
	}
	r := &c17Run{Counts: map[string]int{}}
	if ee, ok := runErr.(*exec.ExitError); ok {
		r.ExitCode = ee.ExitCode()
	} else if runErr != nil {
		return nil, runErr
	}
	var err error
	if r.Cases, err = readJUnit(junit); err != nil {
		return nil, fmt.Errorf("%w (pytest exit %d, see %s)", err, r.ExitCode, filepath.Join(e.runDir, tag+"-pytest.log"))
	}
	for _, c := range r.Cases {
		r.Counts[c.Outcome]++
	}
	return r, nil
}

type junitSuites struct {
	Suites []junitSuite `xml:"testsuite"`
}

type junitSuite struct {
	Cases []struct {
		Class   string `xml:"classname,attr"`
		Name    string `xml:"name,attr"`
		Failure *struct {
			Message string `xml:"message,attr"`
		} `xml:"failure"`
		Error *struct {
			Message string `xml:"message,attr"`
		} `xml:"error"`
		Skipped *struct {
			Message string `xml:"message,attr"`
		} `xml:"skipped"`
	} `xml:"testcase"`
}

func readJUnit(path string) ([]c17Case, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s junitSuites
	if err := xml.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	var out []c17Case
	for _, su := range s.Suites {
		for _, tc := range su.Cases {
			c := c17Case{ID: tc.Class + "::" + tc.Name, Outcome: "passed"}
			switch {
			case tc.Failure != nil:
				c.Outcome, c.Message = "failed", firstLine(tc.Failure.Message)
			case tc.Error != nil:
				c.Outcome, c.Message = "error", firstLine(tc.Error.Message)
			case tc.Skipped != nil:
				c.Outcome, c.Message = "skipped", firstLine(tc.Skipped.Message)
			}
			out = append(out, c)
		}
	}
	slices.SortStableFunc(out, func(a, b c17Case) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}
