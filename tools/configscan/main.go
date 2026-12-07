// Command configscan generates internal/config/fields.gen.go from the reference config.py.
//
//	go run ./tools/configscan          # rewrite internal/config/fields.gen.go
//	go run ./tools/configscan --check  # fail unless the file matches byte for byte
//
// The AST walk is scan.py, run with $HS_REF_PY (default .venv-ref/bin/python) so it reads the
// config.py of the reference venv; hand-kept omissions are tools/configscan/dropped.tsv.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"go/format"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func main() {
	check := flag.Bool("check", false, "compare with -out instead of writing it")
	out := flag.String("out", "internal/config/fields.gen.go", "generated file")
	dropped := flag.String("dropped", "tools/configscan/dropped.tsv", "fields the port does not carry")
	flag.Parse()
	if err := run(*check, *out, *dropped); err != nil {
		fmt.Fprintln(os.Stderr, "configscan:", err)
		os.Exit(1)
	}
}

func run(check bool, out, dropped string) error {
	if err := chdirRoot(); err != nil {
		return err
	}
	py := os.Getenv("HS_REF_PY")
	if py == "" {
		py = ".venv-ref/bin/python"
	}
	cmd := exec.Command(py, "-I", "tools/configscan/scan.py", dropped)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	src, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("scan.py: %w\n%s", err, stderr.String())
	}
	got, err := format.Source(src)
	if err != nil {
		return fmt.Errorf("gofmt generated source: %w", err)
	}
	if check {
		want, err := os.ReadFile(out)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, want) {
			return fmt.Errorf("%s is stale; regenerate with go run ./tools/configscan", out)
		}
	} else if err := os.WriteFile(out, got, 0o644); err != nil {
		return err
	}
	custom := strings.Count(stderr.String(), "custom: ")
	fmt.Printf("configscan: %s ok (%d hand-written parsers)\n", out, custom)
	return nil
}

func chdirRoot() error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return os.Chdir(dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return errors.New("go.mod not found above the working directory")
		}
		dir = parent
	}
}
