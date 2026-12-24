package admincli

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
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
		{"unknown command", "", []string{"copy-bank"}, 2, "", "Error: No such command 'copy-bank'."},
		{"export-bank without a file", "", []string{"export-bank", "-b", "a"}, 2, "", "Error: Missing option '--output' / '-o'."},
		{"import-bank without a file", "", []string{"import-bank"}, 2, "", "Error: Missing option '--archive' / '-a'."},
		{"missing argument", "", []string{"backup"}, 2, "", "Error: expected 1 argument(s), got 0"},
		{"unknown option", "", []string{"worker-status", "--yes"}, 2, "", "Error: No such option: --yes"},
		{"restore of a missing file", "", []string{"restore", "/nonexistent/b.zip", "-y"}, 1, "", "Error: File not found: /nonexistent/b.zip\n"},
		{"restore declined", "n\n", []string{"restore", "main_test.go"}, 1,
			"This will DELETE all existing data and replace it with the backup. Continue? [y/N]: ", "Aborted.\n"},
		{"decommission at EOF", "", []string{"decommission-worker", "w1", "--schema=s"}, 1,
			"This will release all tasks owned by worker 'w1' back to pending. Continue? [y/N]: ", "Aborted.\n"},
		{"invalid answer, then no", "maybe\nno\n", []string{"decommission-workers"}, 1,
			strings.Repeat("This will release ALL processing tasks from ALL workers back to pending. Continue? [y/N]: ", 2), "Error: invalid input\nAborted.\n"},
		{"repair-bank without a target", "", []string{"repair-bank"}, 2, "", "Error: pass exactly one of --bank <id> or --all.\n"},
		{"repair-bank with both targets", "", []string{"repair-bank", "-b", "x", "--all"}, 2, "", "Error: pass exactly one of --bank <id> or --all.\n"},
		{"rename-bank without --to", "", []string{"rename-bank", "--from", "a"}, 2, "", "Error: Missing option '--to'."},
		{"rename-bank to a blank id", "", []string{"rename-bank", "--from", "a", "--to", " "}, 2, "", "Error: --to must be a non-empty id different from --from.\n"},
		{"rename-bank to the same id", "", []string{"rename-bank", "--from=a", "--to=a"}, 2, "", "Error: --to must be a non-empty id different from --from.\n"},
		{"reembed without a schema", "", []string{"reembed"}, 2, "", "Error: pass exactly one of --schema <name> or --all-schemas.\n"},
		{"reembed with both", "", []string{"reembed", "-s", "x", "--all-schemas"}, 2, "", "Error: pass exactly one of --schema <name> or --all-schemas.\n"},
		{"reembed, no concurrency", "", []string{"reembed", "-sx", "--concurrency", "0"}, 2, "", "Invalid value for '--concurrency'"},
		{"reembed, no batch", "", []string{"reembed", "-sx", "--batch-size", "0"}, 2, "", "Invalid value for '--batch-size'"},
		{"migration, bad dimension", "", []string{"run-db-migration", "--embedding-dimension", "x"}, 2, "", "Invalid value for '--embedding-dimension'"},
		{"flag with a value", "", []string{"repair-bank", "--all=1"}, 2, "", "Error: Option '--all' does not take a value."},
		{"unreachable database", "", []string{"rename-bank", "--from", "a", "--to", "b"}, 1, "Renaming bank 'a' -> 'b' in schema 'public'...\n", "Error: "},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, out, errOut := runCLI(c.stdin, c.args...)
			if code != c.code || out != c.out || !strings.Contains(errOut, c.errOut) {
				t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
			}
		})
	}
}

func TestLoadDotenv(t *testing.T) {
	const name = "HINDSIGHT_API_DATABASE_URL"
	t.Setenv(name, "postgresql://before")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(name+"=postgresql://secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	var stderr bytes.Buffer
	environ, err := loadDotenv([]string{name + "=postgresql://before"}, &stderr)
	if err != nil || !slices.Equal(environ, []string{name + "=postgresql://secret"}) || os.Getenv(name) != "postgresql://secret" {
		t.Errorf("%q, %v, process %q", environ, err, os.Getenv(name))
	}
	if out := stderr.String(); !strings.Contains(out, ".env: sets 1 variable(s) ("+name+")") || strings.Contains(out, "secret") {
		t.Error(out)
	}
}

func TestParseArgs(t *testing.T) {
	a, err := parseArgs([]string{"-s", "tenant", "out.zip", "-y"}, []option{schemaOption, yesOption})
	if err != nil || a.schema != "tenant" || !a.yes || len(a.positional) != 1 || a.positional[0] != "out.zip" {
		t.Fatalf("%+v %v", a, err)
	}
	if a, _ := parseArgs(nil, nil); a.schema != "public" {
		t.Fatalf("default schema %q", a.schema)
	}
}
