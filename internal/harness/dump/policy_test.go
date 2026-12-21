package dump

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// The 33 tables of 1.3.3 and their policies (14 §8.1).
var wantPolicies = map[Policy][]string{
	Exact: {"alembic_version", "async_operations", "bank_aliases", "banks", "chunks", "directives", "documents",
		"entities", "entity_cooccurrences", "invalidated_memory_units", "knowledge_pages", "memory_links",
		"memory_units", "mental_model_history", "mental_models", "observation_history", "session_moments", "session_turns",
		"sessions", "unit_entities", "webhooks"},
	DrainedEmpty: {"entity_maintenance_queue", "graph_maintenance_queue"},
	Multiset:     {"llm_requests"},
	Excluded: {"attachments", "audit_log", "bank_stats_cache", "file_storage", "kb_documents", "kb_passage_vectors",
		"kb_passages", "kb_staged_passage_vectors", "kb_staged_passages"},
}

func TestPolicyRepoConfig(t *testing.T) {
	cfg, err := LoadConfig("../../../harness/dump/tables.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Tables) != 33 {
		t.Errorf("%d tables, want 33", len(cfg.Tables))
	}
	got := map[Policy][]string{}
	for _, name := range slices.Sorted(maps.Keys(cfg.Tables)) {
		got[cfg.Tables[name].Policy] = append(got[cfg.Tables[name].Policy], name)
	}
	for p, want := range wantPolicies {
		if !slices.Equal(got[p], want) {
			t.Errorf("%s: %v, want %v", p, got[p], want)
		}
	}
	if c := cfg.Tables["llm_requests"].Columns; !slices.Equal(c, []string{"bank_id", "operation", "scope", "status", "provider",
		"model", "input_tokens", "output_tokens", "cached_tokens", "thoughts_tokens", "llm_info"}) {
		t.Errorf("llm_requests tuple %v", c)
	}
}

func TestPolicyValidation(t *testing.T) {
	const base = "version: 1\nvolatile_json_keys: [{pattern: '*_ms', reason: r}]\ntables:\n"
	for name, c := range map[string]struct{ yaml, err string }{
		"ok":                 {base + "  a: {policy: exact}\n  b: {policy: excluded, reason: r}\n", ""},
		"excluded no reason": {base + "  a: {policy: excluded}\n", "a: policy excluded needs a reason"},
		"drained no reason":  {base + "  a: {policy: drained-empty}\n", "a: policy drained-empty needs a reason"},
		"multiset no cols":   {base + "  a: {policy: multiset, reason: r}\n", "a: multiset needs columns"},
		"unknown policy":     {base + "  a: {policy: fuzzy}\n", `a: unknown policy "fuzzy"`},
		"volatile no reason": {base + "  a: {policy: exact, volatile: [{column: x}]}\n", "a.volatile x: empty reason"},
		"float_tol no reason": {base + "  a: {policy: exact, float_tol: [{column: w, reason: ''}]}\n",
			"a.float_tol w: empty reason"},
		"bad transform": {base + "  a: {policy: exact, transforms: [{column: x, transform: upper, reason: r}]}\n",
			`unknown transform "upper"`},
		"json key no reason": {"version: 1\nvolatile_json_keys: [{pattern: x}]\ntables:\n  a: {policy: exact}\n",
			`volatile_json_keys "x": empty reason`},
		"pair no reason": {base + "  a: {policy: exact, unordered_pairs: [{columns: [x, y]}]}\n",
			"a.unordered_pairs [x y]: two columns and a reason required"},
		"pair one column": {base + "  a: {policy: exact, unordered_pairs: [{columns: [x], reason: r}]}\n",
			"two columns and a reason required"},
		"sum no columns": {base + "  a: {policy: multiset, reason: r, columns: [x], sum_rows: [{column: s, pattern: 'e_*', reason: r}]}\n",
			"a.sum_rows s: pattern and columns required"},
		"sum no reason": {base + "  a: {policy: multiset, reason: r, columns: [x], sum_rows: [{column: s, pattern: 'e_*', columns: [x]}]}\n",
			"a.sum_rows s: empty reason"},
		"unknown field": {base + "  a: {policy: exact, colour: red}\n", "field colour not found"},
		"version":       {"version: 2\ntables:\n  a: {policy: exact}\n", "version 2, want 1"},
	} {
		_, err := ParseConfig([]byte(c.yaml))
		switch {
		case c.err == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%s: error %v, want %q", name, err, c.err)
		}
	}
}

func TestPolicyCheckComplete(t *testing.T) {
	cfg, err := ParseConfig([]byte("version: 1\ntables:\n  a: {policy: exact}\n  b: {policy: exact}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.CheckComplete([]string{"a", "b"}); err != nil {
		t.Error(err)
	}
	err = cfg.CheckComplete([]string{"a", "c"})
	if err == nil || !strings.Contains(err.Error(), `table "c" is not listed`) || !strings.Contains(err.Error(), `table "b" from tables.yaml is missing`) {
		t.Errorf("CheckComplete: %v", err)
	}
}
