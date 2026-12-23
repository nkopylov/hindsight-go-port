package tools

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/server"
	"github.com/nkopylov/hindsight-go-port/internal/pages/markdown"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Ports of the tests in tests/test_mcp_tools.py for mental models, directives and pages, with the
// module fixtures (_FULL_MENTAL_MODELS, _apply_detail, the page nodes) as engine answers.

var mmMetadataFields = []string{"id", "bank_id", "name", "tags", "last_refreshed_at", "last_memory_seen_at", "created_at"}

func fullMentalModels() []*pyjson.OrderedMap {
	return []*pyjson.OrderedMap{
		om("id", "mm-1", "bank_id", "test-bank", "name", "Coding Prefs", "source_query", "coding preferences?",
			"content", "Prefers Python", "tags", []any{"coding"}, "max_tokens", 2048, "trigger", om("interval", "daily"),
			"last_refreshed_at", "2026-01-01T00:00:00", "last_memory_seen_at", "2026-01-01T00:00:00",
			"created_at", "2026-01-01T00:00:00",
			"reflect_response", om("text", "Prefers Python", "based_on", om("world_facts", []any{om("id", "f1", "text", "Python is popular")}))),
		om("id", "mm-2", "bank_id", "test-bank", "name", "Goals", "source_query", "current goals?", "content", "Ship v2",
			"tags", []any{}, "max_tokens", 2048, "trigger", nil, "last_refreshed_at", "2026-01-01T00:00:00",
			"last_memory_seen_at", "2026-01-01T00:00:00", "created_at", "2026-01-01T00:00:00",
			"reflect_response", om("text", "Ship v2", "based_on", om())),
	}
}

func applyDetail(m *pyjson.OrderedMap, detail string) *pyjson.OrderedMap {
	switch detail {
	case "metadata":
		out := pyjson.NewOrderedMap()
		for k, v := range m.All() {
			if slices.Contains(mmMetadataFields, k) {
				out.Set(k, v)
			}
		}
		return out
	case "content":
		return without(m, "reflect_response")
	}
	return m
}

func knowledgeFolder() *pyjson.OrderedMap {
	return om("id", "kf-1", "kind", "folder", "name", "Runbooks", "parent_id", nil, "mental_model_id", nil,
		"managed", false, "updated_at", "2026-01-01T00:00:00+00:00")
}

func pageNode() *pyjson.OrderedMap {
	return om("id", "kp-1", "kind", "page", "name", "Deploys", "parent_id", "kf-1", "mental_model_id", "mm-page",
		"managed", false, "tags", []any{"ops"}, "source_query", "How is the service deployed?",
		"last_refreshed_at", "2026-01-02T00:00:00+00:00", "trigger", om("refresh_after_consolidation", true))
}

func pageNodes() []*pyjson.OrderedMap {
	p := pageNode()
	p.Set("is_stale", false)
	return []*pyjson.OrderedMap{knowledgeFolder(), p}
}

func knowledgePage() *pyjson.OrderedMap {
	p := pageNode()
	p.Set("tags", []any{"type:runbook", "ops"})
	p.Set("content", "Run `make deploy`.")
	return p
}

func mmFixture() *echoEngine {
	r := fixtureResults()
	r["list_mental_models"] = func(c echoCall) (any, error) {
		var items []any
		for _, m := range fullMentalModels() {
			items = append(items, applyDetail(m, c.kw("detail").(string)))
		}
		return &ItemPage{Items: items, Total: len(items)}, nil
	}
	r["get_mental_model"] = func(c echoCall) (any, error) {
		return applyDetail(fullMentalModels()[0], c.kw("detail").(string)), nil
	}
	r["create_mental_model"] = om("id", "mm-new")
	r["submit_async_refresh_mental_model"] = om("operation_id", "op-123")
	r["update_mental_model"] = om("id", "mm-1", "name", "Updated Name", "source_query", "new query?", "content", "Updated")
	r["delete_mental_model"] = true
	r["clear_mental_model"] = om("id", "mm-1")
	r["list_directives"] = &ItemPage{Items: []any{om("id", "dir-1", "name", "Be concise", "content", "Keep responses short")}, Total: 1}
	r["create_directive"] = om("id", "dir-new", "name", "Test", "content", "Test content")
	r["delete_directive"] = true
	r["list_page_nodes"] = pageNodes()
	r["get_page"] = knowledgePage()
	r["search_pages"] = []any{om("id", "kp-1", "name", "Deploys", "mental_model_id", "mm-page",
		"snippet", "How the service is deployed", "scores", om("final", 0.9, "semantic", nil, "keyword", nil), "updated_at", "2026-01-02T00:00:00+00:00")}
	r["create_page_folder"] = knowledgeFolder()
	r["create_page"] = pageNode()
	r["update_page_node"] = pageNode()
	r["delete_page_node"] = true
	return &echoEngine{results: r}
}

// callAt calls tool with the given session bank ("" = none configured).
func callAt(t *testing.T, e *echoEngine, multi bool, bank, tool, arguments string) *server.Result {
	t.Helper()
	ep := server.Single
	if multi {
		ep = server.Multi
	}
	r, err := quiet(e).Call(context.Background(), &server.Call{Endpoint: ep, Bank: bank, Tool: tool,
		CalledAs: tool, Arguments: json.RawMessage(arguments), RC: &engine.RequestContext{}})
	if err != nil {
		t.Fatalf("%s(%s): %v", tool, arguments, err)
	}
	return r
}

func notCalled(t *testing.T, e *echoEngine, name string) {
	t.Helper()
	if _, ok := e.last(name); ok {
		t.Errorf("engine %s was called", name)
	}
}

func contains(t *testing.T, r *server.Result, sub string) {
	t.Helper()
	if !strings.Contains(r.Text, sub) {
		t.Errorf("result %q does not contain %q", r.Text, sub)
	}
}

func hasKey(m *pyjson.OrderedMap, k string) bool {
	_, ok := m.Get(k)
	return ok
}

