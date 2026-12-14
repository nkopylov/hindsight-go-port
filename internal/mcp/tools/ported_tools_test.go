package tools

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/server"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Ports of the tests in tests/test_mcp_tools.py for the tools of this package's first part. The
// reference's MagicMock engine is the echo engine with the fixture's answers in results.

func fixtureResults() map[string]any {
	return map[string]any{
		"submit_async_retain":  om("operation_id", "op-retain"),
		"list_memory_units":    om("items", []any{om("id", "mem-1", "content", "Test")}, "total", 1),
		"get_memory_unit":      om("id", "mem-1", "content", "Test memory"),
		"update_memory_unit":   om("id", "mem-1", "state", "valid"),
		"list_documents":       om("items", []any{om("id", "doc-1", "name", "Test Doc")}, "total", 1),
		"get_document":         om("id", "doc-1", "name", "Test Doc"),
		"delete_document":      om("deleted_memories", 5),
		"list_operations":      om("items", []any{om("id", "op-1", "status", "completed")}),
		"get_operation_status": om("id", "op-1", "status", "completed", "progress", 100),
		"cancel_operation":     om("id", "op-1", "status", "cancelled"),
		"list_tags":            om("items", []any{"tag1", "tag2"}, "total", 2),
		"get_bank_profile":     om("id", "test-bank", "name", "Test Bank", "mission", "Testing"),
		"ensure_bank_profile":  om("id", "test-bank", "name", "Test Bank", "mission", "Testing"),
		"get_bank_stats":       om("nodes", 100, "links", 50),
		"delete_bank":          om("deleted_memories", 10, "deleted_entities", 5),
		"list_banks":           []any{},
	}
}

