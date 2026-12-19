package banks

import (
	"go/ast"
	goparser "go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Upstream test_ensure_bank_exists_optimization.py::test_in_transaction_bank_create_only_goes_through_write_in_bank
// (f0c89ac28): only WriteInBank creates a bank on a caller's transaction.
func TestInTransactionBankCreateOnlyGoesThroughWriteInBank(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	internal := filepath.Join(filepath.Dir(file), "..")
	fset := token.NewFileSet()
	var callers []string
	err := filepath.WalkDir(internal, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
			strings.Contains(path, filepath.Join("retain", "drivertest")) {
			return err
		}
		f, err := goparser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "EnsureBankExists" || len(call.Args) != 4 {
					return true
				}
				if id, ok := call.Args[3].(*ast.Ident); ok && id.Name == "nil" {
					return true
				}
				if fn.Name.Name != "WriteInBank" {
					callers = append(callers, fset.Position(call.Pos()).String())
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(callers) > 0 {
		t.Errorf("EnsureBankExists on a caller's transaction outside WriteInBank: %v", callers)
	}
}
