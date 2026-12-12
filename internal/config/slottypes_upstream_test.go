package config

import (
	"go/ast"
	goparser "go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestAllOperationTypesHaveSlotReservationConfig ports
// test_worker.py::test_all_operation_types_have_slot_reservation_config: every operation_type the
// Python engine submits, and every one the Go port submits, is a reservable worker slot type.
func TestAllOperationTypesHaveSlotReservationConfig(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(file), "..", "..")
	slots := WorkerSlotTypes()

	engine, err := os.ReadFile(filepath.Join(root, "reference", "hindsight-api-slim", "hindsight_api", "engine", "memory_engine.py"))
	if err != nil {
		t.Skip(err)
	}
	python := map[string]bool{}
	for _, m := range regexp.MustCompile(`\boperation_type="([^"]*)"`).FindAllSubmatch(engine, -1) {
		python[string(m[1])] = true
	}
	if len(python) == 0 {
		t.Fatal("no operation_type keyword found in memory_engine.py")
	}

	golang := map[string]bool{}
	fset := token.NewFileSet()
	err = filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, err := goparser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			kv, ok := n.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "OperationType" {
				if lit, ok := kv.Value.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if v, err := strconv.Unquote(lit.Value); err == nil {
						golang[v] = true
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(golang) == 0 {
		t.Fatal("no OperationType literal found in internal/")
	}

	for side, types := range map[string]map[string]bool{"memory_engine.py": python, "the Go port": golang} {
		var missing []string
		for typ := range types {
			if !slices.Contains(slots, typ) {
				missing = append(missing, typ)
			}
		}
		slices.Sort(missing)
		if len(missing) > 0 {
			t.Errorf("operation types %v used in %s are missing from the worker slot types", missing, side)
		}
	}
}
