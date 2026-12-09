// Command hsrun drives the harness: Postgres and the server under test on the harness clock
// (research note 14 §7, §11, §12): doctor and check-clock (P0.3), invariants (P0.9), scenario runs
// run/repeat/compare (P0.8), Python-vs-Go pairs (P1.19).
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "doctor":
		err = doctor(os.Args[2:])
	case "check-clock":
		err = checkClock(os.Args[2:])
	case "invariants":
		err = invariantsCmd(os.Args[2:])
	case "run":
		err = runCmd(os.Args[2:])
	case "repeat":
		err = repeatCmd(os.Args[2:])
	case "compare":
		err = compareCmd(os.Args[2:])
	case "lint-corpus":
		err = lintCorpusCmd(os.Args[2:])
	case "validate":
		err = validateCmd(os.Args[2:])
	case "capture":
		err = captureCmd(os.Args[2:])
	case "serve":
		err = serveCmd(os.Args[2:])
	case "pg-dump":
		err = pgDumpCmd(os.Args[2:])
	case "pair":
		err = pairCmd(os.Args[2:])
	case "snapshot":
		err = snapshotCmd(os.Args[2:])
	case "drive":
		err = driveCmd(os.Args[2:])
	case "drive-go":
		err = driveGoCmd(os.Args[2:])
	case "recall-compare":
		err = recallCompareCmd(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "hsrun:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: hsrun doctor | check-clock | invariants | run | repeat | compare | lint-corpus | validate | capture | serve | pg-dump | pair | drive | recall-compare [flags]")
	os.Exit(2)
}

// tools are the external pieces every hsrun command needs.
type tools struct {
	Root     string // repository root
	RefPy    string // .venv-ref/bin/python (direct exec, 14 §6.2)
	PGBin    string
	Faketime string
	Shim     string // macOS timed-wait shim, empty elsewhere
}

func findTools() (*tools, []error) {
	var errs []error
	t := &tools{}
	root, err := repoRoot()
	if err != nil {
		return nil, []error{err}
	}
	t.Root = root
	t.RefPy = filepath.Join(root, ".venv-ref", "bin", "python")
	if p := os.Getenv("HSRUN_REF_PY"); p != "" {
		t.RefPy = p
	}
	if _, err := os.Stat(t.RefPy); err != nil {
		errs = append(errs, fmt.Errorf("reference python: %w (run scripts/harness/setup-ref.sh)", err))
	}
	if t.PGBin, err = pgctl.FindBinDir(); err != nil {
		errs = append(errs, err)
	}
	if t.Faketime, err = proc.FindFaketime(filepath.Join(root, "runs", "cache", "faketime")); err != nil {
		errs = append(errs, err)
	}
	if runtime.GOOS == "darwin" {
		src := filepath.Join(root, "harness", "faketime", "darwin_condwait.c")
		if t.Shim, err = proc.BuildDarwinShim(src, filepath.Join(root, "runs", "cache", "faketime")); err != nil {
			errs = append(errs, err)
		}
	}
	return t, errs
}

func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			if _, err := os.Stat(filepath.Join(dir, "harness", "profiles")); err == nil {
				return dir, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("run hsrun inside the repository (no go.mod with harness/profiles above cwd)")
		}
		dir = parent
	}
}

// flashrankModel is the reranker model the server loads at startup even with reranking off.
const flashrankModel = "ms-marco-MiniLM-L-12-v2"

// flashrankCache downloads the model once, on the real clock, into runs/cache/flashrank.
func (t *tools) flashrankCache() (string, error) {
	dir := filepath.Join(t.Root, "runs", "cache", "flashrank")
	if _, err := os.Stat(filepath.Join(dir, flashrankModel)); err == nil {
		return dir, nil
	}
	cmd := exec.Command(t.RefPy, "-I", "-c",
		"import sys\nfrom flashrank import Ranker\nRanker(model_name=sys.argv[1], cache_dir=sys.argv[2])",
		flashrankModel, dir)
	cmd.Env = baseEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("fetch flashrank model: %w\n%s", err, out)
	}
	return dir, nil
}

// baseEnv is what a child gets besides its profile: no ambient HINDSIGHT_* can leak in.
func baseEnv() []string {
	env := []string{"PATH=/usr/bin:/bin"}
	if h, err := os.UserHomeDir(); err == nil {
		env = append(env, "HOME="+h)
	}
	return env
}

func platform() string { return runtime.GOOS + "/" + runtime.GOARCH }
