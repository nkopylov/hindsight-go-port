package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/scenario"
)

func TestProblemsForMatchesAbsoluteAndRelativePaths(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	rel := filepath.Join("corpus", "phase4", "queue", "Q01.yaml")
	problems := []scenario.Problem{
		{Where: rel, Msg: "corpus mismatch"},
		{Where: rel + " 02-retain", Msg: "step rule"},
		{Where: filepath.Join("corpus", "phase4", "queue", "Q010.yaml"), Msg: "other file"},
		{Where: "README.md", Msg: "coverage"},
	}
	for _, f := range []string{rel, filepath.Join(wd, rel), "./" + rel} {
		got := problemsFor(problems, []string{filepath.Clean(f)})
		if len(got) != 2 || got[0].Msg != "corpus mismatch" || got[1].Msg != "step rule" {
			t.Errorf("%s: got %v", f, got)
		}
	}
}
