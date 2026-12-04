package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
)

// HINDSIGHT_API_ names that config.py builds at runtime instead of spelling out.
var dynamicEnvNames = regexp.MustCompile(`^HINDSIGHT_API_WORKER_[A-Z_]+_RESERVED_SLOTS$`)

// doctor checks what hsrun needs to start anything: the tools, and that every HINDSIGHT_API_*
// name in the profiles exists in the reference's config.py (a misspelt knob is silently ignored).
func doctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	_ = fs.Parse(args)

	rep := map[string]any{"platform": platform()}
	ok := true
	tl, errs := findTools()
	if tl == nil {
		return errors.Join(errs...)
	}
	for _, e := range errs {
		ok = false
		fmt.Fprintln(os.Stderr, "doctor:", e)
	}
	rep["root"], rep["ref_python"], rep["pg_bin"], rep["libfaketime"] = tl.Root, tl.RefPy, tl.PGBin, tl.Faketime
	rep["preload_var"] = proc.PreloadVar(runtime.GOOS)
	if tl.PGBin != "" {
		rep["postgres_version"] = firstLine(filepath.Join(tl.PGBin, "postgres"), "--version")
	}
	if _, err := os.Stat(tl.RefPy); err == nil {
		rep["ref_python_version"] = firstLine(tl.RefPy, "--version")
	}

	config, err := os.ReadFile(filepath.Join(tl.Root, ".venv-ref", "lib", "python3.12", "site-packages", "hindsight_api", "config.py"))
	if err != nil {
		ok = false
		fmt.Fprintln(os.Stderr, "doctor: reference config.py:", err)
	}
	profiles := map[string]any{}
	matches, _ := filepath.Glob(filepath.Join(tl.Root, "harness", "profiles", "*.env"))
	for _, m := range matches {
		name := strings.TrimSuffix(filepath.Base(m), ".env")
		p, err := proc.LoadProfile(filepath.Dir(m), name)
		if err != nil {
			ok = false
			profiles[name] = map[string]any{"error": err.Error()}
			continue
		}
		var unknown []string
		for _, k := range p.ServerKeys() {
			if strings.HasPrefix(k, "HINDSIGHT_API_") && config != nil &&
				!strings.Contains(string(config), `"`+k+`"`) && !dynamicEnvNames.MatchString(k) {
				unknown = append(unknown, k)
			}
		}
		if len(unknown) > 0 {
			ok = false
		}
		profiles[name] = map[string]any{"keys": len(p.ServerKeys()), "clock": p.Meta("CLOCK"), "unknown_names": unknown}
	}
	rep["profiles"] = profiles
	rep["ok"] = ok
	data, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(data))
	if !ok {
		return errors.New("doctor: not ok")
	}
	return nil
}

func firstLine(exe string, args ...string) string {
	out, err := exec.Command(exe, args...).CombinedOutput()
	if err != nil {
		return "error: " + err.Error()
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return line
}