func TestPortedMentalModelTools(t *testing.T) {
	boom := errors.New("DB connection lost")
	both := func(name string, f func(t *testing.T, multi bool)) {
		t.Run(name+"/multi", func(t *testing.T) { f(t, true) })
		t.Run(name+"/single", func(t *testing.T) { f(t, false) })
	}

	// TestMentalModelToolRegistration
	t.Run("test_tools_registered", func(t *testing.T) {
		for _, n := range []string{"list_mental_models", "get_mental_model", "create_mental_model", "update_mental_model",
			"delete_mental_model", "refresh_mental_model", "clear_mental_model", "list_directives", "create_directive",
			"delete_directive", "get_page_tree", "search_pages", "get_page", "create_page_folder", "create_page",
			"update_page_node", "delete_page_node", "search_mental_models"} {
			if !Ported(n) {
				t.Errorf("%s not ported", n)
			}
		}
		all := catalog.Tools(catalog.Multi, catalog.Options{})
		// The session tools' bodies belong to the sessions lane.
		sessions := map[string]bool{"list_sessions": true, "search_sessions": true, "get_session": true}
		for _, tool := range all {
			if !Ported(tool.Name) && !sessions[tool.Name] {
				t.Errorf("%s not ported", tool.Name)
			}
		}
		if len(all) != 54 {
			t.Errorf("multi catalogue has %d tools", len(all))
		}
	})

	// TestListMentalModels
	t.Run("test_list_multi_bank", func(t *testing.T) {
		e := mmFixture()
		r := runTool(t, e, true, "list_mental_models", `{}`)
		contains(t, r, `"mm-1"`)
		contains(t, r, `"mm-2"`)
		eq(t, "bank_id", mustCall(t, e, "list_mental_models").kw("bank_id"), "test-bank")
	})
	t.Run("test_list_with_bank_id_override", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "list_mental_models", `{"bank_id":"other-bank"}`)
		eq(t, "bank_id", mustCall(t, e, "list_mental_models").kw("bank_id"), "other-bank")
	})
	t.Run("test_list_with_tags", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "list_mental_models", `{"tags":["work"]}`)
		eq(t, "tags", mustCall(t, e, "list_mental_models").kw("tags"), []any{"work"})
	})
	t.Run("test_list_single_bank", func(t *testing.T) {
		e := mmFixture()
		r := callAt(t, e, false, "fixed-bank", "list_mental_models", `{}`)
		if r.Structured == nil || len(get(parsed(t, r), "items").([]any)) != 2 {
			t.Errorf("result %s", r.Text)
		}
		eq(t, "bank_id", mustCall(t, e, "list_mental_models").kw("bank_id"), "fixed-bank")
	})
	t.Run("test_list_no_bank_returns_error", func(t *testing.T) {
		r := callAt(t, mmFixture(), true, "", "list_mental_models", `{}`)
		eq(t, "result", parsed(t, r), om("error", "No bank_id configured", "items", []any{}))
	})
	both("test_list_engine_error", func(t *testing.T, multi bool) {
		e := mmFixture()
		e.results["list_mental_models"] = boom
		r := runTool(t, e, multi, "list_mental_models", `{}`)
		eq(t, "result", parsed(t, r), om("error", "DB connection lost", "items", []any{}))
	})

	// TestGetMentalModel
	t.Run("test_get_multi_bank", func(t *testing.T) {
		e := mmFixture()
		contains(t, runTool(t, e, true, "get_mental_model", `{"mental_model_id":"mm-1"}`), `"mm-1"`)
		eq(t, "id", mustCall(t, e, "get_mental_model").kw("mental_model_id"), "mm-1")
	})
	t.Run("test_get_with_bank_id_override", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "get_mental_model", `{"mental_model_id":"mm-1","bank_id":"other-bank"}`)
		eq(t, "bank_id", mustCall(t, e, "get_mental_model").kw("bank_id"), "other-bank")
	})
	both("test_get_not_found / test_not_found_error_includes_bank_id", func(t *testing.T, multi bool) {
		e := mmFixture()
		e.results["get_mental_model"] = nil
		r := callAt(t, e, multi, "fixed-bank", "get_mental_model", `{"mental_model_id":"missing"}`)
		eq(t, "result", parsed(t, r), om("error", "Mental model 'missing' not found in bank 'fixed-bank'"))
	})
	t.Run("test_get_single_bank", func(t *testing.T) {
		eq(t, "id", get(parsed(t, runTool(t, mmFixture(), false, "get_mental_model", `{"mental_model_id":"mm-1"}`)), "id"), "mm-1")
	})
	t.Run("test_get_no_bank_returns_error", func(t *testing.T) {
		contains(t, callAt(t, mmFixture(), true, "", "get_mental_model", `{"mental_model_id":"mm-1"}`), `"error"`)
	})
	t.Run("test_get_engine_error", func(t *testing.T) {
		e := mmFixture()
		e.results["get_mental_model"] = errors.New("DB error")
		eq(t, "result", parsed(t, runTool(t, e, true, "get_mental_model", `{"mental_model_id":"mm-1"}`)), om("error", "DB error"))
	})

	// TestListMentalModelsMetadataOnly
	t.Run("test_list_has_no_detail_param", func(t *testing.T) {
		if _, ok := reflect.TypeFor[catalog.ListMentalModelsArgs]().FieldByName("Detail"); ok {
			t.Error("list_mental_models takes detail")
		}
	})
	both("test_list_returns_metadata_only", func(t *testing.T, multi bool) {
		e := mmFixture()
		first := get(parsed(t, runTool(t, e, multi, "list_mental_models", `{}`)), "items").([]any)[0].(*pyjson.OrderedMap)
		eq(t, "id", get(first, "id"), "mm-1")
		eq(t, "name", get(first, "name"), "Coding Prefs")
		for _, k := range []string{"content", "source_query", "reflect_response", "trigger"} {
			if hasKey(first, k) {
				t.Errorf("listed item has %s", k)
			}
		}
		c := mustCall(t, e, "list_mental_models")
		eq(t, "detail/with_staleness", []any{c.kw("detail"), c.kw("with_staleness")}, []any{"metadata", true})
	})

	// TestGetMentalModelDetail
	for _, tc := range []struct {
		detail      string
		has, hasNot []string
	}{
		{"full", []string{"reflect_response", "content"}, nil},
		{"content", []string{"content", "source_query"}, []string{"reflect_response"}},
		{"metadata", []string{"id", "name", "tags"}, []string{"content", "reflect_response", "trigger"}},
	} {
		both("test_get_detail_"+tc.detail, func(t *testing.T, multi bool) {
			m := parsed(t, runTool(t, mmFixture(), multi, "get_mental_model", `{"mental_model_id":"mm-1","detail":"`+tc.detail+`"}`))
			for _, k := range tc.has {
				if !hasKey(m, k) {
					t.Errorf("no %s", k)
				}
			}
			for _, k := range tc.hasNot {
				if hasKey(m, k) {
					t.Errorf("has %s", k)
				}
			}
		})
	}

	// TestCreateMentalModel
	t.Run("test_create_accepts_core_trigger_policy", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "create_mental_model", `{"name":"Daily observations","source_query":"What changed recently?",
			"trigger":{"mode":"delta","refresh_cron":"0 3 * * *","fact_types":["observation"],"tags_match":"any"}}`)
		eq(t, "trigger", mustCall(t, e, "create_mental_model").kw("trigger"),
			om("mode", "delta", "refresh_cron", "0 3 * * *", "fact_types", []any{"observation"}, "tags_match", "any"))
	})
	t.Run("test_create_multi_bank", func(t *testing.T) {
		e := mmFixture()
		r := runTool(t, e, true, "create_mental_model", `{"name":"Test Model","source_query":"What are the user's preferences?"}`)
		if want := `{"mental_model_id": "mm-new", "operation_id": "op-123", "status": "created", "message": "Mental model 'Test Model' created. Content is being generated asynchronously."}`; r.Text != want {
			t.Errorf("text %q", r.Text)
		}
		c := mustCall(t, e, "create_mental_model")
		eq(t, "kwargs", []any{c.kw("name"), c.kw("source_query"), c.kw("content")}, []any{"Test Model", "What are the user's preferences?", ""})
		eq(t, "refresh id", mustCall(t, e, "submit_async_refresh_mental_model").kw("mental_model_id"), "mm-new")
	})
	t.Run("test_create_with_custom_id", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "create_mental_model", `{"name":"Test","source_query":"query","mental_model_id":"custom-id"}`)
		eq(t, "id", mustCall(t, e, "create_mental_model").kw("mental_model_id"), "custom-id")
	})
	t.Run("test_create_with_tags_and_max_tokens", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "create_mental_model", `{"name":"Test","source_query":"query","tags":["work","coding"],"max_tokens":4096}`)
		c := mustCall(t, e, "create_mental_model")
		eq(t, "tags/max_tokens", []any{c.kw("tags"), c.kw("max_tokens")}, []any{[]any{"work", "coding"}, 4096})
	})
	t.Run("test_create_with_bank_id_override", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "create_mental_model", `{"name":"Test","source_query":"query","bank_id":"other-bank"}`)
		eq(t, "banks", []any{mustCall(t, e, "create_mental_model").kw("bank_id"),
			mustCall(t, e, "submit_async_refresh_mental_model").kw("bank_id")}, []any{"other-bank", "other-bank"})
	})
	for _, tc := range []struct{ name, multiArgs, want string }{
		{"test_create_with_tags_match_persisted_in_trigger", `"tags":["projects","mental-model"],"tags_match":"any"`, `{"tags_match": "any"}`},
		{"test_create_tags_match_single_bank", `"tags":["a","b"],"tags_match":"all"`, `{"tags_match": "all"}`},
		{"test_create_without_tags_match_omits_key / test_create_default_trigger_false", ``, `{"refresh_after_consolidation": false}`},
		{"test_create_with_trigger", `"trigger_refresh_after_consolidation":true`, `{"refresh_after_consolidation": true}`},
	} {
		both(tc.name, func(t *testing.T, multi bool) {
			e := mmFixture()
			a := `{"name":"Test","source_query":"query"`
			if tc.multiArgs != "" {
				a += "," + tc.multiArgs
			}
			runTool(t, e, multi, "create_mental_model", a+"}")
			if got := dumps(mustCall(t, e, "create_mental_model").kw("trigger")); got != tc.want {
				t.Errorf("trigger %s, want %s", got, tc.want)
			}
		})
	}
	t.Run("test_create_invalid_tags_match_returns_error", func(t *testing.T) {
		e := mmFixture()
		r := runTool(t, e, true, "create_mental_model", `{"name":"Test","source_query":"query","tags_match":"most"}`)
		eq(t, "result", parsed(t, r), om("error", "tags_match must be one of any, all, any_strict, all_strict, exact, got 'most'"))
		notCalled(t, e, "create_mental_model")
	})
	both("test_create_single_bank", func(t *testing.T, multi bool) {
		m := parsed(t, runTool(t, mmFixture(), multi, "create_mental_model", `{"name":"Test","source_query":"query"}`))
		eq(t, "ids", []any{get(m, "mental_model_id"), get(m, "operation_id")}, []any{"mm-new", "op-123"})
	})
	t.Run("test_create_no_bank_returns_error", func(t *testing.T) {
		contains(t, callAt(t, mmFixture(), true, "", "create_mental_model", `{"name":"Test","source_query":"query"}`), `"error"`)
	})
	both("test_create_value_error", func(t *testing.T, multi bool) {
		e := mmFixture()
		e.results["create_mental_model"] = errors.New("ID must be alphanumeric lowercase")
		r := runTool(t, e, multi, "create_mental_model", `{"name":"Test","source_query":"query","mental_model_id":"INVALID!!"}`)
		eq(t, "result", parsed(t, r), om("error", "ID must be alphanumeric lowercase"))
	})
	t.Run("test_create_engine_error", func(t *testing.T) {
		e := mmFixture()
		e.results["create_mental_model"] = errors.New("DB error")
		eq(t, "result", parsed(t, runTool(t, e, true, "create_mental_model", `{"name":"Test","source_query":"query"}`)), om("error", "DB error"))
	})
	t.Run("engine dict without id is a KeyError", func(t *testing.T) {
		e := mmFixture()
		e.results["create_mental_model"] = om("name", "x")
		eq(t, "result", parsed(t, runTool(t, e, true, "create_mental_model", `{"name":"Test","source_query":"query"}`)), om("error", "'id'"))
		notCalled(t, e, "submit_async_refresh_mental_model")
	})

	// TestUpdateMentalModel
	for _, tc := range []struct{ name, trigger, want string }{
		{"test_update_forwards_trigger_patch", `{"mode":"delta","fact_types":["observation"]}`, `{"mode": "delta", "fact_types": ["observation"]}`},
		{"test_update_forwards_advanced_trigger_fields",
			`{"exclude_mental_models":true,"exclude_mental_model_ids":["mm-2"],"recall_max_tokens":8000,"recall_chunks_max_tokens":4000,"include_chunks":true,"tag_groups":[{"tags":["ops","infra"],"match":"any"}]}`,
			`{"exclude_mental_models": true, "exclude_mental_model_ids": ["mm-2"], "tag_groups": [{"tags": ["ops", "infra"], "match": "any"}], "include_chunks": true, "recall_max_tokens": 8000, "recall_chunks_max_tokens": 4000}`},
		{"test_update_sends_only_the_fields_the_caller_set", `{"mode":"delta"}`, `{"mode": "delta"}`},
		{"test_update_explicit_null_clears_a_setting", `{"refresh_cron":null}`, `{"refresh_cron": null}`},
		{"test_tag_groups_reach_the_engine_in_canonical_form", `{"tag_groups":[{"filters":[{"tags":["a"]},{"not":{"tags":["b"]}}]}]}`,
			`{"tag_groups": [{"and": [{"tags": ["a"]}, {"not": {"tags": ["b"]}}]}]}`},
		{"test_blank_cron_reads_as_no_schedule", `{"refresh_cron":"   "}`, `{"refresh_cron": null}`},
		{"test_every_field_is_optional_and_unset_by_default", `{}`, `NONE`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := mmFixture()
			runTool(t, e, true, "update_mental_model", `{"mental_model_id":"mm-1","trigger":`+tc.trigger+`}`)
			c := mustCall(t, e, "update_mental_model")
			got := "NONE"
			if hasKey(c.kwargs, "trigger") {
				got = dumps(c.kw("trigger"))
			}
			if got != tc.want {
				t.Errorf("trigger %s, want %s", got, tc.want)
			}
		})
	}
	t.Run("test_update_multi_bank", func(t *testing.T) {
		e := mmFixture()
		contains(t, runTool(t, e, true, "update_mental_model", `{"mental_model_id":"mm-1","name":"Updated Name"}`), `"Updated Name"`)
		c := mustCall(t, e, "update_mental_model")
		eq(t, "name/source_query", []any{c.kw("name"), c.kw("source_query")}, []any{"Updated Name", nil})
	})
	t.Run("test_update_multiple_fields", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "update_mental_model", `{"mental_model_id":"mm-1","name":"New Name","source_query":"new query?","tags":["updated"],"max_tokens":4096}`)
		c := mustCall(t, e, "update_mental_model")
		eq(t, "kwargs", []any{c.kw("name"), c.kw("source_query"), c.kw("tags"), c.kw("max_tokens")},
			[]any{"New Name", "new query?", []any{"updated"}, 4096})
	})
	t.Run("test_update_with_bank_id_override", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "update_mental_model", `{"mental_model_id":"mm-1","name":"X","bank_id":"other-bank"}`)
		eq(t, "bank_id", mustCall(t, e, "update_mental_model").kw("bank_id"), "other-bank")
	})
	both("test_update_not_found", func(t *testing.T, multi bool) {
		e := mmFixture()
		e.results["update_mental_model"] = nil
		r := runTool(t, e, multi, "update_mental_model", `{"mental_model_id":"missing","name":"X"}`)
		eq(t, "result", parsed(t, r), om("error", "Mental model 'missing' not found in bank 'test-bank'"))
	})
	t.Run("test_update_single_bank", func(t *testing.T) {
		e := mmFixture()
		callAt(t, e, false, "fixed-bank", "update_mental_model", `{"mental_model_id":"mm-1","name":"Updated"}`)
		eq(t, "bank_id", mustCall(t, e, "update_mental_model").kw("bank_id"), "fixed-bank")
	})
	t.Run("test_update_no_bank_returns_error", func(t *testing.T) {
		contains(t, callAt(t, mmFixture(), true, "", "update_mental_model", `{"mental_model_id":"mm-1","name":"X"}`), `"error"`)
	})
	t.Run("test_update_engine_error", func(t *testing.T) {
		e := mmFixture()
		e.results["update_mental_model"] = errors.New("DB error")
		eq(t, "result", parsed(t, runTool(t, e, true, "update_mental_model", `{"mental_model_id":"mm-1","name":"X"}`)), om("error", "DB error"))
	})
	t.Run("test_update_with_trigger", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "update_mental_model", `{"mental_model_id":"mm-1","trigger_refresh_after_consolidation":true}`)
		eq(t, "trigger", mustCall(t, e, "update_mental_model").kw("trigger"), om("refresh_after_consolidation", true))
	})
	t.Run("test_update_without_trigger_no_trigger_in_kwargs", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "update_mental_model", `{"mental_model_id":"mm-1","name":"New Name"}`)
		if hasKey(mustCall(t, e, "update_mental_model").kwargs, "trigger") {
			t.Error("trigger sent")
		}
	})

	// TestDeleteMentalModel
	t.Run("test_delete_multi_bank", func(t *testing.T) {
		e := mmFixture()
		r := runTool(t, e, true, "delete_mental_model", `{"mental_model_id":"mm-1"}`)
		if r.Text != `{"status": "deleted", "mental_model_id": "mm-1"}` {
			t.Errorf("text %q", r.Text)
		}
		eq(t, "id", mustCall(t, e, "delete_mental_model").kw("mental_model_id"), "mm-1")
	})
	t.Run("test_delete_with_bank_id_override", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "delete_mental_model", `{"mental_model_id":"mm-1","bank_id":"other-bank"}`)
		eq(t, "bank_id", mustCall(t, e, "delete_mental_model").kw("bank_id"), "other-bank")
	})
	both("test_delete_not_found", func(t *testing.T, multi bool) {
		e := mmFixture()
		e.results["delete_mental_model"] = false
		eq(t, "result", parsed(t, runTool(t, e, multi, "delete_mental_model", `{"mental_model_id":"missing"}`)),
			om("error", "Mental model 'missing' not found in bank 'test-bank'"))
	})
	t.Run("test_delete_single_bank", func(t *testing.T) {
		eq(t, "status", get(parsed(t, runTool(t, mmFixture(), false, "delete_mental_model", `{"mental_model_id":"mm-1"}`)), "status"), "deleted")
	})
	t.Run("test_delete_no_bank_returns_error", func(t *testing.T) {
		contains(t, callAt(t, mmFixture(), true, "", "delete_mental_model", `{"mental_model_id":"mm-1"}`), `"error"`)
	})
	t.Run("test_delete_engine_error", func(t *testing.T) {
		e := mmFixture()
		e.results["delete_mental_model"] = errors.New("DB error")
		contains(t, runTool(t, e, true, "delete_mental_model", `{"mental_model_id":"mm-1"}`), `"error"`)
	})

	// TestRefreshMentalModel
	t.Run("test_refresh_multi_bank", func(t *testing.T) {
		r := runTool(t, mmFixture(), true, "refresh_mental_model", `{"mental_model_id":"mm-1"}`)
		if r.Text != `{"operation_id": "op-123", "status": "queued", "message": "Refresh queued for mental model 'mm-1'."}` {
			t.Errorf("text %q", r.Text)
		}
	})
	t.Run("test_refresh_with_bank_id_override", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "refresh_mental_model", `{"mental_model_id":"mm-1","bank_id":"other-bank"}`)
		eq(t, "bank_id", mustCall(t, e, "submit_async_refresh_mental_model").kw("bank_id"), "other-bank")
	})
	both("test_refresh_not_found", func(t *testing.T, multi bool) {
		e := mmFixture()
		e.results["submit_async_refresh_mental_model"] = errors.New("Mental model 'missing' not found")
		eq(t, "result", parsed(t, runTool(t, e, multi, "refresh_mental_model", `{"mental_model_id":"missing"}`)),
			om("error", "Mental model 'missing' not found"))
	})
	t.Run("test_refresh_single_bank", func(t *testing.T) {
		eq(t, "op", get(parsed(t, runTool(t, mmFixture(), false, "refresh_mental_model", `{"mental_model_id":"mm-1"}`)), "operation_id"), "op-123")
	})
	t.Run("test_refresh_no_bank_returns_error", func(t *testing.T) {
		contains(t, callAt(t, mmFixture(), true, "", "refresh_mental_model", `{"mental_model_id":"mm-1"}`), `"error"`)
	})

	// clear_mental_model (02 §3 row 13)
	both("clear_mental_model", func(t *testing.T, multi bool) {
		e := mmFixture()
		r := runTool(t, e, multi, "clear_mental_model", `{"mental_model_id":"mm-1"}`)
		eq(t, "result", parsed(t, r), om("mental_model_id", "mm-1", "status", "cleared",
			"message", "Mental model 'mm-1' content cleared. Call refresh_mental_model to rebuild."))
		e.results["clear_mental_model"] = nil
		eq(t, "missing", parsed(t, runTool(t, e, multi, "clear_mental_model", `{"mental_model_id":"x"}`)), om("error", "Mental model 'x' not found"))
	})

	// TestMentalModelInputValidation
	for _, tc := range []struct{ name, tool, args, want, engine string }{
		{"test_create_empty_name_returns_error", "create_mental_model", `{"name":"","source_query":"query"}`, "name cannot be empty", "create_mental_model"},
		{"test_create_empty_source_query_returns_error", "create_mental_model", `{"name":"Test","source_query":""}`, "source_query cannot be empty", "create_mental_model"},
		{"test_update_invalid_tags_match_returns_error", "update_mental_model", `{"mental_model_id":"mm-1","tags_match":"most"}`,
			"tags_match must be one of any, all, any_strict, all_strict, exact, got 'most'", "update_mental_model"},
		{"test_legacy_refresh_flag_cannot_bypass_trigger_exclusivity", "create_mental_model",
			`{"name":"Daily observations","source_query":"What changed?","trigger":{"refresh_cron":"0 3 * * *"},"trigger_refresh_after_consolidation":true}`,
			exclusiveRefresh, "create_mental_model"},
		{"test_create_max_tokens_too_low", "create_mental_model", `{"name":"Test","source_query":"query","max_tokens":0}`,
			"max_tokens must be between 256 and 8192, got 0", "create_mental_model"},
		{"test_create_max_tokens_too_high", "create_mental_model", `{"name":"Test","source_query":"query","max_tokens":10000}`,
			"max_tokens must be between 256 and 8192, got 10000", "create_mental_model"},
		{"test_update_empty_name_returns_error", "update_mental_model", `{"mental_model_id":"mm-1","name":"  "}`, "name cannot be empty", "update_mental_model"},
		{"test_legacy_shorthand_contradicting_trigger_is_rejected", "update_mental_model",
			`{"mental_model_id":"mm-1","trigger":{"tags_match":"any"},"tags_match":"all"}`,
			"trigger.tags_match='any' conflicts with tags_match='all'; set it in one place", "update_mental_model"},
		{"shorthand contradicting an explicit null", "update_mental_model",
			`{"mental_model_id":"mm-1","trigger":{"refresh_after_consolidation":null},"trigger_refresh_after_consolidation":false}`,
			"trigger.refresh_after_consolidation=None conflicts with trigger_refresh_after_consolidation=False; set it in one place", "update_mental_model"},
	} {
		both(tc.name, func(t *testing.T, multi bool) {
			e := mmFixture()
			eq(t, "result", parsed(t, runTool(t, e, multi, tc.tool, tc.args)), om("error", tc.want))
			notCalled(t, e, tc.engine)
		})
	}

	// TestMentalModelTriggerInput
	t.Run("test_trigger_input_covers_every_http_trigger_field", func(t *testing.T) {
		names := func(typ reflect.Type) []string {
			var out []string
			for i := range typ.NumField() {
				if n := typ.Field(i).Tag.Get("json"); n != "-" {
					out = append(out, n)
				}
			}
			slices.Sort(out)
			return out
		}
		eq(t, "fields", strList(names(reflect.TypeFor[catalog.TriggerInput]())), strList(names(reflect.TypeFor[apiresp.MentalModelTrigger]())))
	})
	for _, tc := range []struct{ name, trigger string }{
		{"test_rejects_unknown_field", `{"refresh_evry_hour":true}`},
		{"test_rejects_malformed_tag_groups", `{"tag_groups":[{"and":"not-a-list"}]}`},
		{"test_rejects_invalid_cron", `{"refresh_cron":"every tuesday"}`},
		{"test_rejects_empty_fact_types", `{"fact_types":[]}`},
		{"test_rejects_both_refresh_triggers", `{"refresh_after_consolidation":true,"refresh_cron":"0 3 * * *"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := mmFixture()
			if err := runErr(e, true, "update_mental_model", `{"mental_model_id":"mm-1","trigger":`+tc.trigger+`}`); err == nil {
				t.Error("trigger accepted")
			}
			notCalled(t, e, "update_mental_model")
		})
	}
	t.Run("test_legacy_shorthand_agreeing_with_trigger_is_accepted", func(t *testing.T) {
		yes := true
		any := "any"
		p, err := TriggerPatch(&catalog.TriggerInput{TagsMatch: &any, Set: []string{"tags_match"}}, &any, &yes)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, "patch", p, om("tags_match", "any", "refresh_after_consolidation", true))
	})
	t.Run("test_no_trigger_and_no_shorthand_is_no_patch", func(t *testing.T) {
		if p, err := TriggerPatch(nil, nil, nil); p != nil || err != nil {
			t.Errorf("patch %v, %v", p, err)
		}
	})
}

func TestPortedDirectiveTools(t *testing.T) {
	t.Run("test_list_directives_multi_bank", func(t *testing.T) {
		e := mmFixture()
		contains(t, runTool(t, e, true, "list_directives", `{}`), `"dir-1"`)
		c := mustCall(t, e, "list_directives")
		eq(t, "call", []any{c.args, c.kwargs}, []any{[]any{"test-bank"}, om("tags", nil, "active_only", true, "limit", 100, "offset", 0)})
	})
	t.Run("test_list_directives_single_bank", func(t *testing.T) {
		r := runTool(t, mmFixture(), false, "list_directives", `{}`)
		if r.Structured == nil || len(get(parsed(t, r), "items").([]any)) != 1 {
			t.Errorf("result %s", r.Text)
		}
	})
	t.Run("test_create_directive", func(t *testing.T) {
		e := mmFixture()
		contains(t, runTool(t, e, true, "create_directive", `{"name":"Test","content":"Be concise","priority":5}`), `"dir-new"`)
		c := mustCall(t, e, "create_directive")
		eq(t, "call", []any{c.args, c.kwargs}, []any{[]any{"test-bank"},
			om("name", "Test", "content", "Be concise", "priority", 5, "is_active", true, "tags", nil)})
	})
	t.Run("test_delete_directive", func(t *testing.T) {
		e := mmFixture()
		if r := runTool(t, e, true, "delete_directive", `{"directive_id":"dir-1"}`); r.Text != `{"status": "deleted", "directive_id": "dir-1"}` {
			t.Errorf("text %q", r.Text)
		}
		eq(t, "args", mustCall(t, e, "delete_directive").args, []any{"test-bank", "dir-1"})
	})
	t.Run("test_delete_directive_not_found", func(t *testing.T) {
		e := mmFixture()
		e.results["delete_directive"] = false
		eq(t, "result", parsed(t, runTool(t, e, true, "delete_directive", `{"directive_id":"missing"}`)), om("error", "Directive 'missing' not found"))
	})
	t.Run("test_list_directives_empty", func(t *testing.T) {
		e := mmFixture()
		e.results["list_directives"] = &ItemPage{Items: []any{}, Total: 0}
		if r := runTool(t, e, true, "list_directives", `{}`); r.Text != "{\n  \"items\": [],\n  \"total\": 0\n}" {
			t.Errorf("text %q", r.Text)
		}
	})
}

// TestListToolBounds for the tools of this part: limit trimmed to 1000, a zero limit refused.
func TestPortedListToolBoundsPart2(t *testing.T) {
	for _, tool := range []string{"list_mental_models", "list_directives"} {
		t.Run("test_limit_over_the_cap_is_trimmed/"+tool, func(t *testing.T) {
			e := mmFixture()
			runTool(t, e, true, tool, `{"limit":100000}`)
			eq(t, "limit", mustCall(t, e, tool).kw("limit"), 1000)
		})
		t.Run("positive limit/"+tool, func(t *testing.T) {
			e := mmFixture()
			if runErr(e, true, tool, `{"limit":0}`) == nil {
				t.Error("limit 0 accepted")
			}
			notCalled(t, e, tool)
		})
	}
}

func TestPortedPageTreeProjection(t *testing.T) {
	t.Run("test_nests_pages_under_their_folder", func(t *testing.T) {
		roots, err := PageTreeJSON(pageNodes())
		if err != nil {
			t.Fatal(err)
		}
		if len(roots) != 1 || get(roots[0].(*pyjson.OrderedMap), "id") != "kf-1" {
			t.Fatalf("roots %s", dumps(roots))
		}
		children := get(roots[0].(*pyjson.OrderedMap), "children").([]any)
		if len(children) != 1 || get(children[0].(*pyjson.OrderedMap), "id") != "kp-1" {
			t.Errorf("children %s", dumps(children))
		}
	})
	t.Run("test_page_carries_mental_model_metadata", func(t *testing.T) {
		roots, _ := PageTreeJSON(pageNodes())
		page := get(roots[0].(*pyjson.OrderedMap), "children").([]any)[0]
		eq(t, "page", page, om("id", "kp-1", "kind", "page", "name", "Deploys", "parent_id", "kf-1", "managed", false,
			"mental_model_id", "mm-page", "description", "How is the service deployed?", "tags", []any{"ops"},
			"timestamp", "2026-01-02T00:00:00+00:00", "trigger", om("refresh_after_consolidation", true), "is_stale", false))
	})
	t.Run("test_orphaned_node_becomes_a_root", func(t *testing.T) {
		n := pageNode()
		n.Set("parent_id", "kf-missing")
		roots, _ := PageTreeJSON([]*pyjson.OrderedMap{n})
		if len(roots) != 1 || get(roots[0].(*pyjson.OrderedMap), "id") != "kp-1" {
			t.Errorf("roots %s", dumps(roots))
		}
	})
	t.Run("a page under a page gets a children list last", func(t *testing.T) {
		child := om("id", "kp-2", "kind", "page", "name", "Sub", "parent_id", "kp-1")
		roots, _ := PageTreeJSON([]*pyjson.OrderedMap{pageNode(), child})
		p := roots[0].(*pyjson.OrderedMap)
		keys := p.Keys()
		if keys[len(keys)-1] != "children" || len(get(p, "children").([]any)) != 1 {
			t.Errorf("page %s", dumps(p))
		}
	})
	t.Run("missing kind is a KeyError", func(t *testing.T) {
		if _, err := PageNodeJSON(om("id", "x", "name", "n")); err == nil || err.Error() != "'kind'" {
			t.Errorf("err %v", err)
		}
	})
}

func TestPortedPagesTools(t *testing.T) {
	t.Run("test_get_tree", func(t *testing.T) {
		e := mmFixture()
		r := runTool(t, e, true, "get_page_tree", `{}`)
		roots := get(parsed(t, r), "roots").([]any)
		eq(t, "root", get(roots[0].(*pyjson.OrderedMap), "id"), "kf-1")
		eq(t, "with_staleness", mustCall(t, e, "list_page_nodes").kw("with_staleness"), true)
		if !strings.HasPrefix(r.Text, "{\n  \"roots\": [\n    {\n      \"id\": \"kf-1\",") {
			t.Errorf("text %q", r.Text)
		}
	})
	t.Run("test_get_tree_single_bank", func(t *testing.T) {
		r := runTool(t, mmFixture(), false, "get_page_tree", `{}`)
		eq(t, "kind", get(get(parsed(t, r), "roots").([]any)[0].(*pyjson.OrderedMap), "kind"), "folder")
	})
	t.Run("test_search", func(t *testing.T) {
		e := mmFixture()
		m := parsed(t, runTool(t, e, true, "search_pages", `{"query":"deploy","limit":5}`))
		eq(t, "total/id", []any{get(m, "total"), get(get(m, "results").([]any)[0].(*pyjson.OrderedMap), "id")}, []any{1, "kp-1"})
		c := mustCall(t, e, "search_pages")
		eq(t, "query/limit", []any{c.kw("query"), c.kw("limit")}, []any{"deploy", 5})
	})
	for _, tc := range []struct {
		in   string
		want int
	}{{"500", 50}, {"0", 1}, {"-5", 1}, {"50", 50}} {
		t.Run("test_search_clamps_limit/"+tc.in, func(t *testing.T) {
			e := mmFixture()
			runTool(t, e, true, "search_pages", `{"query":"deploy","limit":`+tc.in+`}`)
			eq(t, "limit", mustCall(t, e, "search_pages").kw("limit"), tc.want)
		})
	}
	t.Run("test_get_page_renders_markdown", func(t *testing.T) {
		m := parsed(t, runTool(t, mmFixture(), true, "get_page", `{"page_id":"kp-1"}`))
		eq(t, "page", m, om("id", "kp-1", "name", "Deploys", "type", "runbook", "description", "How is the service deployed?",
			"tags", []any{"ops"}, "timestamp", "2026-01-02T00:00:00+00:00",
			"markdown", "---\nid: \"kp-1\"\ntype: \"runbook\"\ntitle: \"Deploys\"\ndescription: \"How is the service deployed?\"\ntags:\n  - \"ops\"\ntimestamp: \"2026-01-02T00:00:00+00:00\"\n---\n\nRun `make deploy`.\n"))
	})
	t.Run("test_get_page_with_no_body_yet_says_so", func(t *testing.T) {
		e := mmFixture()
		p := knowledgePage()
		p.Set("content", "")
		e.results["get_page"] = p
		md := get(parsed(t, runTool(t, e, true, "get_page", `{"page_id":"kp-1"}`)), "markdown").(string)
		if !strings.Contains(md, markdown.EmptyPageNotice) {
			t.Errorf("markdown %q", md)
		}
	})
	t.Run("get_page timestamp falls back to created_at", func(t *testing.T) {
		e := mmFixture()
		p := knowledgePage()
		p.Set("last_refreshed_at", nil)
		p.Set("created_at", "2025-12-01T00:00:00+00:00")
		e.results["get_page"] = p
		eq(t, "timestamp", get(parsed(t, runTool(t, e, false, "get_page", `{"page_id":"kp-1"}`)), "timestamp"), "2025-12-01T00:00:00+00:00")
	})
	t.Run("test_get_page_not_found", func(t *testing.T) {
		e := mmFixture()
		e.results["get_page"] = nil
		if r := runTool(t, e, true, "get_page", `{"page_id":"kp-missing"}`); r.Text != "{\n  \"error\": \"Page 'kp-missing' not found in bank 'test-bank'\"\n}" {
			t.Errorf("text %q", r.Text)
		}
	})
	t.Run("test_create_folder", func(t *testing.T) {
		e := mmFixture()
		m := parsed(t, runTool(t, e, true, "create_page_folder", `{"name":"Runbooks"}`))
		eq(t, "folder", m, om("id", "kf-1", "kind", "folder", "name", "Runbooks", "parent_id", nil, "managed", false,
			"timestamp", "2026-01-01T00:00:00+00:00", "children", []any{}))
		eq(t, "parent_id", mustCall(t, e, "create_page_folder").kw("parent_id"), nil)
	})
	t.Run("test_create_folder_rejects_bad_parent", func(t *testing.T) {
		e := mmFixture()
		e.results["create_page_folder"] = errors.New("Parent folder 'kf-x' not found")
		eq(t, "result", parsed(t, runTool(t, e, true, "create_page_folder", `{"name":"Runbooks","parent_id":"kf-x"}`)),
			om("error", "Parent folder 'kf-x' not found"))
	})
	t.Run("test_create_page_schedules_refresh", func(t *testing.T) {
		e := mmFixture()
		m := parsed(t, runTool(t, e, true, "create_page", `{"name":"Deploys","source_query":"How is it deployed?"}`))
		eq(t, "result", m, om("page_id", "kp-1", "mental_model_id", "mm-page", "operation_id", "op-123", "status", "created",
			"message", "Page 'Deploys' created. Content is being generated asynchronously."))
		c := mustCall(t, e, "create_page")
		eq(t, "trigger/tags/content", []any{c.kw("trigger"), c.kw("tags"), c.kw("content")}, []any{nil, nil, ""})
		eq(t, "refresh", mustCall(t, e, "submit_async_refresh_mental_model").kw("mental_model_id"), "mm-page")
	})
	t.Run("test_create_page_with_refresh_flag", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "create_page", `{"name":"Deploys","source_query":"q","tags":["ops"],"max_tokens":512,"refresh_after_consolidation":false}`)
		c := mustCall(t, e, "create_page")
		eq(t, "kwargs", []any{c.kw("trigger"), c.kw("tags"), c.kw("max_tokens")},
			[]any{om("refresh_after_consolidation", false), []any{"ops"}, 512})
	})
	t.Run("create_page empty tags are None", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "create_page", `{"name":"Deploys","source_query":"q","tags":[]}`)
		eq(t, "tags", mustCall(t, e, "create_page").kw("tags"), nil)
	})
	t.Run("test_create_page_with_trigger_policy", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "create_page", `{"name":"Deploys","source_query":"q",
			"trigger":{"refresh_cron":"0 3 * * *","fact_types":["world","observation"],"recall_max_tokens":8000}}`)
		eq(t, "trigger", mustCall(t, e, "create_page").kw("trigger"),
			om("refresh_cron", "0 3 * * *", "fact_types", []any{"world", "observation"}, "recall_max_tokens", 8000))
	})
	t.Run("test_create_page_rejects_contradictory_refresh_triggers", func(t *testing.T) {
		e := mmFixture()
		r := runTool(t, e, true, "create_page", `{"name":"Deploys","source_query":"q","trigger":{"refresh_cron":"0 3 * * *"},"refresh_after_consolidation":true}`)
		eq(t, "result", parsed(t, r), om("error", exclusiveRefresh))
		notCalled(t, e, "create_page")
	})
	t.Run("test_update_page_trigger_is_a_patch", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "update_page_node", `{"node_id":"kp-1","trigger":{"mode":"full","tags_match":"any"}}`)
		eq(t, "trigger", mustCall(t, e, "update_page_node").kw("trigger"), om("mode", "full", "tags_match", "any"))
	})
	t.Run("test_update_page_trigger_alone_is_enough_to_update", func(t *testing.T) {
		e := mmFixture()
		contains(t, runTool(t, e, true, "update_page_node", `{"node_id":"kp-1","trigger":{"refresh_cron":"0 4 * * *"}}`), `"kp-1"`)
		mustCall(t, e, "update_page_node")
		notCalled(t, e, "submit_async_refresh_mental_model")
	})
	t.Run("test_create_page_duplicate_name", func(t *testing.T) {
		e := mmFixture()
		e.results["create_page"] = nil
		if r := runTool(t, e, true, "create_page", `{"name":"Deploys","source_query":"q"}`); r.Text != "{\n  \"error\": \"A page named 'Deploys' already exists in this folder\"\n}" {
			t.Errorf("text %q", r.Text)
		}
		notCalled(t, e, "submit_async_refresh_mental_model")
	})
	t.Run("test_update_rename", func(t *testing.T) {
		e := mmFixture()
		eq(t, "id", get(parsed(t, runTool(t, e, true, "update_page_node", `{"node_id":"kp-1","name":"Deployments"}`)), "id"), "kp-1")
		c := mustCall(t, e, "update_page_node")
		eq(t, "kwargs", c.kwargs, om("bank_id", "test-bank", "node_id", "kp-1", "name", "Deployments", "parent_id", "<KEEP_PARENT>",
			"source_query", nil, "tags", nil, "max_tokens", nil, "trigger", nil))
	})
	t.Run("test_update_move_to_folder", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "update_page_node", `{"node_id":"kp-1","parent_id":"kf-2"}`)
		eq(t, "parent", mustCall(t, e, "update_page_node").kw("parent_id"), "kf-2")
	})
	t.Run("test_update_move_to_root", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "update_page_node", `{"node_id":"kp-1","parent_id":"root"}`)
		eq(t, "parent", mustCall(t, e, "update_page_node").kw("parent_id"), nil)
	})
	t.Run("test_update_onto_a_taken_name_is_a_tool_error", func(t *testing.T) {
		e := mmFixture()
		e.results["update_page_node"] = &ValidationError{Msg: "A page named 'Orders' already exists in this folder"}
		eq(t, "result", parsed(t, runTool(t, e, true, "update_page_node", `{"node_id":"kp-1","parent_id":"kf-2"}`)),
			om("error", "A page named 'Orders' already exists in this folder"))
	})
	t.Run("test_update_source_query_triggers_refresh", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "update_page_node", `{"node_id":"kp-1","source_query":"new question?"}`)
		eq(t, "source_query", mustCall(t, e, "update_page_node").kw("source_query"), "new question?")
		eq(t, "refresh", mustCall(t, e, "submit_async_refresh_mental_model").kw("mental_model_id"), "mm-page")
	})
	t.Run("update source_query on a folder does not refresh", func(t *testing.T) {
		e := mmFixture()
		e.results["update_page_node"] = knowledgeFolder()
		runTool(t, e, true, "update_page_node", `{"node_id":"kf-1","source_query":"q"}`)
		notCalled(t, e, "submit_async_refresh_mental_model")
	})
	t.Run("test_update_tags_only_does_not_refresh", func(t *testing.T) {
		e := mmFixture()
		runTool(t, e, true, "update_page_node", `{"node_id":"kp-1","tags":[]}`)
		eq(t, "tags", mustCall(t, e, "update_page_node").kw("tags"), []any{})
		notCalled(t, e, "submit_async_refresh_mental_model")
	})
	both := func(name string, f func(t *testing.T, multi bool)) {
		t.Run(name+"/multi", func(t *testing.T) { f(t, true) })
		t.Run(name+"/single", func(t *testing.T) { f(t, false) })
	}
	both("test_update_requires_a_field", func(t *testing.T, multi bool) {
		e := mmFixture()
		eq(t, "result", parsed(t, runTool(t, e, multi, "update_page_node", `{"node_id":"kp-1"}`)),
			om("error", "Provide name, parent_id, source_query, tags, max_tokens, trigger, and/or refresh_after_consolidation to update"))
		notCalled(t, e, "update_page_node")
	})
	both("test_update_not_found", func(t *testing.T, multi bool) {
		e := mmFixture()
		e.results["update_page_node"] = nil
		eq(t, "result", parsed(t, runTool(t, e, multi, "update_page_node", `{"node_id":"kp-missing","name":"x"}`)),
			om("error", "Page node 'kp-missing' not found in bank 'test-bank'"))
	})
	t.Run("test_delete_node", func(t *testing.T) {
		if r := runTool(t, mmFixture(), true, "delete_page_node", `{"node_id":"kp-1"}`); r.Text != `{"status": "deleted", "node_id": "kp-1"}` {
			t.Errorf("text %q", r.Text)
		}
	})
	both("test_delete_node_not_found", func(t *testing.T, multi bool) {
		e := mmFixture()
		e.results["delete_page_node"] = false
		eq(t, "result", parsed(t, runTool(t, e, multi, "delete_page_node", `{"node_id":"kp-missing"}`)),
			om("error", "Page node 'kp-missing' not found in bank 'test-bank'"))
	})
	t.Run("test_no_bank_configured", func(t *testing.T) {
		eq(t, "result", parsed(t, callAt(t, mmFixture(), true, "", "get_page_tree", `{}`)), om("error", "No bank_id configured"))
	})
	t.Run("renamed name runs the page tool", func(t *testing.T) {
		e := mmFixture()
		r, err := quiet(e).Call(context.Background(), &server.Call{Endpoint: server.Multi, Bank: "test-bank", Tool: "get_page_tree",
			CalledAs: "get_knowledge_base_tree", Arguments: json.RawMessage(`{}`), RC: &engine.RequestContext{}})
		if err != nil || !strings.Contains(r.Text, `"kf-1"`) {
			t.Errorf("%v %v", r, err)
		}
	})
}
