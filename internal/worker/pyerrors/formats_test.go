package pyerrors_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors/errspec"
)

// Row is one line of testdata/errors/class_map.tsv.
type Row struct {
	ID, Go, Class string
	MRO           []string
	Spec          errspec.Spec
	Str           string
}

func readTable(t *testing.T) []Row {
	t.Helper()
	data, err := os.ReadFile("../../../testdata/errors/class_map.tsv")
	if err != nil {
		t.Fatal(err)
	}
	var rows []Row
	for i, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")[1:] {
		f := strings.Split(line, "\t")
		if len(f) != 6 {
			t.Fatalf("line %d: %d fields", i+2, len(f))
		}
		r := Row{ID: f[0], Go: f[1], Class: f[2], MRO: strings.Split(f[3], ",")}
		if r.Spec, err = errspec.Parse(f[4]); err != nil {
			t.Fatalf("%s: spec: %v", r.ID, err)
		}
		if err := json.Unmarshal([]byte(f[5]), &r.Str); err != nil {
			t.Fatalf("%s: str: %v", r.ID, err)
		}
		rows = append(rows, r)
	}
	return rows
}

func TestFormatTable(t *testing.T) {
	rows := readTable(t)
	n := 0
	for _, r := range rows {
		if r.Go != "spec" {
			continue
		}
		n++
		err, berr := errspec.Build(r.Spec)
		if berr != nil {
			t.Errorf("%s: %v", r.ID, berr)
			continue
		}
		if got := pyerrors.FormatTaskError(err); got != r.Str {
			t.Errorf("%s: format_task_error\n go %q\npy  %q", r.ID, got, r.Str)
		}
		if got := pyerrors.Class(err); got != r.Class {
			t.Errorf("%s: class go %q, python %q", r.ID, got, r.Class)
		}
		for _, base := range r.MRO {
			if !pyerrors.IsInstance(err, base) {
				t.Errorf("%s: not an instance of %s", r.ID, base)
			}
		}
	}
	if n < 30 {
		t.Fatalf("only %d rows with a Go builder", n)
	}
	t.Logf("%d of %d rows built in Go and equal", n, len(rows))
}

func TestChainWalk(t *testing.T) {
	inner := &pyerrors.Error{Class: "ValueError", Msg: "fold behind"}
	ctx := &pyerrors.Error{Class: "RuntimeError", Msg: "outer", Ctx: inner}
	var seen []string
	pyerrors.Walk(ctx, func(e error) bool { seen = append(seen, pyerrors.ClassOf(e)); return false })
	if strings.Join(seen, ",") != "RuntimeError,ValueError" {
		t.Fatalf("context not followed: %v", seen)
	}
	both := &pyerrors.Error{Class: "RuntimeError", Msg: "x", Cause: &pyerrors.Error{Class: "KeyError"}, Ctx: inner}
	seen = nil
	pyerrors.Walk(both, func(e error) bool { seen = append(seen, pyerrors.ClassOf(e)); return false })
	if strings.Join(seen, ",") != "RuntimeError,KeyError" {
		t.Fatalf("cause must win over context: %v", seen)
	}
}
