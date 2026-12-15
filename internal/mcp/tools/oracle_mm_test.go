//go:build oracle

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/args"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var triggerFieldValues = map[string][]any{
	"mode":                         {"full", "delta", nil, "bogus"},
	"refresh_after_consolidation":  {true, false, nil, "yes", 0},
	"refresh_cron":                 {"0 3 * * *", "  0 4 * * 0 ", "", "   ", nil, "every tuesday"},
	"full_refresh_cron":            {"0 3 * * 0", "", nil},
	"min_refresh_interval_seconds": {0, 60, "7", nil, -1},
	"fact_types":                   {[]any{"world"}, []any{"observation", "experience"}, []any{}, nil, []any{"bad"}},
	"exclude_mental_models":        {true, false, nil},
	"exclude_mental_model_ids":     {[]any{"mm-2"}, []any{}, nil},
	"tags_match":                   {"any", "all", "any_strict", "all_strict", "exact", nil, "most"},
	"tag_groups": {[]any{om("tags", []any{"a"}, "match", "any")}, []any{om("filters", []any{om("tags", []any{"a"}), om("not", om("tags", []any{"b"}))})},
		nil, []any{om("and", "not-a-list")}},
	"include_chunks":                               {true, nil},
	"recall_max_tokens":                            {8000, nil, 1.0},
	"recall_chunks_max_tokens":                     {4000, nil},
	"budget":                                       {"low", "mid", "high", nil, "huge"},
	"reflect_search_observations_max_tokens":       {1, 5000, 0, nil},
	"reflect_search_observations_include_entities": {true, false, nil},
	"response_schema":                              {om("type", "object", "properties", om("a", om("type", "string"))), nil},
	"keep_trace":                                   {true, nil},
	"bogus":                                        {1},
}

var triggerFields = []string{"mode", "refresh_after_consolidation", "refresh_cron", "full_refresh_cron",
	"min_refresh_interval_seconds", "fact_types", "exclude_mental_models", "exclude_mental_model_ids", "tags_match",
	"tag_groups", "include_chunks", "recall_max_tokens", "recall_chunks_max_tokens", "budget",
	"reflect_search_observations_max_tokens", "reflect_search_observations_include_entities", "response_schema",
	"keep_trace", "bogus"}

func genTriggerPatchArgs(r *rand.Rand) (string, *pyjson.OrderedMap) {
	tool := pick(r, []string{"create_mental_model", "update_mental_model", "create_page", "update_page_node"})
	a := pyjson.NewOrderedMap()
	switch tool {
	case "create_mental_model", "create_page":
		a.Set("name", "n")
		a.Set("source_query", "q")
	case "update_mental_model":
		a.Set("mental_model_id", "mm-1")
	default:
		a.Set("node_id", "kp-1")
	}
	if r.IntN(6) > 0 {
		trig := pyjson.NewOrderedMap()
		for range r.IntN(5) {
			f := pick(r, triggerFields)
			if f == "bogus" && r.IntN(4) > 0 {
				continue
			}
			trig.Set(f, pick(r, triggerFieldValues[f]))
		}
		if r.IntN(20) == 0 {
			a.Set("trigger", nil)
		} else {
			a.Set("trigger", trig)
		}
	}
	shorthand := "refresh_after_consolidation"
	if tool == "create_mental_model" || tool == "update_mental_model" {
		shorthand = "trigger_refresh_after_consolidation"
		if r.IntN(3) == 0 {
			a.Set("tags_match", pick(r, []any{"any", "all", "exact", nil}))
		}
	}
	if r.IntN(3) == 0 {
		a.Set(shorthand, pick(r, []any{true, false, nil}))
	}
	return tool, a
}

func goTriggerPatch(tool string, a *pyjson.OrderedMap) string {
	raw, _ := pyjson.Dumps(a, pyjson.Options{})
	v, err := args.Decode(catalog.Multi, tool, json.RawMessage(raw))
	if err != nil {
		return "refused"
	}
	var p *pyjson.OrderedMap
	switch x := v.(type) {
	case *catalog.CreateMentalModelArgs:
		p, err = TriggerPatch(x.Trigger, x.TagsMatch, x.TriggerRefreshAfterConsolidation)
	case *catalog.UpdateMentalModelArgs:
		p, err = TriggerPatch(x.Trigger, x.TagsMatch, x.TriggerRefreshAfterConsolidation)
	case *catalog.CreatePageArgs:
		p, err = TriggerPatch(x.Trigger, nil, x.RefreshAfterConsolidation)
	case *catalog.UpdatePageNodeArgs:
		p, err = TriggerPatch(x.Trigger, nil, x.RefreshAfterConsolidation)
	}
	if err != nil {
		return "error " + err.Error()
	}
	var pv any
	if p != nil {
		pv = p
	}
	s, _ := pyjson.Dumps(pv, pyjson.Options{})
	return "patch " + s
}

