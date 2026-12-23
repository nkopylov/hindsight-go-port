package catalog

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const testdata = "../../../testdata/mcp"

var orderedMapType = reflect.TypeFor[*pyjson.OrderedMap]()

func readGolden(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(testdata, rel))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func loads(t *testing.T, b []byte) any {
	t.Helper()
	v, err := pyjson.Loads(b)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func get(v any, path ...string) any {
	for _, k := range path {
		m, ok := v.(*pyjson.OrderedMap)
		if !ok {
			return nil
		}
		v, _ = m.Get(k)
	}
	return v
}

func goldenResult(t *testing.T, b []byte) []byte {
	t.Helper()
	const head = `{"jsonrpc":"2.0","id":2,"result":`
	if !bytes.HasPrefix(b, []byte(head)) || !bytes.HasSuffix(b, []byte("}")) {
		t.Fatalf("unexpected golden envelope %.60q", b)
	}
	return b[len(head) : len(b)-1]
}

func TestCatalogStatic(t *testing.T) {
	for _, m := range []string{"multi", "single", "kb"} {
		got, err := goldenFS.ReadFile("golden/" + m + "-tools-list.wire.json")
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, readGolden(t, "prod/"+m+"-tools-list.wire.json")) {
			t.Errorf("golden/%s-tools-list.wire.json is stale: run go generate ./internal/mcp/catalog", m)
		}
	}
}

func TestCatalogGolden(t *testing.T) {
	instructions := "  Всегда сначала recall — then retain.\n"
	enabled := []string{"recall", "retain", "search_knowledge_base", "list_banks", "no_such_tool", "search_knowledge_bank", "list_knowledge_banks"}
	profiles := []struct {
		dir  string
		opts Options
	}{
		{"prod", Options{}},
		{"prod/instructions", Options{Instructions: &instructions}},
		{"prod/enabled-tools", Options{EnabledTools: &enabled}},
	}
	for _, p := range profiles {
		for label, mode := range map[string]Mode{"multi": Multi, "single": Single, "kb": Knowledge} {
			t.Run(p.dir+"/"+label, func(t *testing.T) {
				want := goldenResult(t, readGolden(t, p.dir+"/"+label+"-tools-list.wire.json"))
				got := ListResult(Tools(mode, p.opts))
				if !reflect.DeepEqual(loads(t, got), loads(t, want)) {
					t.Fatalf("tools/list differs from golden as parsed JSON")
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("tools/list bytes differ from golden")
				}
			})
		}
	}
}

func TestCatalogEmptyAllowlist(t *testing.T) {
	for _, list := range [][]string{{}, {"no_such_tool"}, {"list_banks", "get_bank_stats"}} {
		if got := Tools(Single, Options{EnabledTools: &list}); len(got) != 0 {
			t.Errorf("single %v: %d tools, want 0", list, len(got))
		}
	}
	blank := "  \t\n"
	if got := Tools(Multi, Options{Instructions: &blank}); !bytes.Equal(ListResult(got), ListResult(Tools(Multi, Options{}))) {
		t.Error("blank instructions changed the list")
	}
}

