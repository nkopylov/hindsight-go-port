// Command bindgen writes internal/httpapi/binding/bindspec.json (what FastAPI binds per route of the
// reference app, with the pydantic core schema of every parameter) and
// internal/httpapi/apireq/defaults.gen.go (ApplyDefaults per request model, from the `default` keys
// of testdata/openapi/served.json).
//
//	go run ./tools/bindgen          # rewrite both files
//	go run ./tools/bindgen --check  # fail unless both match byte for byte
//
// dump_binding.py runs with $HS_REF_PY (default .venv-ref/bin/python) and PYTHONHASHSEED=0.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

func main() {
	check := flag.Bool("check", false, "compare instead of writing")
	specOut := flag.String("out", "internal/httpapi/binding/bindspec.json", "generated binding spec")
	defaultsOut := flag.String("defaults", "internal/httpapi/apireq/defaults.gen.go", "generated ApplyDefaults")
	models := flag.String("models", "internal/httpapi/apireq/models.gen.go", "oapi-codegen models (input)")
	served := flag.String("spec", "testdata/openapi/served.json", "served OpenAPI document (input)")
	flag.Parse()
	if err := run(*check, *specOut, *defaultsOut, *models, *served); err != nil {
		fmt.Fprintln(os.Stderr, "bindgen:", err)
		os.Exit(1)
	}
}

func run(check bool, specOut, defaultsOut, models, served string) error {
	spec, err := dumpSpec()
	if err != nil {
		return err
	}
	defaults, err := genDefaults(models, served)
	if err != nil {
		return err
	}
	outputs := []struct {
		path string
		data []byte
	}{{specOut, spec}, {defaultsOut, defaults}}
	for _, o := range outputs {
		if check {
			cur, err := os.ReadFile(o.path)
			if err != nil {
				return err
			}
			if !bytes.Equal(cur, o.data) {
				return fmt.Errorf("%s is stale: run go run ./tools/bindgen", o.path)
			}
			continue
		}
		if err := os.WriteFile(o.path, o.data, 0o644); err != nil {
			return err
		}
	}
	fmt.Printf("bindgen: %d bytes of spec, %d bytes of defaults ok\n", len(spec), len(defaults))
	return nil
}

func dumpSpec() ([]byte, error) {
	py := os.Getenv("HS_REF_PY")
	if py == "" {
		py = filepath.Join(".venv-ref", "bin", "python")
	}
	cmd := exec.Command(py, "-P", "-s", filepath.Join("tools", "bindgen", "dump_binding.py"))
	cmd.Env = append(os.Environ(), "PYTHONHASHSEED=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, errors.Join(err, errors.New(stderr.String()))
	}
	return out, nil
}
