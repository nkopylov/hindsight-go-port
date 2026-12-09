package tags

import (
	"reflect"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

type mockResult struct{ tags []string }

func rowTags(r *mockResult) []string { return r.tags }

func mr(tags ...string) *mockResult { return &mockResult{tags} }

func untagged() *mockResult { return &mockResult{nil} }

func emptyTags() *mockResult { return &mockResult{[]string{}} }

func byTags(t *testing.T, rs []*mockResult, tags []string, match Match) []*mockResult {
	t.Helper()
	out, err := FilterByTags(rs, rowTags, tags, match)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func tagLists(rs []*mockResult) [][]string {
	out := make([][]string, len(rs))
	for i, r := range rs {
		out[i] = r.tags
	}
	return out
}

func wantLen(t *testing.T, got []*mockResult, n int) {
	t.Helper()
	if len(got) != n {
		t.Fatalf("got %d results %v, want %d", len(got), tagLists(got), n)
	}
}

func wantTags(t *testing.T, got []*mockResult, want ...[]string) {
	t.Helper()
	if g := tagLists(got); !reflect.DeepEqual(g, want) {
		t.Fatalf("got %v, want %v", g, want)
	}
}

func containsTags(rs []*mockResult, tags ...string) bool {
	for _, r := range rs {
		if reflect.DeepEqual(r.tags, tags) {
			return true
		}
	}
	return false
}

func allUntagged(rs []*mockResult) bool {
	for _, r := range rs {
		if len(r.tags) != 0 {
			return false
		}
	}
	return true
}

func mustGroups(t *testing.T, src string) []Group {
	t.Helper()
	v, err := pyjson.LoadsString(src)
	if err != nil {
		t.Fatal(err)
	}
	g, err := ParseGroups(v)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func lf(match Match, tags ...string) Group {
	return Group{Kind: Leaf, Tags: append([]string{}, tags...), Match: match, Resolve: ResolveExact}
}

type portedCase struct {
	name string
	run  func(t *testing.T)
}

func portedFilterByTags() []portedCase {
	return []portedCase{
		{"no_tags_returns_all", func(t *testing.T) {
			wantLen(t, byTags(t, []*mockResult{mr("a"), mr("b"), untagged()}, nil, Any), 3)
		}},
		{"empty_tags_returns_all", func(t *testing.T) {
			wantLen(t, byTags(t, []*mockResult{mr("a"), mr("b"), untagged()}, []string{}, Any), 3)
		}},
		{"any_mode_includes_matching_tags", func(t *testing.T) {
			got := byTags(t, []*mockResult{mr("a"), mr("b"), mr("c")}, []string{"a", "b"}, Any)
			wantLen(t, got, 2)
			if !containsTags(got, "a") || !containsTags(got, "b") || containsTags(got, "c") {
				t.Fatalf("got %v", tagLists(got))
			}
		}},
		{"any_mode_includes_untagged", func(t *testing.T) {
			wantLen(t, byTags(t, []*mockResult{mr("a"), untagged(), emptyTags()}, []string{"a"}, Any), 3)
		}},
		{"any_mode_includes_partial_overlap", func(t *testing.T) {
			got := byTags(t, []*mockResult{mr("a", "x"), mr("b", "y")}, []string{"a"}, Any)
			if !containsTags(got, "a", "x") {
				t.Fatalf("got %v", tagLists(got))
			}
		}},
		{"any_strict_excludes_untagged", func(t *testing.T) {
			wantTags(t, byTags(t, []*mockResult{mr("a"), untagged(), emptyTags()}, []string{"a"}, AnyStrict), []string{"a"})
		}},
		{"any_strict_excludes_non_matching", func(t *testing.T) {
			wantTags(t, byTags(t, []*mockResult{mr("a"), mr("b"), mr("c")}, []string{"a"}, AnyStrict), []string{"a"})
		}},
		{"all_mode_requires_all_tags", func(t *testing.T) {
			got := byTags(t, []*mockResult{mr("a", "b"), mr("a"), mr("b")}, []string{"a", "b"}, All)
			if !containsTags(got, "a", "b") {
				t.Fatalf("got %v", tagLists(got))
			}
		}},
		{"exact_mode_matches_only_equal_set", func(t *testing.T) {
			got := byTags(t, []*mockResult{mr("a"), mr("a", "b"), mr("b"), untagged()}, []string{"a"}, Exact)
			wantTags(t, got, []string{"a"})
		}},
		{"exact_mode_is_order_independent", func(t *testing.T) {
			got := byTags(t, []*mockResult{mr("b", "a"), mr("a"), mr("a", "b", "c")}, []string{"a", "b"}, Exact)
			wantTags(t, got, []string{"b", "a"})
		}},
		{"exact_mode_excludes_untagged", func(t *testing.T) {
			wantTags(t, byTags(t, []*mockResult{mr("a"), untagged(), emptyTags()}, []string{"a"}, Exact), []string{"a"})
		}},
		{"exact_mode_empty_scope_matches_untagged_only", func(t *testing.T) {
			got := byTags(t, []*mockResult{mr("a"), mr("a", "b"), untagged(), emptyTags()}, []string{}, Exact)
			wantLen(t, got, 2)
			if !allUntagged(got) {
				t.Fatalf("got %v", tagLists(got))
			}
		}},
		{"exact_mode_none_matches_untagged_only", func(t *testing.T) {
			got := byTags(t, []*mockResult{mr("a"), untagged(), emptyTags()}, nil, Exact)
			wantLen(t, got, 2)
			if !allUntagged(got) {
				t.Fatalf("got %v", tagLists(got))
			}
		}},
		{"all_mode_includes_untagged", func(t *testing.T) {
			wantLen(t, byTags(t, []*mockResult{mr("a", "b"), untagged(), emptyTags()}, []string{"a", "b"}, All), 3)
		}},
		{"all_strict_requires_all_tags", func(t *testing.T) {
			got := byTags(t, []*mockResult{mr("a", "b"), mr("a"), mr("b")}, []string{"a", "b"}, AllStrict)
			wantTags(t, got, []string{"a", "b"})
		}},
		{"all_strict_excludes_untagged", func(t *testing.T) {
			got := byTags(t, []*mockResult{mr("a", "b"), untagged(), emptyTags()}, []string{"a", "b"}, AllStrict)
			wantTags(t, got, []string{"a", "b"})
		}},
		{"all_strict_allows_superset", func(t *testing.T) {
			got := byTags(t, []*mockResult{mr("a", "b", "c"), mr("a")}, []string{"a", "b"}, AllStrict)
			wantTags(t, got, []string{"a", "b", "c"})
		}},
		{"all_strict_superset_observation_matches_incoming_memory_tags", func(t *testing.T) {
			exactMatch := mr("user:bob", "session:id1")
			superset := mr("session:id1", "user:bob", "place:online")
			rs := []*mockResult{exactMatch, superset, mr("user:alice", "session:id1"), mr("user:bob")}
			got := byTags(t, rs, []string{"user:bob", "session:id1"}, AllStrict)
			if len(got) != 2 || got[0] != exactMatch || got[1] != superset {
				t.Fatalf("got %v", tagLists(got))
			}
		}},
	}
}

func portedFilterByGroups() []portedCase {
	return []portedCase{
		{"groups_none_returns_all", func(t *testing.T) {
			wantLen(t, FilterByGroups([]*mockResult{mr("a"), mr("b"), untagged()}, rowTags, nil), 3)
		}},
		{"groups_empty_list_returns_all", func(t *testing.T) {
			wantLen(t, FilterByGroups([]*mockResult{mr("a"), untagged()}, rowTags, []Group{}), 2)
		}},
		{"single_leaf_any_strict_excludes_untagged", func(t *testing.T) {
			got := FilterByGroups([]*mockResult{mr("step:5"), mr("step:9"), untagged()}, rowTags, []Group{lf(AnyStrict, "step:5")})
			wantTags(t, got, []string{"step:5"})
		}},
		{"exact_leaf_empty_scope_matches_untagged_only", func(t *testing.T) {
			got := FilterByGroups([]*mockResult{mr("a"), mr("a", "b"), untagged(), emptyTags()}, rowTags, []Group{lf(Exact)})
			wantLen(t, got, 2)
			if !allUntagged(got) {
				t.Fatalf("got %v", tagLists(got))
			}
		}},
		{"single_leaf_all_strict_matches_superset", func(t *testing.T) {
			rs := []*mockResult{mr("user:alice", "step:5"), mr("user:alice", "step:5", "extra"), mr("user:alice"), untagged()}
			wantLen(t, FilterByGroups(rs, rowTags, []Group{lf(AllStrict, "user:alice", "step:5")}), 2)
		}},
		{"and_both_conditions_must_match", func(t *testing.T) {
			g := mustGroups(t, `[{"and": [{"tags": ["user:alice"], "match": "all_strict"}, {"tags": ["step:5"], "match": "any_strict"}]}]`)
			rs := []*mockResult{mr("user:alice", "step:5"), mr("user:alice"), mr("step:5"), untagged()}
			wantTags(t, FilterByGroups(rs, rowTags, g), []string{"user:alice", "step:5"})
		}},
		{"or_either_condition_matches", func(t *testing.T) {
			g := mustGroups(t, `[{"or": [{"tags": ["step:5"], "match": "any_strict"}, {"tags": ["priority:high"], "match": "all_strict"}]}]`)
			rs := []*mockResult{mr("step:5"), mr("priority:high"), mr("step:5", "priority:high"), mr("other"), untagged()}
			wantLen(t, FilterByGroups(rs, rowTags, g), 3)
		}},
		{"not_negation", func(t *testing.T) {
			g := mustGroups(t, `[{"not": {"tags": ["archived"], "match": "any_strict"}}]`)
			rs := []*mockResult{mr("archived"), mr("active"), mr("archived", "active"), untagged()}
			got := FilterByGroups(rs, rowTags, g)
			if containsTags(got, "archived") || containsTags(got, "archived", "active") {
				t.Fatalf("got %v", tagLists(got))
			}
		}},
		{"nested_and_containing_or", func(t *testing.T) {
			g := mustGroups(t, `[{"and": [{"tags": ["user:alice"], "match": "all_strict"}, {"or": [
				{"tags": ["step:5"], "match": "any_strict"}, {"tags": ["priority:high"], "match": "any_strict"}]}]}]`)
			rs := []*mockResult{mr("user:alice", "step:5"), mr("user:alice", "priority:high"), mr("user:alice"), mr("step:5"), untagged()}
			wantLen(t, FilterByGroups(rs, rowTags, g), 2)
		}},
		{"multiple_top_level_groups_are_anded", func(t *testing.T) {
			g := []Group{lf(AllStrict, "user:alice"), lf(AnyStrict, "step:5")}
			rs := []*mockResult{mr("user:alice", "step:5"), mr("user:alice"), mr("step:5")}
			wantTags(t, FilterByGroups(rs, rowTags, g), []string{"user:alice", "step:5"})
		}},
	}
}

func portedTagScope() []portedCase {
	return []portedCase{
		{"tags_satisfy_groups", func(t *testing.T) {
			dan := []Group{lf(AnyStrict, "user:dan", "kind:rule")}
			for _, c := range []struct {
				tags   []string
				groups []Group
				want   bool
			}{
				{[]string{"user:dan"}, dan, true},
				{[]string{"user:kate", "kind:rule"}, dan, true},
				{[]string{"user:kate"}, dan, false},
				{[]string{}, dan, false},
				{[]string{"anything"}, nil, true},
			} {
				if got := SatisfyGroups(c.tags, c.groups); got != c.want {
					t.Errorf("SatisfyGroups(%q) = %v", c.tags, got)
				}
			}
		}},
	}
}

var resolutionVocabulary = []string{"typescript", "javascript", "kubernetes", "mongodb", "mongoose", "user:alice", "user:kubernetes"}

func resolved(t *testing.T, g Group) []Group {
	t.Helper()
	g.Resolve = ResolveFuzzy
	out, err := ResolveGroups([]Group{g}, resolutionVocabulary)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func portedTagResolution() []portedCase {
	keeps := func(t *testing.T, groups []Group, r *mockResult, want bool) {
		t.Helper()
		if got := len(FilterByGroups([]*mockResult{r}, rowTags, groups)) == 1; got != want {
			t.Errorf("row %v kept = %v, want %v (groups %+v)", r.tags, got, want, groups)
		}
	}
	return []portedCase{
		{"unmatched_token_stays_unsatisfiable_not_empty", func(t *testing.T) {
			keeps(t, resolved(t, lf(AnyStrict, "nosuchtag")), mr("typescript"), false)
		}},
		{"all_becomes_an_and_of_ors_not_a_flattened_array", func(t *testing.T) {
			g := resolved(t, lf(AllStrict, "typsecript", "mongoos"))
			keeps(t, g, mr("typescript", "mongoose"), true)
			keeps(t, g, mr("typescript"), false)
		}},
		{"lenient_all_keeps_including_untagged", func(t *testing.T) {
			g := resolved(t, lf(All, "typsecript", "mongoos"))
			keeps(t, g, emptyTags(), true)
			keeps(t, g, untagged(), true)
		}},
		{"exact_becomes_an_or_over_the_cross_product", func(t *testing.T) {
			g := resolved(t, lf(Exact, "typsecript", "mongoos"))
			keeps(t, g, mr("typescript", "mongoose"), true)
			keeps(t, g, mr("typescript", "mongoose", "redis"), false)
		}},
		{"exact_drops_degenerate_combinations", func(t *testing.T) {
			keeps(t, resolved(t, lf(Exact, "typsecript", "typescropt")), mr("typescript"), false)
		}},
		{"empty_exact_scope_is_untouched", func(t *testing.T) {
			keeps(t, resolved(t, lf(Exact)), emptyTags(), true)
		}},
	}
}

func allPorted() []portedCase {
	var out []portedCase
	for _, part := range [][]portedCase{portedFilterByTags(), portedFilterByGroups(), portedTagScope(), portedTagResolution()} {
		out = append(out, part...)
	}
	return out
}

// portedMin is the number of Python test cases P3.3 ports: test_tags_visibility.py
// TestFilterResultsByTags 18 and TestFilterResultsByTagGroups 10, test_tag_scope.py 1, and the
// filter assertions of 6 test_tag_resolution.py tests.
const portedMin = 18 + 10 + 1 + 6

func TestPorted(t *testing.T) {
	for _, c := range allPorted() {
		t.Run(c.name, c.run)
	}
}

func TestPortedCount(t *testing.T) {
	if n := len(allPorted()); n < portedMin {
		t.Fatalf("%d ported cases, want >= %d", n, portedMin)
	}
}

func TestFilterByTagsUnknownMatch(t *testing.T) {
	want := `Unknown tags_match 'bogus'; expected one of ('any', 'all', 'any_strict', 'all_strict', 'exact')`
	if _, err := FilterByTags([]*mockResult{}, rowTags, []string{"a"}, "bogus"); err == nil || err.Error() != want {
		t.Fatalf("err %v", err)
	}
	rs := []*mockResult{mr("a")}
	if got, err := FilterByTags(rs, rowTags, nil, "bogus"); err != nil || &got[0] != &rs[0] {
		t.Fatalf("no tags must return the input: %v", err)
	}
}