func TestCatalogOrderAndSets(t *testing.T) {
	var multi, single []string
	for _, tl := range Tools(Multi, Options{}) {
		multi = append(multi, tl.Name)
	}
	for _, tl := range Tools(Single, Options{}) {
		single = append(single, tl.Name)
	}
	if !slices.Equal(multi, Names) || len(Names) != 54 {
		t.Fatalf("multi order %v, want Names (54)", multi)
	}
	var wantSingle []string
	for _, n := range Names {
		if InSingle(n) {
			wantSingle = append(wantSingle, n)
		}
	}
	if !slices.Equal(single, wantSingle) || len(single) != 41 {
		t.Fatalf("single order %v, want %v", single, wantSingle)
	}
	var knowledge, wantKnowledge []string
	for _, tl := range Tools(Knowledge, Options{}) {
		knowledge = append(knowledge, tl.Name)
	}
	for _, n := range Names {
		if KnowledgeTools[n] && !MultiOnly[n] {
			wantKnowledge = append(wantKnowledge, n)
		}
	}
	if !slices.Equal(knowledge, wantKnowledge) || len(knowledge) != 8 {
		t.Fatalf("knowledge order %v, want %v", knowledge, wantKnowledge)
	}
	for _, s := range []map[string]bool{MultiOnly, ReadOnly, Destructive, Unaudited, KnowledgeTools, SessionTools} {
		for n := range s {
			if !Known(n) {
				t.Errorf("%q in a set is not a tool", n)
			}
		}
	}
	for old, n := range Renamed {
		if !Known(n) || Known(old) || Canonical(old) != n {
			t.Errorf("rename %s -> %s", old, n)
		}
	}
	for _, mode := range []Mode{Multi, Single, Knowledge} {
		for _, tl := range Tools(mode, Options{}) {
			ann := loads(t, tl.Annotations)
			ro, _ := get(ann, "readOnlyHint").(bool)
			_, hasDestr := ann.(*pyjson.OrderedMap).Get("destructiveHint")
			destr, _ := get(ann, "destructiveHint").(bool)
			if ro != ReadOnly[tl.Name] || hasDestr == ro || destr != Destructive[tl.Name] {
				t.Errorf("%s %s annotations %s disagree with the sets", mode, tl.Name, tl.Annotations)
			}
			if wantUnaudited := ReadOnly[tl.Name] && tl.Name != "recall" && tl.Name != "reflect"; Unaudited[tl.Name] != wantUnaudited {
				t.Errorf("%s: unaudited %v, want %v", tl.Name, Unaudited[tl.Name], wantUnaudited)
			}
			if g, ok := Get(mode, tl.Name); !ok || !bytes.Equal(g.Raw, tl.Raw) {
				t.Errorf("Get(%s, %s) differs from Tools", mode, tl.Name)
			}
		}
	}
}

func TestCatalogCoverage(t *testing.T) {
	n := 0
	for _, mode := range []Mode{Multi, Single, Knowledge} {
		for _, tl := range Tools(mode, Options{}) {
			typ, ok := ArgsType(tl.Name)
			if !ok {
				t.Errorf("%s: no argument struct", tl.Name)
				continue
			}
			if err := checkObject(typ, loads(t, tl.InputSchema).(*pyjson.OrderedMap), mode != Multi); err != nil {
				t.Errorf("%s %s: %v", mode, tl.Name, err)
			}
			if mode == Multi {
				n++
			}
		}
	}
	if n != 54 || len(argTypes) != 54 {
		t.Fatalf("covered %d tools, %d argument structs; want 54", n, len(argTypes))
	}
}

type field struct {
	name     string
	typ      reflect.Type
	def      *string
	required bool
}

func fields(typ reflect.Type, single bool) []field {
	var out []field
	for f := range typ.Fields() {
		name := f.Tag.Get("json")
		if name == "-" || (single && name == "bank_id" && typ.Name() != "CreateBankArgs") {
			continue
		}
		d, has := f.Tag.Lookup("default")
		fl := field{name: name, typ: f.Type, required: !has}
		if has {
			fl.def = &d
		}
		out = append(out, fl)
	}
	return out
}

func checkObject(typ reflect.Type, schema *pyjson.OrderedMap, single bool) error {
	if get(schema, "type") != "object" || get(schema, "additionalProperties") != false {
		return fmt.Errorf("not a closed object schema")
	}
	props, _ := get(schema, "properties").(*pyjson.OrderedMap)
	if props == nil {
		return fmt.Errorf("no properties")
	}
	fs := fields(typ, single)
	var names, required []string
	for _, f := range fs {
		names = append(names, f.name)
		if f.required {
			required = append(required, f.name)
		}
	}
	if !slices.Equal(names, props.Keys()) {
		return fmt.Errorf("fields %v, properties %v", names, props.Keys())
	}
	var wantReq []string
	if r, ok := get(schema, "required").([]any); ok {
		for _, x := range r {
			wantReq = append(wantReq, x.(string))
		}
	}
	if !slices.Equal(required, wantReq) {
		return fmt.Errorf("required %v, golden %v", required, wantReq)
	}
	for _, f := range fs {
		p, _ := props.Get(f.name)
		prop := p.(*pyjson.OrderedMap)
		gotDef, hasDef := prop.Get("default")
		if f.required {
			if hasDef {
				return fmt.Errorf("%s: required field but golden default %v", f.name, gotDef)
			}
		} else {
			if !hasDef {
				return fmt.Errorf("%s: default %s but golden has none", f.name, *f.def)
			}
			want, err := pyjson.Loads([]byte(*f.def))
			if err != nil {
				return fmt.Errorf("%s: default tag: %v", f.name, err)
			}
			if !reflect.DeepEqual(want, gotDef) {
				return fmt.Errorf("%s: default %s, golden %v", f.name, *f.def, gotDef)
			}
		}
		if err := checkType(f.typ, prop); err != nil {
			return fmt.Errorf("%s: %v", f.name, err)
		}
	}
	return nil
}

