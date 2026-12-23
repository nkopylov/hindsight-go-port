package config

import (
	"go/ast"
	goparser "go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// notReaders name configuration fields without acting on them: tables, response models, validation.
// The prompt preview shows what a decision model would be asked.
var notReaders = []string{"internal/prompts/preview/reflect.go", "internal/config/fields.gen.go", "internal/config/validate.go", "internal/config/config.go", "internal/config/ignored.go",
	"internal/configresolver/fields.go", "internal/configresolver/validate.go", "internal/httpapi/apiresp/models.gen.go",
	"internal/httpapi/apireq/models.gen.go", "internal/httpapi/routes.gen.go",
	"internal/banktemplate/", "internal/httpapi/binding/", "internal/harness/"}

var usedNameRe = regexp.MustCompile(`\.\w+|"\w+"`)

// portNames are the selectors (".Name") and the quoted words of the server's own Go files that can use a setting.
func portNames(t *testing.T) map[string]bool {
	t.Helper()
	root := filepath.Join("..", "..")
	names := map[string]bool{}
	for _, dir := range []string{"internal", "cmd/hindsight-api", "cmd/hindsight-admin", "cmd/hshealth"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			if err != nil || d.IsDir() || !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") ||
				slices.ContainsFunc(notReaders, func(n string) bool { return strings.HasPrefix(rel, n) }) {
				return err
			}
			b, err := os.ReadFile(p)
			for _, m := range usedNameRe.FindAll(b, -1) {
				names[string(m)] = true
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return names
}

// envsOfFields is the variables each field's parser reads, and every variable name the original has, both from
// fields.gen.go and the custom parsers.
func envsOfFields(t *testing.T) (byField map[string][]string, all []string) {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	consts, funcs := map[string]string{}, map[string]*ast.FuncDecl{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := goparser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				funcs[d.Name.Name] = d
			case *ast.GenDecl:
				for _, sp := range d.Specs {
					if vs, ok := sp.(*ast.ValueSpec); ok && len(vs.Values) == 1 && strings.HasPrefix(vs.Names[0].Name, "env") {
						if lit, ok := vs.Values[0].(*ast.BasicLit); ok {
							consts[vs.Names[0].Name], _ = strconv.Unquote(lit.Value)
						}
					}
				}
			}
		}
	}
	for _, v := range consts {
		all = append(all, v)
	}
	slices.Sort(all)
	var envs func(n ast.Node, seen map[string]bool) []string
	envs = func(n ast.Node, seen map[string]bool) (out []string) {
		ast.Inspect(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BasicLit:
				if v, err := strconv.Unquote(n.Value); err == nil && strings.HasPrefix(v, "HINDSIGHT_") {
					out = append(out, v)
				}
			case *ast.Ident:
				if v, ok := consts[n.Name]; ok {
					out = append(out, v)
				}
			case *ast.SelectorExpr:
				name := n.Sel.Name
				if name == "pre" {
					name = "readPrelude"
				}
				if f := funcs[name]; f != nil && f.Recv != nil && !seen[name] {
					seen[name] = true
					out = append(out, envs(f.Body, seen)...)
				}
			}
			return true
		})
		return out
	}
	byField = map[string][]string{}
	for _, st := range funcs["readFields"].Body.List {
		if as, ok := st.(*ast.AssignStmt); ok {
			byField[as.Lhs[0].(*ast.SelectorExpr).Sel.Name] = envs(as.Rhs[0], map[string]bool{})
		}
	}
	return byField, all
}