func quiet(e Engine) *Tools {
	return &Tools{Engine: e, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func newFixture() *echoEngine { return &echoEngine{results: fixtureResults()} }

// run calls tool on the bank-id endpoint (multi) or the session-bank endpoint, session bank test-bank.
func runTool(t *testing.T, e *echoEngine, multi bool, tool, arguments string) *server.Result {
	t.Helper()
	ep := server.Single
	if multi {
		ep = server.Multi
	}
	r, err := quiet(e).Call(context.Background(), &server.Call{Endpoint: ep, Bank: "test-bank", Tool: tool,
		CalledAs: tool, Arguments: json.RawMessage(arguments), RC: &engine.RequestContext{}})
	if err != nil {
		t.Fatalf("%s(%s): %v", tool, arguments, err)
	}
	return r
}

func runErr(e *echoEngine, multi bool, tool, arguments string) error {
	ep := server.Single
	if multi {
		ep = server.Multi
	}
	_, err := quiet(e).Call(context.Background(), &server.Call{Endpoint: ep, Bank: "test-bank", Tool: tool,
		CalledAs: tool, Arguments: json.RawMessage(arguments), RC: &engine.RequestContext{}})
	return err
}

// parsed is the result as Python would read it: json.loads of the text.
func parsed(t *testing.T, r *server.Result) *pyjson.OrderedMap {
	t.Helper()
	v, err := pyjson.LoadsString(r.Text)
	if err != nil {
		t.Fatalf("result is not JSON: %q", r.Text)
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		t.Fatalf("result is not an object: %q", r.Text)
	}
	return m
}

func get(m *pyjson.OrderedMap, k string) any {
	v, _ := m.Get(k)
	return v
}

func dumps(v any) string {
	s, _ := pyjson.Dumps(v, pyjson.Options{})
	return s
}

func mustCall(t *testing.T, e *echoEngine, name string) echoCall {
	t.Helper()
	c, ok := e.last(name)
	if !ok {
		t.Fatalf("engine %s not called", name)
	}
	return c
}

func eq(t *testing.T, what string, got, want any) {
	t.Helper()
	if g, w := dumps(got), dumps(want); g != w {
		t.Errorf("%s = %s, want %s", what, g, w)
	}
}

func TestPortedRetainNewParams(t *testing.T) {
	item := func(e *echoEngine) *pyjson.OrderedMap {
		return mustCall(t, e, "submit_async_retain").kw("contents").([]any)[0].(*pyjson.OrderedMap)
	}
	t.Run("test_retain_with_tags", func(t *testing.T) {
		e := newFixture()
		runTool(t, e, true, "retain", `{"content":"test","tags":["user:123","project:alpha"]}`)
		eq(t, "tags", get(item(e), "tags"), []any{"user:123", "project:alpha"})
	})
	t.Run("test_retain_with_metadata", func(t *testing.T) {
		e := newFixture()
		runTool(t, e, true, "retain", `{"content":"test","metadata":{"source":"slack"}}`)
		eq(t, "metadata", get(item(e), "metadata"), om("source", "slack"))
	})
	t.Run("test_retain_with_document_id", func(t *testing.T) {
		e := newFixture()
		runTool(t, e, true, "retain", `{"content":"test","document_id":"doc-1"}`)
		eq(t, "document_id", get(item(e), "document_id"), "doc-1")
	})
	for _, multi := range []bool{true, false} {
		name := "test_retain_passes_strategy_to_the_worker"
		if !multi {
			name = "test_retain_passes_strategy_single_bank"
		}
		t.Run(name, func(t *testing.T) {
			e := newFixture()
			runTool(t, e, multi, "retain", `{"content":"test","strategy":"documents"}`)
			eq(t, "strategy", mustCall(t, e, "submit_async_retain").kw("strategy"), "documents")
		})
	}
	t.Run("test_retain_without_new_params_backward_compat", func(t *testing.T) {
		e := newFixture()
		r := runTool(t, e, true, "retain", `{"content":"test"}`)
		eq(t, "keys", item(e).Keys(), []string{"content", "context"})
		eq(t, "result", parsed(t, r), om("status", "accepted", "message", "Memory storage initiated", "operation_id", "op-retain"))
	})
}

func TestPortedRecallNewParams(t *testing.T) {
	recall := func(t *testing.T, multi bool, a string) echoCall {
		e := newFixture()
		runTool(t, e, multi, "recall", a)
		return mustCall(t, e, "recall_async")
	}
	t.Run("test_recall_default_budget_high", func(t *testing.T) {
		eq(t, "budget", recall(t, true, `{"query":"test"}`).kw("budget"), "<Budget.HIGH>")
	})
	t.Run("test_recall_budget_low", func(t *testing.T) {
		eq(t, "budget", recall(t, true, `{"query":"test","budget":"low"}`).kw("budget"), "<Budget.LOW>")
	})
	t.Run("test_recall_prefer_observations_defers_to_bank", func(t *testing.T) {
		eq(t, "omitted", recall(t, true, `{"query":"test"}`).kw("prefer_observations"), nil)
		eq(t, "false", recall(t, true, `{"query":"test","prefer_observations":false}`).kw("prefer_observations"), false)
	})
	t.Run("test_recall_rerank_prune_dedup", func(t *testing.T) {
		c := recall(t, true, `{"query":"test"}`)
		if _, ok := c.kwargs.Get("prune"); ok {
			t.Error("prune passed without rerank")
		}
		if _, ok := c.kwargs.Get("dedup"); ok {
			t.Error("dedup passed without rerank")
		}
		c = recall(t, true, `{"query":"test","rerank":{"prune":true}}`)
		eq(t, "prune", c.kw("prune"), true)
		eq(t, "dedup", c.kw("dedup"), nil)
		c = recall(t, true, `{"query":"test","rerank":{"prune":false,"dedup":true}}`)
		eq(t, "prune", c.kw("prune"), false)
		eq(t, "dedup", c.kw("dedup"), true)
	})
	t.Run("test_recall_with_types", func(t *testing.T) {
		eq(t, "fact_type", recall(t, true, `{"query":"test","types":["world"]}`).kw("fact_type"), []any{"world"})
	})
	t.Run("test_recall_default_types_all", func(t *testing.T) {
		eq(t, "fact_type", recall(t, true, `{"query":"test"}`).kw("fact_type"), []any{"experience", "world", "observation"})
	})
	t.Run("test_recall_with_tags", func(t *testing.T) {
		c := recall(t, true, `{"query":"test","tags":["project:x"]}`)
		eq(t, "tags", c.kw("tags"), []any{"project:x"})
		eq(t, "tags_match", c.kw("tags_match"), "any")
	})
	t.Run("test_recall_with_query_timestamp", func(t *testing.T) {
		eq(t, "question_date", recall(t, true, `{"query":"test","query_timestamp":"2024-01-01T00:00:00Z"}`).kw("question_date"),
			"<datetime 2024-01-01T00:00:00+00:00>")
	})
	t.Run("test_recall_with_tag_groups_negative_filter", func(t *testing.T) {
		c := recall(t, true, `{"query":"test","tag_groups":[{"not":{"tags":["closeout"],"match":"any_strict"}}]}`)
		eq(t, "tag_groups", c.kw("tag_groups"),
			[]any{om("<TagGroupNot>", om("filter", om("tags", []any{"closeout"}, "match", "any_strict", "resolve", "exact")))})
	})
	t.Run("test_recall_without_tag_groups_no_kwarg", func(t *testing.T) {
		if _, ok := recall(t, true, `{"query":"test"}`).kwargs.Get("tag_groups"); ok {
			t.Error("tag_groups passed")
		}
	})
	t.Run("test_recall_tags_and_tag_groups_mutually_exclusive", func(t *testing.T) {
		e := newFixture()
		r := runTool(t, e, true, "recall", `{"query":"test","tags":["project:x"],"tag_groups":[{"tags":["closeout"],"match":"any_strict"}]}`)
		if !strings.Contains(r.Text, "mutually exclusive") {
			t.Errorf("result %q", r.Text)
		}
		if _, ok := e.last("recall_async"); ok {
			t.Error("engine called")
		}
	})
	t.Run("test_recall_tag_groups_single_bank", func(t *testing.T) {
		c := recall(t, false, `{"query":"test","tag_groups":[{"tags":["scope:work"],"match":"all_strict"}]}`)
		if l, _ := c.kw("tag_groups").([]any); len(l) != 1 {
			t.Errorf("tag_groups %s", dumps(c.kw("tag_groups")))
		}
	})
	t.Run("test_recall_include_options_off_by_default", func(t *testing.T) {
		c := recall(t, true, `{"query":"test"}`)
		for _, k := range []string{"include_chunks", "include_entities", "include_source_facts"} {
			eq(t, k, c.kw(k), false)
		}
	})
	for _, multi := range []bool{true, false} {
		t.Run("test_recall_include_options_passed_through", func(t *testing.T) {
			c := recall(t, multi, `{"query":"test","include_chunks":true,"max_chunk_tokens":6000,"include_entities":true,`+
				`"max_entity_tokens":300,"include_source_facts":true,"max_source_facts_tokens":1000}`)
			for k, v := range map[string]any{"include_chunks": true, "max_chunk_tokens": 6000, "include_entities": true,
				"max_entity_tokens": 300, "include_source_facts": true, "max_source_facts_tokens": 1000} {
				eq(t, k, c.kw(k), v)
			}
		})
	}
}

func reflectWith(dump *pyjson.OrderedMap, structured any) *echoEngine {
	e := newFixture()
	e.results["reflect_async"] = &ReflectResult{Dump: dump, StructuredOutput: structured}
	return e
}

func TestPortedReflectNewParams(t *testing.T) {
	basedOn := om("world", []any{om("id", "fact-1", "text", "large provenance payload")})
	t.Run("test_reflect_with_max_tokens", func(t *testing.T) {
		e := newFixture()
		runTool(t, e, true, "reflect", `{"query":"test","max_tokens":2048}`)
		eq(t, "max_tokens", mustCall(t, e, "reflect_async").kw("max_tokens"), 2048)
	})
	t.Run("test_reflect_with_response_schema", func(t *testing.T) {
		e := reflectWith(om("text", "reflection"), om("answer", "yes"))
		r := runTool(t, e, true, "reflect", `{"query":"test","response_schema":{"type":"object","properties":{"answer":{"type":"string"}}}}`)
		eq(t, "response_schema", mustCall(t, e, "reflect_async").kw("response_schema"),
			om("type", "object", "properties", om("answer", om("type", "string"))))
		eq(t, "structured_output", get(parsed(t, r), "structured_output"), om("answer", "yes"))
	})
	t.Run("test_reflect_with_tags", func(t *testing.T) {
		e := newFixture()
		runTool(t, e, true, "reflect", `{"query":"test","tags":["scope:work"],"tags_match":"all"}`)
		c := mustCall(t, e, "reflect_async")
		eq(t, "tags", c.kw("tags"), []any{"scope:work"})
		eq(t, "tags_match", c.kw("tags_match"), "all")
	})
	t.Run("test_reflect_without_tags_no_tags_in_kwargs", func(t *testing.T) {
		e := newFixture()
		runTool(t, e, true, "reflect", `{"query":"test"}`)
		if _, ok := mustCall(t, e, "reflect_async").kwargs.Get("tags"); ok {
			t.Error("tags passed")
		}
	})
	for _, multi := range []bool{true, false} {
		t.Run("test_reflect_omits_based_on_by_default", func(t *testing.T) {
			e := reflectWith(om("text", "reflection", "based_on", basedOn), nil)
			r := runTool(t, e, multi, "reflect", `{"query":"test"}`)
			eq(t, "result", parsed(t, r), om("text", "reflection"))
			if _, ok := mustCall(t, e, "reflect_async").kwargs.Get("include_based_on"); ok {
				t.Error("include_based_on passed to the engine")
			}
		})
		t.Run("test_reflect_can_include_based_on", func(t *testing.T) {
			e := reflectWith(om("text", "reflection", "based_on", basedOn), nil)
			r := runTool(t, e, multi, "reflect", `{"query":"test","include_based_on":true}`)
			eq(t, "based_on", get(parsed(t, r), "based_on"), basedOn)
		})
	}
}

func TestPortedReflectTraceOmission(t *testing.T) {
	payload := func() *pyjson.OrderedMap {
		return om("text", "answer", "based_on", om("world", []any{}),
			"tool_trace", []any{om("tool", "recall", "output", strings.Repeat("x", 1000))},
			"llm_trace", []any{om("model", "test", "output", strings.Repeat("y", 1000))},
			"directives_applied", []any{om("id", "d1", "name", "Tone", "content", strings.Repeat("z", 1000))})
	}
	has := func(m *pyjson.OrderedMap, k string) bool { _, ok := m.Get(k); return ok }
	for _, multi := range []bool{true, false} {
		t.Run("test_trace_omitted_by_default", func(t *testing.T) {
			d := parsed(t, runTool(t, reflectWith(payload(), nil), multi, "reflect", `{"query":"q"}`))
			eq(t, "text", get(d, "text"), "answer")
			for _, k := range traceKeys {
				if has(d, k) {
					t.Errorf("%s present", k)
				}
			}
		})
		t.Run("test_trace_included_when_requested", func(t *testing.T) {
			d := parsed(t, runTool(t, reflectWith(payload(), nil), multi, "reflect", `{"query":"q","include_trace":true}`))
			for _, k := range traceKeys {
				if !has(d, k) {
					t.Errorf("%s missing", k)
				}
			}
		})
		t.Run("test_based_on_flag_is_independent_of_trace", func(t *testing.T) {
			d := parsed(t, runTool(t, reflectWith(payload(), nil), multi, "reflect", `{"query":"q","include_based_on":true}`))
			if !has(d, "based_on") || has(d, "tool_trace") || has(d, "directives_applied") {
				t.Errorf("result keys %v", d.Keys())
			}
		})
	}
}

func TestPortedMemoryBrowsingTools(t *testing.T) {
	t.Run("test_list_memories_default", func(t *testing.T) {
		e := newFixture()
		r := runTool(t, e, true, "list_memories", `{}`)
		if !strings.Contains(r.Text, `"mem-1"`) {
			t.Errorf("result %q", r.Text)
		}
		c := mustCall(t, e, "list_memory_units")
		eq(t, "limit", c.kw("limit"), 100)
		eq(t, "offset", c.kw("offset"), 0)
	})
	t.Run("test_list_memories_with_filters", func(t *testing.T) {
		e := newFixture()
		runTool(t, e, true, "list_memories", `{"type":"world","q":"test query","limit":50}`)
		c := mustCall(t, e, "list_memory_units")
		eq(t, "fact_type", c.kw("fact_type"), "world")
		eq(t, "search_query", c.kw("search_query"), "test query")
		eq(t, "limit", c.kw("limit"), 50)
	})
	t.Run("test_get_memory", func(t *testing.T) {
		if r := runTool(t, newFixture(), true, "get_memory", `{"memory_id":"mem-1"}`); !strings.Contains(r.Text, `"mem-1"`) {
			t.Errorf("result %q", r.Text)
		}
	})
	t.Run("test_get_memory_not_found", func(t *testing.T) {
		e := newFixture()
		e.results["get_memory_unit"] = nil
		if r := runTool(t, e, true, "get_memory", `{"memory_id":"missing"}`); !strings.Contains(r.Text, "not found") {
			t.Errorf("result %q", r.Text)
		}
	})
	t.Run("test_get_memory_invalid_uuid", func(t *testing.T) {
		e := newFixture()
		e.results["get_memory_unit"] = errors.New("Invalid memory_id: 'nonexistent' is not a valid UUID")
		if r := runTool(t, e, true, "get_memory", `{"memory_id":"nonexistent"}`); !strings.Contains(r.Text, "not a valid UUID") {
			t.Errorf("result %q", r.Text)
		}
	})
	t.Run("test_get_memory_invalid_uuid_single_bank", func(t *testing.T) {
		e := newFixture()
		e.results["get_memory_unit"] = errors.New("Invalid memory_id: 'bad' is not a valid UUID")
		r := runTool(t, e, false, "get_memory", `{"memory_id":"bad"}`)
		if s, _ := get(parsed(t, r), "error").(string); !strings.Contains(s, "not a valid UUID") {
			t.Errorf("result %q", r.Text)
		}
	})
	t.Run("test_update_memory_edits_fields", func(t *testing.T) {
		e := newFixture()
		runTool(t, e, true, "update_memory", `{"memory_id":"mem-1","text":"corrected","fact_type":"experience","entities":["Alice"],"mentioned_at":"2019-05-01"}`)
		c := mustCall(t, e, "update_memory_unit")
		eq(t, "text", c.kw("text"), "corrected")
		eq(t, "mentioned_at", c.kw("mentioned_at"), "2019-05-01")
		eq(t, "new_fact_type", c.kw("new_fact_type"), "experience")
		eq(t, "entities", c.kw("entities"), []any{"Alice"})
		if _, ok := c.kwargs.Get("state"); ok {
			t.Error("state passed")
		}
	})
	t.Run("test_invalidate_memory", func(t *testing.T) {
		e := newFixture()
		runTool(t, e, true, "invalidate_memory", `{"memory_id":"mem-1","reason":"stale"}`)
		c := mustCall(t, e, "update_memory_unit")
		eq(t, "state", c.kw("state"), "invalidated")
		eq(t, "reason", c.kw("reason"), "stale")
	})
	t.Run("test_invalidate_memory_restore", func(t *testing.T) {
		e := newFixture()
		runTool(t, e, true, "invalidate_memory", `{"memory_id":"mem-1","restore":true}`)
		eq(t, "state", mustCall(t, e, "update_memory_unit").kw("state"), "valid")
	})
	t.Run("test_list_memories_single_bank", func(t *testing.T) {
		if r := runTool(t, newFixture(), false, "list_memories", `{}`); r.Structured == nil {
			t.Errorf("not a dict result: %q", r.Text)
		}
	})
}

func TestPortedSyncRetainTool(t *testing.T) {
	for _, tc := range []struct {
		name  string
		multi bool
		ids   [][]string
		args  string
		want  []any
	}{
		{"test_sync_retain_basic", true, [][]string{{"unit-1", "unit-2"}}, `{"content":"test memory"}`, []any{"unit-1", "unit-2"}},
		{"test_sync_retain_single_bank", false, [][]string{{"unit-1"}}, `{"content":"test memory"}`, []any{"unit-1"}},
		{"test_sync_retain_with_tags", true, [][]string{{"unit-1"}}, `{"content":"test","tags":["project:alpha"]}`, []any{"unit-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newFixture()
			e.results["retain_batch_async"] = tc.ids
			d := parsed(t, runTool(t, e, tc.multi, "sync_retain", tc.args))
			eq(t, "status", get(d, "status"), "completed")
			eq(t, "memory_ids", get(d, "memory_ids"), tc.want)
			if strings.Contains(tc.args, "tags") {
				c := mustCall(t, e, "retain_batch_async")
				eq(t, "tags", get(c.kw("contents").([]any)[0].(*pyjson.OrderedMap), "tags"), []any{"project:alpha"})
			}
		})
	}
	t.Run("test_sync_retain_error", func(t *testing.T) {
		e := newFixture()
		e.results["retain_batch_async"] = errors.New("DB error")
		d := parsed(t, runTool(t, e, true, "sync_retain", `{"content":"test"}`))
		eq(t, "status", get(d, "status"), "error")
		if s, _ := get(d, "message").(string); !strings.Contains(s, "DB error") {
			t.Errorf("message %q", s)
		}
	})
}

func TestPortedDocumentTools(t *testing.T) {
	contains := func(t *testing.T, r *server.Result, s string) {
		t.Helper()
		if !strings.Contains(r.Text, s) {
			t.Errorf("result %q lacks %s", r.Text, s)
		}
	}
	t.Run("test_list_documents", func(t *testing.T) { contains(t, runTool(t, newFixture(), true, "list_documents", `{}`), `"doc-1"`) })
	t.Run("test_get_document", func(t *testing.T) {
		contains(t, runTool(t, newFixture(), true, "get_document", `{"document_id":"doc-1"}`), `"doc-1"`)
	})
	t.Run("test_get_document_not_found", func(t *testing.T) {
		e := newFixture()
		e.results["get_document"] = nil
		contains(t, runTool(t, e, true, "get_document", `{"document_id":"missing"}`), "not found")
	})
	t.Run("test_get_document_drops_attachment_filenames", func(t *testing.T) {
		e := newFixture()
		e.results["get_document"] = om("id", "doc-1", "attachment_filenames", []any{"a.pdf"}, "name", "n")
		eq(t, "result", parsed(t, runTool(t, e, true, "get_document", `{"document_id":"doc-1"}`)), om("id", "doc-1", "name", "n"))
	})
	t.Run("test_delete_document", func(t *testing.T) {
		r := runTool(t, newFixture(), true, "delete_document", `{"document_id":"doc-1"}`)
		if r.Text != `{"status": "deleted", "document_id": "doc-1", "deleted_memories": 5}` {
			t.Errorf("result %q", r.Text)
		}
	})
	t.Run("test_list_documents_single_bank", func(t *testing.T) {
		if r := runTool(t, newFixture(), false, "list_documents", `{}`); r.Structured == nil {
			t.Errorf("not a dict result: %q", r.Text)
		}
	})
	for _, tool := range []string{"list_documents", "list_tags"} {
		for _, multi := range []bool{true, false} {
			t.Run("test_list_pages_with_offset/"+tool, func(t *testing.T) {
				e := newFixture()
				runTool(t, e, multi, tool, `{"limit":10,"offset":20}`)
				eq(t, "offset", mustCall(t, e, tool).kw("offset"), 20)
			})
		}
	}
}

func TestPortedOperationTools(t *testing.T) {
	t.Run("test_list_operations", func(t *testing.T) {
		if r := runTool(t, newFixture(), true, "list_operations", `{}`); !strings.Contains(r.Text, `"op-1"`) {
			t.Errorf("result %q", r.Text)
		}
	})
	t.Run("test_list_operations_with_status", func(t *testing.T) {
		e := newFixture()
		runTool(t, e, true, "list_operations", `{"status":"completed","limit":10}`)
		c := mustCall(t, e, "list_operations")
		eq(t, "status", c.kw("status"), "completed")
		eq(t, "limit", c.kw("limit"), 10)
	})
	t.Run("test_get_operation", func(t *testing.T) {
		if r := runTool(t, newFixture(), true, "get_operation", `{"operation_id":"op-1"}`); !strings.Contains(r.Text, `"op-1"`) {
			t.Errorf("result %q", r.Text)
		}
	})
	t.Run("test_cancel_operation", func(t *testing.T) {
		if r := runTool(t, newFixture(), true, "cancel_operation", `{"operation_id":"op-1"}`); !strings.Contains(r.Text, `"cancelled"`) {
			t.Errorf("result %q", r.Text)
		}
	})
	t.Run("test_list_operations_single_bank", func(t *testing.T) {
		if r := runTool(t, newFixture(), false, "list_operations", `{}`); r.Structured == nil {
			t.Errorf("not a dict result: %q", r.Text)
		}
	})
	for _, multi := range []bool{true, false} {
		t.Run("test_list_operations_pages_and_filters_like_http", func(t *testing.T) {
			e := newFixture()
			runTool(t, e, multi, "list_operations", `{"type":"refresh_mental_model","limit":50,"offset":250,"exclude_parents":true}`)
			c := mustCall(t, e, "list_operations")
			eq(t, "task_type", c.kw("task_type"), "refresh_mental_model")
			eq(t, "limit", c.kw("limit"), 50)
			eq(t, "offset", c.kw("offset"), 250)
			eq(t, "exclude_parents", c.kw("exclude_parents"), true)
		})
	}
}

func TestPortedListToolBounds(t *testing.T) {
	engineName := map[string]string{"list_memories": "list_memory_units"}
	name := func(tool string) string {
		if n, ok := engineName[tool]; ok {
			return n
		}
		return tool
	}
	for _, tc := range []struct{ tool, args string }{
		{"list_operations", `{"limit":0}`}, {"list_memories", `{"limit":-1}`}, {"list_documents", `{"offset":-1}`},
		{"list_tags", `{"offset":-1}`}, {"list_banks", `{"offset":-1}`},
	} {
		t.Run("test_out_of_range_is_rejected/"+tc.tool, func(t *testing.T) {
			e := newFixture()
			if err := runErr(e, true, tc.tool, tc.args); err == nil {
				t.Error("accepted")
			}
			if _, ok := e.last(name(tc.tool)); ok {
				t.Error("engine called")
			}
		})
	}
	t.Run("test_limit_at_the_http_max_is_accepted", func(t *testing.T) {
		e := newFixture()
		runTool(t, e, true, "list_operations", `{"limit":100}`)
		eq(t, "limit", mustCall(t, e, "list_operations").kw("limit"), 100)
	})
	for _, tc := range []struct {
		tool string
		cap  int
	}{{"list_operations", 100}, {"list_memories", 1000}, {"list_documents", 1000}, {"list_tags", 1000}, {"list_banks", 1000}} {
		t.Run("test_limit_over_the_cap_is_trimmed/"+tc.tool, func(t *testing.T) {
			e := newFixture()
			runTool(t, e, true, tc.tool, `{"limit":100000}`)
			eq(t, "limit", mustCall(t, e, name(tc.tool)).kw("limit"), tc.cap)
		})
	}
}

func TestPortedRecallReflectTagsMatch(t *testing.T) {
	for _, tool := range []string{"recall", "reflect"} {
		for _, multi := range []bool{true, false} {
			t.Run("test_unknown_mode_is_rejected/"+tool, func(t *testing.T) {
				e := newFixture()
				if err := runErr(e, multi, tool, `{"query":"q","tags":["typescript"],"tags_match":"any-strict"}`); err == nil {
					t.Error("accepted")
				}
				if _, ok := e.last(tool + "_async"); ok {
					t.Error("engine called")
				}
			})
		}
	}
}

func TestPortedTagsAndBankTools(t *testing.T) {
	t.Run("test_list_tags", func(t *testing.T) {
		e := newFixture()
		runTool(t, e, true, "list_tags", `{"q":"project:*","limit":50}`)
		c := mustCall(t, e, "list_tags")
		eq(t, "pattern", c.kw("pattern"), "project:*")
		eq(t, "limit", c.kw("limit"), 50)
	})
	for _, multi := range []bool{true, false} {
		t.Run("test_get_bank", func(t *testing.T) {
			e := newFixture()
			r := runTool(t, e, multi, "get_bank", `{}`)
			if !strings.Contains(r.Text, "test-bank") || (!multi && r.Structured == nil) {
				t.Errorf("result %q", r.Text)
			}
			if _, ok := e.last("ensure_bank_profile"); ok {
				t.Error("the read created the bank")
			}
		})
	}
	t.Run("test_get_bank_missing_does_not_create", func(t *testing.T) {
		e := newFixture()
		e.results["get_bank_profile"] = nil
		eq(t, "error", get(parsed(t, runTool(t, e, true, "get_bank", `{"bank_id":"missing-bank"}`)), "error"), "Bank 'missing-bank' not found")
		if _, ok := e.last("ensure_bank_profile"); ok {
			t.Error("the read created the bank")
		}
	})
	t.Run("test_get_bank_single_bank_missing_does_not_create", func(t *testing.T) {
		e := newFixture()
		e.results["get_bank_profile"] = nil
		eq(t, "error", get(parsed(t, runTool(t, e, false, "get_bank", `{}`)), "error"), "Bank 'test-bank' not found")
	})
	t.Run("test_create_bank_uses_public_profile_api", func(t *testing.T) {
		e := newFixture()
		r := runTool(t, e, true, "create_bank", `{"bank_id":"new-bank"}`)
		if !strings.Contains(r.Text, "test-bank") {
			t.Errorf("result %q", r.Text)
		}
		eq(t, "args", mustCall(t, e, "ensure_bank_profile").args, []any{"new-bank"})
		if _, ok := e.last("update_bank"); ok {
			t.Error("update_bank called")
		}
	})
	t.Run("test_create_bank_with_fields_uses_public_update_api", func(t *testing.T) {
		e := newFixture()
		e.results["update_bank"] = om("id", "new-bank", "name", "New Bank", "mission", "Help the user")
		r := runTool(t, e, true, "create_bank", `{"bank_id":"new-bank","name":"New Bank","mission":"Help the user"}`)
		eq(t, "name", get(parsed(t, r), "name"), "New Bank")
		c := mustCall(t, e, "update_bank")
		eq(t, "args", c.args, []any{"new-bank"})
		eq(t, "name", c.kw("name"), "New Bank")
		eq(t, "mission", c.kw("mission"), "Help the user")
		if _, ok := e.last("ensure_bank_profile"); ok {
			t.Error("ensure_bank_profile called")
		}
	})
	t.Run("test_get_bank_stats", func(t *testing.T) {
		if r := runTool(t, newFixture(), true, "get_bank_stats", `{}`); r.Text != "{\n  \"nodes\": 100,\n  \"links\": 50\n}" {
			t.Errorf("result %q", r.Text)
		}
	})
	t.Run("test_update_bank", func(t *testing.T) {
		e := newFixture()
		runTool(t, e, true, "update_bank", `{"name":"New Name","mission":"New Mission"}`)
		c := mustCall(t, e, "update_bank")
		eq(t, "name", c.kw("name"), "New Name")
		eq(t, "config_updates", c.kw("config_updates"), om("reflect_mission", "New Mission"))
		eq(t, "args", c.args, []any{"test-bank"})
	})
	for _, multi := range []bool{true, false} {
		t.Run("test_delete_bank", func(t *testing.T) {
			e := newFixture()
			r := runTool(t, e, multi, "delete_bank", `{}`)
			eq(t, "status", get(parsed(t, r), "status"), "deleted")
			if multi && r.Text != `{"status": "deleted", "bank_id": "test-bank", "deleted_memories": 10, "deleted_entities": 5}` {
				t.Errorf("result %q", r.Text)
			}
			eq(t, "delete_bank call", mustCall(t, e, "delete_bank").kwargs.Len(), 0)
		})
		t.Run("test_clear_memories", func(t *testing.T) {
			e := newFixture()
			eq(t, "status", get(parsed(t, runTool(t, e, multi, "clear_memories", `{}`)), "status"), "cleared")
			eq(t, "delete_bank_profile", mustCall(t, e, "delete_bank").kw("delete_bank_profile"), false)
		})
	}
	t.Run("test_clear_memories_with_type_filter", func(t *testing.T) {
		e := newFixture()
		runTool(t, e, true, "clear_memories", `{"type":"world"}`)
		eq(t, "fact_type", mustCall(t, e, "delete_bank").kw("fact_type"), "world")
	})
	t.Run("test_list_tags_single_bank", func(t *testing.T) {
		if r := runTool(t, newFixture(), false, "list_tags", `{}`); r.Structured == nil {
			t.Errorf("not a dict result: %q", r.Text)
		}
	})
}

func TestPortedErrorHandling(t *testing.T) {
	for _, tc := range []struct {
		name, tool, method, msg, args string
		multi                         bool
	}{
		{"test_get_operation_engine_error", "get_operation", "get_operation_status", "Operation not found", `{"operation_id":"missing"}`, true},
		{"test_get_operation_engine_error_single_bank", "get_operation", "get_operation_status", "Operation not found", `{"operation_id":"missing"}`, false},
		{"test_cancel_operation_engine_error", "cancel_operation", "cancel_operation", "Cannot cancel completed operation", `{"operation_id":"op-done"}`, true},
		{"test_cancel_operation_engine_error_single_bank", "cancel_operation", "cancel_operation", "Cannot cancel", `{"operation_id":"op-done"}`, false},
		{"test_delete_document_engine_error", "delete_document", "delete_document", "DB error", `{"document_id":"doc-1"}`, true},
		{"test_update_bank_engine_error", "update_bank", "update_bank", "DB error", `{"name":"X"}`, true},
		{"test_update_bank_config_validation_error", "update_bank", "update_bank", "Cannot override static (server-level) fields: ['database_url']", `{"config_updates":{"database_url":"bad"}}`, true},
		{"test_get_bank_stats_engine_error", "get_bank_stats", "get_bank_stats", "DB error", `{}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newFixture()
			e.results[tc.method] = errors.New(tc.msg)
			eq(t, "result", parsed(t, runTool(t, e, tc.multi, tc.tool, tc.args)), om("error", tc.msg))
		})
	}
	t.Run("test_delete_document_single_bank", func(t *testing.T) {
		eq(t, "status", get(parsed(t, runTool(t, newFixture(), false, "delete_document", `{"document_id":"doc-1"}`)), "status"), "deleted")
	})
	t.Run("reflect_validation_error_has_no_text_key", func(t *testing.T) {
		e := newFixture()
		e.results["reflect_async"] = &ValidationError{Msg: "rejected"}
		eq(t, "result", parsed(t, runTool(t, e, true, "reflect", `{"query":"q"}`)), om("error", "rejected"))
	})
	t.Run("retain_knowledge_bank_escapes_the_tool", func(t *testing.T) {
		e := newFixture()
		e.results["refuse_knowledge_bank"] = errors.New("bank 'k' is a knowledge bank")
		if err := runErr(e, true, "retain", `{"content":"x"}`); err == nil || err.Error() != "Error calling tool 'retain': bank 'k' is a knowledge bank" {
			t.Errorf("err %v", err)
		}
	})
}

func TestPortedUpdateBankVariants(t *testing.T) {
	update := func(t *testing.T, multi bool, a string) echoCall {
		e := newFixture()
		runTool(t, e, multi, "update_bank", a)
		return mustCall(t, e, "update_bank")
	}
	t.Run("test_update_bank_single_bank", func(t *testing.T) {
		eq(t, "name", update(t, false, `{"name":"New Name"}`).kw("name"), "New Name")
	})
	t.Run("test_update_bank_config_updates_dict", func(t *testing.T) {
		c := update(t, true, `{"config_updates":{"reflect_mission":"Guide reflect output"}}`)
		eq(t, "args", c.args, []any{"test-bank"})
		eq(t, "name", c.kw("name"), nil)
		eq(t, "config_updates", c.kw("config_updates"), om("reflect_mission", "Guide reflect output"))
	})
	t.Run("test_update_bank_mission_maps_to_reflect_mission", func(t *testing.T) {
		eq(t, "config_updates", update(t, true, `{"mission":"My mission"}`).kw("config_updates"), om("reflect_mission", "My mission"))
	})
	t.Run("test_update_bank_config_reflect_mission_takes_precedence_over_mission", func(t *testing.T) {
		eq(t, "config_updates", update(t, true, `{"mission":"old","config_updates":{"reflect_mission":"new"}}`).kw("config_updates"),
			om("reflect_mission", "new"))
	})
	t.Run("test_update_bank_multiple_config_fields", func(t *testing.T) {
		in := `{"retain_mission":"Extract technical decisions","disposition_skepticism":5,"disposition_literalism":1,` +
			`"disposition_empathy":4,"enable_observations":true,"observations_mission":"Focus on preferences",` +
			`"retain_extraction_mode":"custom","retain_custom_instructions":"Extract only action items",` +
			`"retain_chunk_size":2000,"retain_structured_chunk_size":5000}`
		want, _ := pyjson.LoadsString(in)
		eq(t, "config_updates", update(t, true, `{"config_updates":`+in+`}`).kw("config_updates"), want)
	})
	t.Run("test_update_bank_name_and_config_together", func(t *testing.T) {
		c := update(t, true, `{"name":"My Bank","config_updates":{"reflect_mission":"Reflect guide","retain_mission":"Retain guide"}}`)
		eq(t, "name", c.kw("name"), "My Bank")
		eq(t, "config_updates", c.kw("config_updates"), om("reflect_mission", "Reflect guide", "retain_mission", "Retain guide"))
	})
	t.Run("test_update_bank_no_config_call_when_only_name", func(t *testing.T) {
		eq(t, "config_updates", update(t, true, `{"name":"Just Name"}`).kw("config_updates"), nil)
	})
	t.Run("test_update_bank_config_updates_single_bank", func(t *testing.T) {
		eq(t, "config_updates", update(t, false, `{"config_updates":{"retain_mission":"Extract everything","disposition_empathy":5}}`).kw("config_updates"),
			om("retain_mission", "Extract everything", "disposition_empathy", 5))
	})
	t.Run("test_update_bank_with_bank_id_override", func(t *testing.T) {
		eq(t, "args", update(t, true, `{"config_updates":{"reflect_mission":"Test"},"bank_id":"other-bank"}`).args, []any{"other-bank"})
	})
	t.Run("test_update_bank_any_configurable_field", func(t *testing.T) {
		eq(t, "config_updates", update(t, true, `{"config_updates":{"recall_budget_fixed_low":100,"consolidation_llm_batch_size":8,"entity_labels":["PERSON","ORG"]}}`).kw("config_updates"),
			om("recall_budget_fixed_low", 100, "consolidation_llm_batch_size", 8, "entity_labels", []any{"PERSON", "ORG"}))
	})
}

func TestPortedEmptyListReturns(t *testing.T) {
	for _, tc := range []struct{ name, tool, method string }{
		{"test_list_memories_empty", "list_memories", "list_memory_units"},
		{"test_list_documents_empty", "list_documents", "list_documents"},
		{"test_list_operations_empty", "list_operations", "list_operations"},
		{"test_list_tags_empty", "list_tags", "list_tags"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newFixture()
			e.results[tc.method] = om("items", []any{}, "total", 0)
			if r := runTool(t, e, true, tc.tool, `{}`); !strings.Contains(r.Text, `"items": []`) {
				t.Errorf("result %q", r.Text)
			}
		})
	}
}

// TestRecallValidationModels covers recall's model_validate of min_scores, temporal_window and
// rerank: accepted values reach the engine, refusals are tool-level errors with results: [].
func TestRecallValidationModels(t *testing.T) {
	e := newFixture()
	runTool(t, e, true, "recall", `{"query":"q","min_scores":{"reranker":"0.5","final":1},"temporal_window":{"start":"2024-01-01","end":"2024-02-01T00:00:00+02:00"}}`)
	c := mustCall(t, e, "recall_async")
	eq(t, "min_scores", c.kw("min_scores"), om("<MinScores>", om("semantic", nil, "keyword", nil, "reranker", 0.5, "final", 1.0)))
	w := c.kw("temporal_window").([]any)
	if s := w[0].(interface{ String() string }).String(); !strings.HasPrefix(s, "2024-01-01 00:00:00 +0000") {
		t.Errorf("naive start not made UTC: %s", s)
	}
	for _, a := range []string{
		`{"query":"q","min_scores":{"reranker":"x"}}`,
		`{"query":"q","temporal_window":{"start":"2024-02-01","end":"2024-01-01"}}`,
		`{"query":"q","rerank":{"prune":"maybe"}}`,
		`{"query":"q","tag_groups":[{"bogus":1}]}`,
		`{"query":"q","query_timestamp":"bad"}`,
	} {
		e := newFixture()
		d := parsed(t, runTool(t, e, true, "recall", a))
		if _, ok := d.Get("error"); !ok || dumps(get(d, "results")) != "[]" {
			t.Errorf("%s: result %s", a, dumps(d))
		}
		if _, ok := e.last("recall_async"); ok {
			t.Errorf("%s: engine called", a)
		}
	}
}