func checkType(typ reflect.Type, prop *pyjson.OrderedMap) error {
	inner, nullable := prop, false
	if typ.Kind() == reflect.Interface {
		return checkScopes(prop)
	}
	if alts, ok := get(prop, "anyOf").([]any); ok {
		if len(alts) != 2 || get(alts[1], "type") != "null" {
			return fmt.Errorf("unexpected anyOf %v", alts)
		}
		inner, nullable = alts[0].(*pyjson.OrderedMap), true
	}
	goNullable := typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice
	if nullable != goNullable {
		return fmt.Errorf("Go type %s, schema nullable %v", typ, nullable)
	}
	if typ.Kind() == reflect.Pointer && typ != orderedMapType && typ.Elem().Kind() != reflect.Struct {
		typ = typ.Elem()
	}
	switch get(inner, "type") {
	case "string":
		if typ.Kind() != reflect.String {
			return fmt.Errorf("Go type %s for a string", typ)
		}
	case "integer":
		if typ.Kind() != reflect.Int {
			return fmt.Errorf("Go type %s for an integer", typ)
		}
	case "boolean":
		if typ.Kind() != reflect.Bool {
			return fmt.Errorf("Go type %s for a boolean", typ)
		}
	case "array":
		if typ.Kind() != reflect.Slice {
			return fmt.Errorf("Go type %s for an array", typ)
		}
		items, _ := get(inner, "items").(*pyjson.OrderedMap)
		if items == nil {
			return fmt.Errorf("array without items")
		}
		elem := typ.Elem()
		switch get(items, "type") {
		case "string":
			if elem.Kind() != reflect.String {
				return fmt.Errorf("Go element %s for string items", elem)
			}
		case "object":
			if elem != orderedMapType {
				return fmt.Errorf("Go element %s for object items", elem)
			}
		default:
			return fmt.Errorf("unexpected items %v", items.Keys())
		}
	case "object":
		if _, closed := inner.Get("properties"); closed {
			if typ.Kind() != reflect.Pointer || typ.Elem().Kind() != reflect.Struct {
				return fmt.Errorf("Go type %s for an inline model", typ)
			}
			return checkObject(typ.Elem(), inner, false)
		}
		if typ != orderedMapType {
			return fmt.Errorf("Go type %s for a free object", typ)
		}
	default:
		return fmt.Errorf("unexpected schema type %v", get(inner, "type"))
	}
	return nil
}

// checkScopes accepts only the observation_scopes union: a mode name, a list of tag lists, or null.
func checkScopes(prop *pyjson.OrderedMap) error {
	alts, _ := get(prop, "anyOf").([]any)
	if len(alts) != 3 || get(alts[0], "type") != "string" || get(alts[1], "type") != "array" || get(alts[2], "type") != "null" {
		return fmt.Errorf("not the observation_scopes union: %v", prop.Keys())
	}
	if enum, _ := get(alts[0], "enum").([]any); !reflect.DeepEqual(enum, []any{"per_tag", "combined", "all_combinations", "shared"}) {
		return fmt.Errorf("scope modes %v", enum)
	}
	items, _ := get(alts[1], "items").(*pyjson.OrderedMap)
	if items == nil || get(items, "type") != "array" || get(get(items, "items"), "type") != "string" {
		return fmt.Errorf("scope lists are not lists of strings")
	}
	return nil
}
