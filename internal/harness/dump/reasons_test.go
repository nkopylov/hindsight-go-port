package dump

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// TestReasonsPresent is H8 (14 §12): every volatile, float_tol and excluded entry of the repository's
// tables.yaml (and every other special entry) carries a written reason, and the loader rejects a
// config where one is blank.
func TestReasonsPresent(t *testing.T) {
	cfg := repoConfig(t)
	missing := func(what string) { t.Errorf("%s: empty reason", what) }
	for _, e := range cfg.VolatileJSONKeys {
		if blank(e.Reason) {
			missing("volatile_json_keys " + e.Pattern)
		}
	}
	for _, e := range cfg.ErrorClassJSONKeys {
		if blank(e.Reason) {
			missing("error_class_json_keys " + e.Key)
		}
	}
	for _, e := range cfg.UnorderedJSONLists {
		if blank(e.Reason) {
			missing("unordered_json_lists " + e.Key)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Tables)) {
		tb := cfg.Tables[name]
		if tb.Policy != Exact && blank(tb.Reason) {
			missing(name + " policy " + string(tb.Policy))
		}
		for what, list := range map[string][]Reasoned{"volatile": tb.Volatile, "float_tol": tb.FloatTol,
			"transforms": tb.Transforms, "unordered_pairs": tb.UnorderedPairs, "unordered_arrays": tb.UnorderedArrays,
			"exclude_rows": tb.ExcludeRows} {
			for _, e := range list {
				if blank(e.Reason) {
					missing(name + "." + what + " " + e.Column + strings.Join(e.Columns, ","))
				}
			}
		}
	}
	for _, rr := range cfg.Responses {
		if blank(rr.Reason) {
			missing("responses " + rr.Endpoint + " " + rr.List)
		}
	}

	base := `version: 1
volatile_json_keys: [{pattern: "*_ms", reason: R1}]
error_class_json_keys: [{key: last_retry_error, reason: R2}]
unordered_json_lists: [{key: a.ids, reason: R11}]
tables:
  a: {policy: excluded, reason: R3}
  b:
    policy: exact
    volatile: [{column: c1, reason: R4}]
    float_tol: [{column: c2, reason: R5}]
    transforms: [{column: c3, transform: worker, reason: R6}]
    unordered_pairs: [{columns: [c4, c5], reason: R7}]
    exclude_rows: [{column: c6, value: v, reason: R12}]
  c: {policy: multiset, columns: [x], reason: R8}
  d: {policy: drained-empty, reason: R9}
responses:
  - {endpoint: "GET /x/{id}", list: items, order: time, by: [created_at], reason: R10}
`
	if _, err := ParseConfig([]byte(base)); err != nil {
		t.Fatalf("base config: %v", err)
	}
	for i := 1; i <= 12; i++ {
		for _, blankReason := range []string{`""`, `"  "`} {
			r := fmt.Sprintf("R%d", i)
			bad := strings.Replace(base, "reason: "+r+"}", "reason: "+blankReason+"}", 1)
			if bad == base {
				t.Fatalf("R%d not found in the base config", i)
			}
			if _, err := ParseConfig([]byte(bad)); err == nil {
				t.Errorf("reason R%d = %s accepted", i, blankReason)
			}
		}
	}
}
