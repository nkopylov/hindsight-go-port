package main

import (
	"bytes"
	"strings"
	"testing"
)

func runCLI(stdin string, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := run(args, []string{"HINDSIGHT_API_DATABASE_URL=postgresql://nobody@127.0.0.1:1/none"}, strings.NewReader(stdin), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestCLI(t *testing.T) {
	for _, c := range []struct {
		name, stdin string
		args        []string
		code        int
		out, errOut string
	}{
		{"unknown command", "", []string{"reembed"}, 2, "", "Error: No such command 'reembed'."},
		{"missing argument", "", []string{"backup"}, 2, "", "Error: expected 1 argument(s), got 0"},
		{"unknown option", "", []string{"worker-status", "--yes"}, 2, "", "Error: No such option: --yes"},
		{"restore of a missing file", "", []string{"restore", "/nonexistent/b.zip", "-y"}, 1, "", "Error: File not found: /nonexistent/b.zip\n"},
		{"restore declined", "n\n", []string{"restore", "main_test.go"}, 1,
			"This will DELETE all existing data and replace it with the backup. Continue? [y/N]: ", "Aborted.\n"},
		{"decommission at EOF", "", []string{"decommission-worker", "w1", "--schema=s"}, 1,
			"This will release all tasks owned by worker 'w1' back to pending. Continue? [y/N]: ", "Aborted.\n"},
		{"invalid answer, then no", "maybe\nno\n", []string{"decommission-workers"}, 1,
			strings.Repeat("This will release ALL processing tasks from ALL workers back to pending. Continue? [y/N]: ", 2), "Error: invalid input\nAborted.\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, out, errOut := runCLI(c.stdin, c.args...)
			if code != c.code || out != c.out || !strings.Contains(errOut, c.errOut) {
				t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
			}
		})
	}
}

func TestParseArgs(t *testing.T) {
	a, err := parseArgs([]string{"-s", "tenant", "out.zip", "-y"}, true)
	if err != nil || a.schema != "tenant" || !a.yes || len(a.positional) != 1 || a.positional[0] != "out.zip" {
		t.Fatalf("%+v %v", a, err)
	}
	if a, _ := parseArgs(nil, false); a.schema != "public" {
		t.Fatalf("default schema %q", a.schema)
	}
}