func pyOutcome(raw []byte, key string) string {
	v, err := pyjson.Loads(raw)
	if err != nil {
		return "bad oracle answer " + string(raw)
	}
	m := v.(*pyjson.OrderedMap)
	if _, ok := m.Get("refused"); ok {
		return "refused"
	}
	if e, ok := m.Get("error"); ok {
		return "error " + e.([]any)[1].(string)
	}
	x, _ := m.Get(key)
	if key == "ok" {
		return "ok " + x.(string)
	}
	s, _ := pyjson.Dumps(x, pyjson.Options{})
	return key + " " + s
}

// TestOracleMM checks the trigger patch (argument validation, then the shorthands folded in) and
// the page tree projection against the reference on random inputs.
func TestOracleMM(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	run := func(t *testing.T, fn, key string, gen func(r *rand.Rand) (*pyjson.OrderedMap, func() string)) {
		r, n := oracletest.Rand(t), oracletest.N()
		const chunk = 20000
		mismatches, kinds := 0, map[string]int{}
		for done := 0; done < n; done += chunk {
			m := min(chunk, n-done)
			argv := make([]*pyjson.OrderedMap, m)
			gos := make([]func() string, m)
			calls := make([]oracle.BatchCall, m)
			for i := range m {
				argv[i], gos[i] = gen(r)
				calls[i] = oracle.BatchCall{Fn: fn, Args: encArgs{argv[i]}}
			}
			res, err := pool.CallMany(context.Background(), calls, 100)
			if err != nil {
				t.Fatal(err)
			}
			for i, py := range res {
				if py.Err != nil {
					t.Fatalf("case %d: oracle %v", done+i, py.Err)
				}
				want, got := pyOutcome(py.Raw, key), gos[i]()
				kind, _, _ := strings.Cut(want, " ")
				kinds[kind]++
				if got != want {
					mismatches++
					if mismatches <= 8 {
						s, _ := pyjson.Dumps(argv[i], pyjson.Options{})
						t.Errorf("case %d\nargs   %.1500s\npython %q\ngo     %q", done+i, s, want, got)
					}
				}
			}
		}
		t.Logf("%d cases, %d mismatches, outcomes %v", n, mismatches, kinds)
	}
	t.Run("TriggerPatch", func(t *testing.T) {
		run(t, "mcptools.trigger_patch", "patch", func(r *rand.Rand) (*pyjson.OrderedMap, func() string) {
			tool, a := genTriggerPatchArgs(r)
			return om("tool", tool, "arguments", a), func() string { return goTriggerPatch(tool, a) }
		})
	})
	t.Run("PageTree", func(t *testing.T) {
		run(t, "mcptools.page_tree", "ok", func(r *rand.Rand) (*pyjson.OrderedMap, func() string) {
			nodes := genPageNodes(r)
			return om("nodes", nodes), func() string {
				in := make([]*pyjson.OrderedMap, len(nodes))
				for i, n := range nodes {
					in[i] = n.(*pyjson.OrderedMap)
				}
				roots, err := PageTreeJSON(in)
				if err != nil {
					return "error " + err.Error()
				}
				s, err := pyjson.Dumps(roots, pyjson.Options{EnsureASCII: true})
				if err != nil {
					return "error " + err.Error()
				}
				return "ok " + s
			}
		})
	})
}

func genPageNodes(r *rand.Rand) []any {
	n := r.IntN(7)
	ids := make([]any, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("k%d", i)
		if r.IntN(15) == 0 {
			ids[i] = i + 100
		}
	}
	nodes := make([]any, n)
	for i := range nodes {
		m := pyjson.NewOrderedMap()
		if r.IntN(150) > 0 {
			m.Set("id", ids[i])
		}
		if r.IntN(150) > 0 {
			m.Set("kind", pick(r, []any{"page", "page", "folder", "folder", "other"}))
		}
		if r.IntN(150) > 0 {
			m.Set("name", pick(r, []any{"Deploys", "Привет", "a\"b", ""}))
		}
		if r.IntN(4) > 0 {
			var parents []any
			for j, id := range ids {
				if j != i {
					parents = append(parents, id)
				}
			}
			parents = append(parents, nil, "", "missing")
			m.Set("parent_id", pick(r, parents))
		}
		if r.IntN(2) == 0 {
			m.Set("managed", pick(r, []any{true, false, nil, 0, 1, "", "x", []any{}, []any{1}}))
		}
		for _, k := range []string{"mental_model_id", "source_query", "last_refreshed_at", "updated_at"} {
			if r.IntN(2) == 0 {
				m.Set(k, pick(r, []any{nil, "", "mm-1", "2026-01-02T00:00:00+00:00"}))
			}
		}
		if r.IntN(2) == 0 {
			m.Set("tags", pick(r, []any{nil, []any{}, []any{"ops"}, []any{"type:runbook", "ops"}, ""}))
		}
		if r.IntN(2) == 0 {
			m.Set("trigger", pick(r, []any{nil, om("refresh_after_consolidation", true), om()}))
		}
		if r.IntN(2) == 0 {
			m.Set("is_stale", pick(r, []any{nil, true, false}))
		}
		nodes[i] = m
	}
	return nodes
}