// TestIgnoredListIsComplete: every setting of the original is either used by the port, refused at startup, or in the
// ignored list, and none is in two of them. A new or newly used setting fails here until the list says what is true.
func TestIgnoredListIsComplete(t *testing.T) {
	names := portNames(t)
	byField, all := envsOfFields(t)
	// Refused at startup, so nothing else reads them.
	used := map[string]bool{"HINDSIGHT_API_KB_STORE_EXTENSION": true, "HINDSIGHT_API_KB_INGEST_STRATEGIES": true}
	fields := 0
	for _, part := range []reflect.Type{reflect.TypeFor[StaticConfig](), reflect.TypeFor[BankConfig]()} {
		for i := range part.NumField() {
			f := part.Field(i)
			py := f.Tag.Get("py")
			fields++
			// profile, graph_retriever: other things in the port have these names too. file_storage_extension: only
			// hindsight-admin reads it, the server ignores it.
			if py == "profile" || py == "graph_retriever" || py == "file_storage_extension" || !names["."+f.Name] && !names[`"`+py+`"`] {
				continue
			}
			for _, e := range byField[f.Name] {
				used[e] = true
			}
		}
	}
	if fields < 600 || len(all) < 600 {
		t.Fatalf("%d fields and %d variables: the scan lost some", fields, len(all))
	}
	for _, e := range all {
		if names[`"`+e+`"`] {
			used[e] = true
		}
		switch why := ignoredReason(e); {
		case !used[e] && why == "":
			t.Errorf("%s: nothing reads it; use it, or add it to ignored", e)
		case used[e] && why != "":
			t.Errorf("%s: used by the port, but listed as ignored (%s)", e, why)
		}
	}
}

func TestIgnored(t *testing.T) {
	got := Ignored([]string{
		"HINDSIGHT_API_RETAIN_LLM_1_CODEX_HOME=/x", "HINDSIGHT_API_LLM_2_LITELLMROUTER_CONFIG=secret-key", "HINDSIGHT_API_LLM_1_PROVIDER=openai",
		"HINDSIGHT_API_LLM_1_API_KEY=k", `HINDSIGHT_API_LLM_STRATEGY={"mode":"failover"}`,
		"HINDSIGHT_API_OTEL_TRACES_ENABLED=true", "HINDSIGHT_API_DECISION_MODEL_PROVIDER=typesafe", "HINDSIGHT_API_KB_EMBEDDINGS_DEVICE=cpu",
		// defaults, switches turned off, settings that work, and strangers
		"HINDSIGHT_API_LOG_FORMAT=text", "HINDSIGHT_API_METRICS_INCLUDE_BANK_ID=False", "HINDSIGHT_API_ENABLE_KB=false", "HINDSIGHT_API_LOOP_WATCHDOG_ENABLED=true",
		"HINDSIGHT_API_RECALL_DECISION_MODEL_PROVIDER=none", "HINDSIGHT_API_MIGRATION_CONCURRENCY=1", "HINDSIGHT_API_READ_DATABASE_URL=",
		"HINDSIGHT_API_PORT=9", "HINDSIGHT_API_RERANKER_1_PROVIDER=rrf", "HINDSIGHT_API_LLM_MODEL=x", "HOME=/x", "HINDSIGHT_API_NOPE=1",
		"HINDSIGHT_API_RERANKER_LOCAL_FP16=true", "HINDSIGHT_API_RERANKER_LOCAL_MODEL=x", "HINDSIGHT_API_EMBEDDINGS_LOCAL_MAX_CONCURRENT=2",
	})
	want := []string{
		"HINDSIGHT_API_DECISION_MODEL_PROVIDER set without effect: decision models are not available",
		"HINDSIGHT_API_OTEL_TRACES_ENABLED set without effect: there is no tracing",
		"HINDSIGHT_API_KB_EMBEDDINGS_DEVICE set without effect: only the local embedder and the audio and video splitters of Hindsight's Python server read it",
		"HINDSIGHT_API_LLM_2_LITELLMROUTER_CONFIG, HINDSIGHT_API_RETAIN_LLM_1_CODEX_HOME set without effect: this LLM provider is not available",
		"HINDSIGHT_API_RERANKER_LOCAL_FP16 set without effect: local models always run on the CPU with the server's own code, without batches",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
