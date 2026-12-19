package tools

import (
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Ports of the tests the 1.3.3 catch-up added to tests/test_mcp_tools.py and
// tests/test_mcp_document_updates.py: search_mental_models (9d94be480), min_scores on the search
// tools (e06ec7614, argument side), observation_scopes on retain, update_document, recall dates
// in the bank's zone (4e8166c42) and recall contexts sent once (fd1d0a5c6).

func modes(t *testing.T, f func(t *testing.T, multi bool)) {
	for _, multi := range []bool{true, false} {
		name := "single"
		if multi {
			name = "multi"
		}
		t.Run(name, func(t *testing.T) { f(t, multi) })
	}
}

// result is the tool's answer as the caller reads it: json.loads of the text of either endpoint.
func result(t *testing.T, e *echoEngine, multi bool, tool, args string) *pyjson.OrderedMap {
	t.Helper()
	return parsed(t, runTool(t, e, multi, tool, args))
}

func TestPortedSearchMentalModelsTool(t *testing.T) {
	refunds := om("id", "mm-refunds", "name", "Refunds", "mental_model_id", "mm-refunds",
		"source_query", "How are refunds handled?", "snippet", "Refunds go out within 14 days",
		"scores", om("final", 0.9, "semantic", nil, "keyword", nil), "updated_at", "2026-01-02T00:00:00+00:00")
	fixture := func() *echoEngine {
		e := newFixture()
		e.results["search_mental_models"] = []any{refunds}
		return e
	}
	t.Run("test_search", func(t *testing.T) {
		e := fixture()
		r := result(t, e, true, "search_mental_models", `{"query":"refunds","limit":5}`)
		eq(t, "total", get(r, "total"), 1)
		eq(t, "id", get(get(r, "results").([]any)[0].(*pyjson.OrderedMap), "id"), "mm-refunds")
		c := mustCall(t, e, "search_mental_models")
		eq(t, "kwargs", c.kwargs, om("bank_id", "test-bank", "query", "refunds", "limit", 5, "min_scores", nil))
	})
	t.Run("test_search_single_bank", func(t *testing.T) {
		e := fixture()
		r := result(t, e, false, "search_mental_models", `{"query":"refunds"}`)
		eq(t, "name", get(get(r, "results").([]any)[0].(*pyjson.OrderedMap), "name"), "Refunds")
		eq(t, "limit", mustCall(t, e, "search_mental_models").kw("limit"), 10)
	})
	t.Run("test_search_clamps_limit", func(t *testing.T) {
		e := fixture()
		runTool(t, e, true, "search_mental_models", `{"query":"refunds","limit":500}`)
		eq(t, "limit", mustCall(t, e, "search_mental_models").kw("limit"), 50)
	})
}

func TestPortedSearchMinScores(t *testing.T) {
	t.Run("test_search_passes_min_scores", func(t *testing.T) {
		e := newFixture()
		runTool(t, e, true, "search_pages", `{"query":"deploy"}`)
		eq(t, "min_scores", mustCall(t, e, "search_pages").kw("min_scores"), nil)
		runTool(t, e, true, "search_pages", `{"query":"deploy","min_scores":{"semantic":0.5}}`)
		eq(t, "min_scores", mustCall(t, e, "search_pages").kw("min_scores"),
			om("<MinScores>", om("semantic", 0.5, "keyword", nil, "reranker", nil, "final", nil)))
	})
	t.Run("test_search_mental_models_passes_min_scores", func(t *testing.T) {
		e := newFixture()
		runTool(t, e, false, "search_mental_models", `{"query":"deploy","min_scores":{"keyword":0.1}}`)
		eq(t, "min_scores", mustCall(t, e, "search_mental_models").kw("min_scores"),
			om("<MinScores>", om("semantic", nil, "keyword", 0.1, "reranker", nil, "final", nil)))
	})
	t.Run("invalid_min_scores_is_an_error_result", func(t *testing.T) {
		e := newFixture()
		r := result(t, e, true, "search_pages", `{"query":"deploy","min_scores":{"semantic":"high"}}`)
		if msg, _ := get(r, "error").(string); !strings.Contains(msg, "MinScores") {
			t.Errorf("result %s", dumps(r))
		}
		if _, ok := e.last("search_pages"); ok {
			t.Error("engine called")
		}
	})
}

func TestPortedRetainObservationScopes(t *testing.T) {
	item := func(e *echoEngine, tool string) *pyjson.OrderedMap {
		name := "submit_async_retain"
		if tool == "sync_retain" {
			name = "retain_batch_async"
		}
		return mustCall(t, e, name).kw("contents").([]any)[0].(*pyjson.OrderedMap)
	}
	for _, tool := range []string{"retain", "sync_retain"} {
		for scopes, want := range map[string]any{`"shared"`: "shared", `[["project:orchid"]]`: []any{[]any{"project:orchid"}}} {
			t.Run("test_scopes_reach_the_item/"+tool+"/"+scopes, func(t *testing.T) {
				modes(t, func(t *testing.T, multi bool) {
					e := newFixture()
					runTool(t, e, multi, tool, `{"content":"handoff","tags":["project:orchid","session:1"],"observation_scopes":`+scopes+`}`)
					eq(t, "observation_scopes", get(item(e, tool), "observation_scopes"), want)
					eq(t, "tags", get(item(e, tool), "tags"), []any{"project:orchid", "session:1"})
				})
			})
		}
		t.Run("test_omitted_keeps_the_bank_default/"+tool, func(t *testing.T) {
			modes(t, func(t *testing.T, multi bool) {
				e := newFixture()
				runTool(t, e, multi, tool, `{"content":"handoff"}`)
				if _, ok := item(e, tool).Get("observation_scopes"); ok {
					t.Error("observation_scopes set")
				}
			})
		})
		t.Run("test_unknown_mode_is_rejected/"+tool, func(t *testing.T) {
			modes(t, func(t *testing.T, multi bool) {
				e := newFixture()
				if err := runErr(e, multi, tool, `{"content":"handoff","observation_scopes":"everything"}`); err == nil {
					t.Error("accepted")
				}
				if len(e.calls) != 0 {
					t.Errorf("engine called: %v", e.calls[0].name)
				}
			})
		})
	}
}

func TestPortedUpdateDocumentTool(t *testing.T) {
	t.Run("test_update_document_passes_only_given_fields", func(t *testing.T) {
		modes(t, func(t *testing.T, multi bool) {
			e := newFixture()
			e.results["update_document"] = true
			r := runTool(t, e, multi, "update_document", `{"document_id":"doc-1","observation_scopes":"shared"}`)
			eq(t, "result", parsed(t, r), om("status", "updated", "document_id", "doc-1"))
			if multi && r.Text != `{"status": "updated", "document_id": "doc-1"}` {
				t.Errorf("text %q", r.Text)
			}
			c := mustCall(t, e, "update_document")
			eq(t, "args", c.args, []any{"doc-1", "test-bank"})
			eq(t, "kwargs", c.kwargs, om("tags", nil, "add_tags", nil, "remove_tags", nil, "observation_scopes", "shared"))
		})
	})
	t.Run("explicit_empty_tags_reach_the_engine", func(t *testing.T) {
		e := newFixture()
		e.results["update_document"] = true
		runTool(t, e, true, "update_document", `{"document_id":"doc-1","tags":[]}`)
		eq(t, "tags", mustCall(t, e, "update_document").kw("tags"), []any{})
	})
	t.Run("test_update_document_without_fields_is_refused", func(t *testing.T) {
		modes(t, func(t *testing.T, multi bool) {
			e := newFixture()
			r := result(t, e, multi, "update_document", `{"document_id":"doc-1"}`)
			if msg, _ := get(r, "error").(string); !strings.Contains(msg, "At least one field") {
				t.Errorf("result %s", dumps(r))
			}
			if _, ok := e.last("update_document"); ok {
				t.Error("engine called")
			}
		})
	})
	t.Run("test_update_document_not_found", func(t *testing.T) {
		e := newFixture()
		e.results["update_document"] = false
		r := result(t, e, true, "update_document", `{"document_id":"missing","add_tags":["x"]}`)
		eq(t, "error", get(r, "error"), "Document 'missing' not found in bank 'test-bank'")
	})
}

// recallFact is a MemoryFact dump in the backend's key order.
func recallFact(id, text string, ctx any, dates ...any) *pyjson.OrderedMap {
	d := []any{nil, nil, nil}
	copy(d, dates)
	return om("id", id, "text", text, "fact_type", "world", "entities", nil, "context", ctx, "occurred_start", d[0],
		"occurred_end", d[1], "mentioned_at", d[2], "document_id", nil, "metadata", nil, "chunk_id", nil, "tags", nil,
		"source_fact_ids", nil, "scores", nil)
}

func recallDump(results []any, sourceFacts *pyjson.OrderedMap) *pyjson.OrderedMap {
	var sf any
	if sourceFacts != nil {
		sf = sourceFacts
	}
	return om("results", results, "trace", nil, "entities", nil, "chunks", nil, "source_facts", sf,
		"source_facts_truncated", nil, "documents", nil)
}

func TestPortedRecallResponseSize(t *testing.T) {
	t.Run("test_recall_sends_each_context_once", func(t *testing.T) {
		modes(t, func(t *testing.T, multi bool) {
			header := strings.Repeat("Speaker labels are not names. ", 20)
			var facts []any
			for i, ctx := range []any{header, header, header + "!", nil} {
				facts = append(facts, recallFact("f"+string(rune('0'+i)), "fact", ctx))
			}
			e := newFixture()
			e.results["recall_async"] = recallDump(facts, om("s1", recallFact("s1", "source", header)))
			data := result(t, e, multi, "recall", `{"query":"test"}`)
			eq(t, "contexts", get(data, "contexts"), om("c1", header, "c2", header+"!"))
			var refs []any
			for _, r := range get(data, "results").([]any) {
				m := r.(*pyjson.OrderedMap)
				refs = append(refs, get(m, "context_ref"))
				if _, ok := m.Get("context"); ok {
					t.Error("a result keeps its context")
				}
			}
			eq(t, "context_ref", refs, []any{"c1", "c1", "c2", nil})
			s1 := get(get(data, "source_facts").(*pyjson.OrderedMap), "s1").(*pyjson.OrderedMap)
			eq(t, "source context_ref", get(s1, "context_ref"), "c1")
			if _, ok := s1.Get("context"); ok {
				t.Error("the source fact keeps its context")
			}
			keys := data.Keys()
			if keys[len(keys)-1] != "contexts" {
				t.Errorf("keys %v", keys)
			}
		})
	})
	t.Run("test_recall_shows_dates_in_the_bank_timezone", func(t *testing.T) {
		modes(t, func(t *testing.T, multi bool) {
			dates := []any{"2026-07-30T15:00:00+00:00", "2026-07-31T14:59:59+00:00", "2026-07-31T00:00:00+00:00"}
			odd := recallFact("f2", "odd", nil, nil, nil, "not a date")
			e := newFixture()
			e.results["recall_async"] = recallDump([]any{recallFact("f1", "incident", nil, dates...), odd},
				om("s1", recallFact("s1", "source", nil, dates...)))
			e.results["bank_timezone"] = "Asia/Seoul"
			data := result(t, e, multi, "recall", `{"query":"incidents"}`)
			local := om("occurred_start", "2026-07-31T00:00:00+09:00", "occurred_end", "2026-07-31T23:59:59+09:00",
				"mentioned_at", "2026-07-31T09:00:00+09:00")
			results := get(data, "results").([]any)
			for _, shown := range []*pyjson.OrderedMap{results[0].(*pyjson.OrderedMap), get(get(data, "source_facts").(*pyjson.OrderedMap), "s1").(*pyjson.OrderedMap)} {
				eq(t, "dates", om("occurred_start", get(shown, "occurred_start"), "occurred_end", get(shown, "occurred_end"),
					"mentioned_at", get(shown, "mentioned_at")), local)
			}
			eq(t, "odd", get(results[1].(*pyjson.OrderedMap), "mentioned_at"), "not a date")
			eq(t, "resolver bank", mustCall(t, e, "resolve_full_config").args, []any{"test-bank"})
		})
	})
	t.Run("test_recall_dates_stay_utc_without_a_bank_timezone", func(t *testing.T) {
		modes(t, func(t *testing.T, multi bool) {
			e := newFixture()
			e.results["recall_async"] = recallDump([]any{recallFact("f1", "x", nil, nil, nil, "2026-07-31T00:00:00+00:00")}, nil)
			data := result(t, e, multi, "recall", `{"query":"x"}`)
			eq(t, "mentioned_at", get(get(data, "results").([]any)[0].(*pyjson.OrderedMap), "mentioned_at"), "2026-07-31T00:00:00+00:00")
		})
	})
	t.Run("naive_and_placeholder_dates", func(t *testing.T) {
		e := newFixture()
		e.results["recall_async"] = recallDump([]any{recallFact("f1", "x", nil, "2026-07-31T00:00:00.250000", "0001-01-01T00:00:00+00:00", "")}, nil)
		e.results["bank_timezone"] = "America/New_York"
		f := get(result(t, e, true, "recall", `{"query":"x"}`), "results").([]any)[0].(*pyjson.OrderedMap)
		eq(t, "naive is UTC", get(f, "occurred_start"), "2026-07-30T20:00:00.250000-04:00")
		eq(t, "placeholder", get(f, "occurred_end"), "0001-01-01T00:00:00+00:00")
		eq(t, "empty", get(f, "mentioned_at"), "")
	})
}
