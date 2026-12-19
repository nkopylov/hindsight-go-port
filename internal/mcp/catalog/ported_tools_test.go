package catalog

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

// Ports of the tests of tests/test_mcp_tools.py and tests/test_mcp_tool_pair_parity.py that read
// the tool definitions (registration sets, descriptions, annotations, schemas) rather than run a
// tool body. Python registers a subset with MCPToolsConfig(tools=...); here that is the allowlist.

var (
	mentalModelTools = []string{"list_mental_models", "get_mental_model", "create_mental_model", "update_mental_model",
		"delete_mental_model", "refresh_mental_model"}
	pageTools = []string{"get_page_tree", "search_pages", "get_page", "create_page_folder", "create_page",
		"update_page_node", "delete_page_node"}
)

func names(tools []Tool) []string {
	out := make([]string, len(tools))
	for i, t := range tools {
		out[i] = t.Name
	}
	return out
}

func sameSet(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

func registered(mode Mode, allow []string) []string {
	return names(Tools(mode, Options{EnabledTools: &allow}))
}

func decode(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	if len(raw) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func tool(t *testing.T, mode Mode, name string) Tool {
	t.Helper()
	tl, ok := Get(mode, name)
	if !ok {
		t.Fatalf("%s has no %s", mode, name)
	}
	return tl
}

func TestPortedToolRegistration(t *testing.T) {
	t.Run("test_tools_registered_multi_bank", func(t *testing.T) {
		if got := registered(Multi, mentalModelTools); !sameSet(got, mentalModelTools) {
			t.Errorf("registered %v", got)
		}
	})
	t.Run("test_tools_registered_single_bank", func(t *testing.T) {
		if got := registered(Single, mentalModelTools); !sameSet(got, mentalModelTools) {
			t.Errorf("registered %v", got)
		}
	})
	t.Run("pages/test_tools_registered", func(t *testing.T) {
		if got := registered(Multi, pageTools); !sameSet(got, pageTools) {
			t.Errorf("registered %v", got)
		}
	})
	t.Run("pages/test_tools_registered_single_bank", func(t *testing.T) {
		if got := registered(Single, pageTools); !sameSet(got, pageTools) {
			t.Errorf("registered %v", got)
		}
	})
	// The reference counts 54 with knowledge banks on; the port serves the catalogue with them off.
	t.Run("test_mental_model_tools_in_default_set", func(t *testing.T) {
		got := names(Tools(Multi, Options{}))
		for _, n := range []string{"list_mental_models", "create_mental_model", "refresh_mental_model", "list_directives",
			"list_memories", "list_documents", "list_operations", "list_tags", "get_bank", "get_bank_stats", "update_bank",
			"delete_bank", "clear_memories", "sync_retain", "clear_mental_model", "update_memory", "invalidate_memory",
			"get_page_tree", "create_page", "delete_page_node", "search_mental_models"} {
			if !slices.Contains(got, n) {
				t.Errorf("default set lacks %s", n)
			}
		}
		if len(got) != 44 {
			t.Errorf("default set has %d tools, want 44 (54 minus the 10 knowledge-bank tools)", len(got))
		}
	})
	t.Run("test_all_tools_have_nonempty_descriptions", func(t *testing.T) {
		for _, mode := range []Mode{Multi, Single} {
			for _, tl := range Tools(mode, Options{}) {
				if strings.TrimSpace(tl.Description) == "" {
					t.Errorf("%s %s has an empty description", mode, tl.Name)
				}
			}
		}
	})
}

func TestPortedToolAnnotations(t *testing.T) {
	hint := func(t *testing.T, mode Mode, name, key string) any {
		t.Helper()
		ann := decode(t, tool(t, mode, name).Annotations)
		if ann == nil {
			t.Fatalf("%s has no annotations", name)
		}
		return ann[key]
	}
	check := func(t *testing.T, mode Mode, name string, want map[string]any) {
		t.Helper()
		for k, v := range want {
			if got := hint(t, mode, name, k); got != v {
				t.Errorf("%s %s.%s = %v, want %v", mode, name, k, got, v)
			}
		}
	}
	t.Run("test_read_only_tool", func(t *testing.T) {
		check(t, Multi, "recall", map[string]any{"readOnlyHint": true, "openWorldHint": false})
	})
	t.Run("test_reflect_is_read_only", func(t *testing.T) {
		check(t, Multi, "reflect", map[string]any{"readOnlyHint": true, "openWorldHint": false})
	})
	t.Run("test_destructive_tool", func(t *testing.T) {
		check(t, Multi, "delete_bank", map[string]any{"readOnlyHint": false, "destructiveHint": true})
	})
	t.Run("test_write_tool_is_not_destructive", func(t *testing.T) {
		check(t, Multi, "retain", map[string]any{"readOnlyHint": false, "destructiveHint": false})
	})
	t.Run("test_annotations_apply_in_single_bank_mode", func(t *testing.T) {
		check(t, Single, "recall", map[string]any{"readOnlyHint": true})
	})
	t.Run("pages/test_read_only_annotations", func(t *testing.T) {
		for _, n := range []string{"get_page_tree", "search_pages", "get_page"} {
			check(t, Multi, n, map[string]any{"readOnlyHint": true})
		}
		check(t, Multi, "delete_page_node", map[string]any{"destructiveHint": true})
		check(t, Multi, "create_page", map[string]any{"destructiveHint": false})
	})
	t.Run("search_mental_models/test_read_only_annotation", func(t *testing.T) {
		for _, mode := range []Mode{Multi, Single} {
			check(t, mode, "search_mental_models", map[string]any{"readOnlyHint": true})
		}
	})
	t.Run("documents/test_update_document_is_marked_destructive", func(t *testing.T) {
		for _, mode := range []Mode{Multi, Single} {
			check(t, mode, "update_document", map[string]any{"destructiveHint": true, "readOnlyHint": false})
		}
	})
}

// refs is every $defs name a schema fragment points at, at any depth.
func refs(node any) map[string]bool {
	out := map[string]bool{}
	switch x := node.(type) {
	case map[string]any:
		if r, ok := x["$ref"].(string); ok {
			out[r[strings.LastIndex(r, "/")+1:]] = true
		}
		for _, v := range x {
			maps.Copy(out, refs(v))
		}
	case []any:
		for _, v := range x {
			maps.Copy(out, refs(v))
		}
	}
	return out
}

func TestPortedToolSchemas(t *testing.T) {
	t.Run("test_no_tool_input_schema_is_recursive", func(t *testing.T) {
		all := Tools(Multi, Options{})
		if !slices.Contains(names(all), "create_mental_model") || !slices.Contains(names(all), "create_page") {
			t.Fatal("catalogue lacks the trigger tools")
		}
		for _, tl := range all {
			defs, _ := decode(t, tl.InputSchema)["$defs"].(map[string]any)
			for start, def := range defs {
				seen, todo := map[string]bool{}, refs(def)
				for len(todo) > 0 {
					var ref string
					for ref = range todo {
						break
					}
					delete(todo, ref)
					if ref == start {
						t.Errorf("%s: $defs/%s refers back to itself", tl.Name, start)
						break
					}
					if !seen[ref] {
						seen[ref] = true
						maps.Copy(todo, refs(defs[ref]))
					}
				}
			}
		}
	})
	for _, mode := range []Mode{Multi, Single} {
		t.Run("test_no_tool_wraps_its_json_text_in_structured_content/"+string(mode), func(t *testing.T) {
			for _, tl := range Tools(mode, Options{}) {
				if out := decode(t, tl.OutputSchema); out != nil && out["x-fastmcp-wrap-result"] != nil && out["x-fastmcp-wrap-result"] != false {
					t.Errorf("%s duplicates its result", tl.Name)
				}
			}
		})
	}
	for _, name := range []string{"recall", "reflect"} {
		t.Run("test_schema_lists_all_modes/"+name, func(t *testing.T) {
			props, _ := decode(t, tool(t, Multi, name).InputSchema)["properties"].(map[string]any)
			tm, _ := props["tags_match"].(map[string]any)
			enum, _ := tm["enum"].([]any)
			var got []string
			for _, e := range enum {
				got = append(got, e.(string))
			}
			if !sameSet(got, []string{"any", "all", "any_strict", "all_strict", "exact"}) {
				t.Errorf("enum %v", got)
			}
		})
	}
}

// The pair-parity tests read Python's two registrations of each tool; the port has one body per
// tool and the two schemas are the prod-freeze goldens, so the parity is checked on those.
func TestPortedToolPairParity(t *testing.T) {
	var pairs []string
	for _, tl := range Tools(Single, Options{}) {
		if _, ok := Get(Multi, tl.Name); ok {
			pairs = append(pairs, tl.Name)
		}
	}
	t.Run("test_the_tool_family_is_non_trivial", func(t *testing.T) {
		if len(pairs) < 30 {
			t.Errorf("%d pairs", len(pairs))
		}
	})
	schema := func(t *testing.T, mode Mode, name string) (props []string, bodies map[string]string, required []any) {
		t.Helper()
		var s struct {
			Properties json.RawMessage `json:"properties"`
			Required   []any           `json:"required"`
		}
		if err := json.Unmarshal(tool(t, mode, name).InputSchema, &s); err != nil {
			t.Fatal(err)
		}
		dec := json.NewDecoder(strings.NewReader(string(s.Properties)))
		bodies = map[string]string{}
		if _, err := dec.Token(); err != nil {
			t.Fatal(err)
		}
		for dec.More() {
			k, _ := dec.Token()
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				t.Fatal(err)
			}
			props = append(props, k.(string))
			bodies[k.(string)] = string(raw)
		}
		return props, bodies, s.Required
	}
	t.Run("test_both_copies_declare_the_same_parameters", func(t *testing.T) {
		for _, n := range pairs {
			mp, mb, mr := schema(t, Multi, n)
			sp, sb, sr := schema(t, Single, n)
			mp = slices.DeleteFunc(mp, func(p string) bool { return p == "bank_id" })
			delete(mb, "bank_id")
			mr = slices.DeleteFunc(mr, func(p any) bool { return p == "bank_id" })
			if !slices.Equal(mp, sp) || !maps.Equal(mb, sb) || !slices.Equal(mr, sr) {
				t.Errorf("%s: bank-id copy declares %v, session copy %v", n, mp, sp)
			}
		}
	})
	t.Run("test_only_the_bank_id_copy_takes_bank_id", func(t *testing.T) {
		for _, n := range pairs {
			mp, _, _ := schema(t, Multi, n)
			sp, _, _ := schema(t, Single, n)
			if !slices.Contains(mp, "bank_id") || slices.Contains(sp, "bank_id") {
				t.Errorf("%s: multi %v, single %v", n, mp, sp)
			}
		}
	})
}
