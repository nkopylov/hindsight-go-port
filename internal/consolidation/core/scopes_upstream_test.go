package core

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func js(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// scopeSetOf is a list of scopes as a set of frozensets, rendered comparably.
func scopeSetOf(scopes [][]string) map[string]bool {
	out := map[string]bool{}
	for _, s := range scopes {
		out[strings.Join(scopeSet(s), "\x00")] = true
	}
	return out
}

func sets(scopes ...[]string) map[string]bool { return scopeSetOf(scopes) }

func mustWrite(t *testing.T, tags []string, spec any) [][]string {
	t.Helper()
	got, err := ResolveWriteScopes(tags, spec)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func mustObs(t *testing.T, tags []string, spec any) [][]string {
	t.Helper()
	got, err := ResolveObsTagsList(tags, spec)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func mustKey(t *testing.T, tags []string, spec any) []string {
	t.Helper()
	got, err := BatchKey(tags, spec)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func mustSig(t *testing.T, tags []string, spec any) [][]string {
	t.Helper()
	got, err := BatchScopeSignature(tags, spec)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestResolveWriteScopesUpstream(t *testing.T) {
	ab := []string{"alice", "session"}
	for _, spec := range []any{nil, js("combined")} {
		if got := mustWrite(t, ab, spec); !reflect.DeepEqual(got, [][]string{{"alice", "session"}}) {
			t.Errorf("combined %v: %v", spec, got)
		}
	}
	for _, tags := range [][]string{{}, nil} {
		if got := mustWrite(t, tags, nil); !reflect.DeepEqual(got, [][]string{{}}) {
			t.Errorf("untagged %v: %v", tags, got)
		}
	}
	perTag := mustWrite(t, []string{"alice", "session", "thread"}, js("per_tag"))
	if !reflect.DeepEqual(scopeSetOf(perTag), sets([]string{"alice"}, []string{"session"}, []string{"thread"})) || len(perTag) != 3 {
		t.Errorf("per_tag: %v", perTag)
	}
	for _, mode := range []string{"per_tag", "all_combinations", "shared"} {
		if got := mustWrite(t, []string{}, js(mode)); !reflect.DeepEqual(got, [][]string{{}}) {
			t.Errorf("%s with no tags: %v", mode, got)
		}
	}
	if got := scopeSetOf(mustWrite(t, ab, js("all_combinations"))); !reflect.DeepEqual(got, sets([]string{"alice"}, []string{"session"}, ab)) {
		t.Errorf("all_combinations of two: %v", got)
	}
	want := sets([]string{"a"}, []string{"b"}, []string{"c"}, []string{"a", "b"}, []string{"a", "c"}, []string{"b", "c"}, []string{"a", "b", "c"})
	if got := scopeSetOf(mustWrite(t, []string{"a", "b", "c"}, js("all_combinations"))); !reflect.DeepEqual(got, want) {
		t.Errorf("all_combinations of three: %v", got)
	}
	if got := mustWrite(t, ab, js("shared")); !reflect.DeepEqual(got, [][]string{{}}) {
		t.Errorf("shared: %v", got)
	}
	if got := scopeSetOf(mustWrite(t, ab, js([][]string{{"alice"}, {"session"}, ab}))); !reflect.DeepEqual(got, sets([]string{"alice"}, []string{"session"}, ab)) {
		t.Errorf("explicit verbatim: %v", got)
	}
	if got := mustWrite(t, []string{"alice"}, js([][]string{{"unrelated_scope"}})); !reflect.DeepEqual(got, [][]string{{"unrelated_scope"}}) {
		t.Errorf("explicit ignores tags: %v", got)
	}
	if got := scopeSetOf(mustWrite(t, []string{"alice"}, js([][]string{{}, {"alice"}}))); !reflect.DeepEqual(got, sets([]string{}, []string{"alice"})) {
		t.Errorf("empty inner scope: %v", got)
	}
	if got := scopeSetOf(mustWrite(t, []string{"alice"}, []any{[]any{"alice"}, []any{"other"}})); !reflect.DeepEqual(got, sets([]string{"alice"}, []string{"other"})) {
		t.Errorf("decoded list: %v", got)
	}
	if got := mustWrite(t, []string{"alice"}, nil); !reflect.DeepEqual(got, [][]string{{"alice"}}) {
		t.Errorf("decoded None: %v", got)
	}
}

func TestResolveObsTagsListUpstream(t *testing.T) {
	for _, spec := range []any{nil, js("combined")} {
		if got := mustObs(t, []string{"a"}, spec); got != nil {
			t.Errorf("combined %v: %v", spec, got)
		}
	}
	if got := mustObs(t, []string{"a", "b"}, js("per_tag")); !reflect.DeepEqual(got, [][]string{{"a"}, {"b"}}) {
		t.Errorf("per_tag: %v", got)
	}
	got := mustObs(t, []string{"a", "b"}, js("all_combinations"))
	if got == nil || !reflect.DeepEqual(scopeSetOf(got), sets([]string{"a"}, []string{"b"}, []string{"a", "b"})) {
		t.Errorf("all_combinations: %v", got)
	}
	if got := mustObs(t, []string{}, js("per_tag")); got != nil {
		t.Errorf("per_tag without tags: %v", got)
	}
	spec := [][]string{{"a"}, {"a", "b"}}
	if got := mustObs(t, []string{"a", "b"}, js(spec)); !reflect.DeepEqual(got, spec) {
		t.Errorf("explicit passthrough: %v", got)
	}
	if got := mustObs(t, []string{"a", "b"}, js("shared")); !reflect.DeepEqual(got, [][]string{{}}) {
		t.Errorf("shared: %v", got)
	}
}

func TestDispatchLockAgreementUpstream(t *testing.T) {
	cases := []struct {
		tags []string
		spec any
	}{
		{[]string{"a", "b"}, nil},
		{[]string{"a", "b", "c"}, js("combined")},
		{[]string{"a", "b"}, js("per_tag")},
		{[]string{"a", "b", "c"}, js("all_combinations")},
		{[]string{"a", "b"}, js("shared")},
		{[]string{"a", "b"}, js([][]string{{"a"}, {"b"}, {"a", "b"}})},
		{[]string{"a"}, js([][]string{{"a"}, {"x"}})},
		{[]string{}, js("per_tag")},
		{[]string{"a", "b"}, js([]any{})},
		{[]string{}, js([]any{})},
		{[]string{"a", "b"}, []any{[]any{"a"}, []any{"b"}, []any{"a", "b"}}},
		{[]string{"a", "b"}, []any{}},
	}
	for _, c := range cases {
		dispatched := mustObs(t, c.tags, c.spec)
		locks := scopeSetOf(mustWrite(t, c.tags, c.spec))
		expected := scopeSetOf(dispatched)
		if len(dispatched) == 0 {
			expected = sets(c.tags)
		}
		for s := range expected {
			if !locks[s] {
				t.Errorf("tags %v spec %v: dispatched scope %q has no lock (locks %v)", c.tags, c.spec, s, locks)
			}
		}
	}
}

func TestScopeSortKeyUpstream(t *testing.T) {
	scopes := [][]string{{}, {"a"}, {"b"}, {"a", "b"}, {"a", "b", "c"}}
	keys := map[string]bool{}
	for _, s := range scopes {
		keys[js(ScopeSortKey(s))] = true
	}
	if len(keys) != len(scopes) {
		t.Errorf("two distinct scopes share a sort key: %v", keys)
	}
	if !reflect.DeepEqual(ScopeSortKey([]string{"x", "y", "z"}), ScopeSortKey([]string{"z", "y", "x"})) {
		t.Error("sort key depends on construction order")
	}
}

var (
	scopeSpecs = []any{nil, "combined", "per_tag", "all_combinations", "shared", []any{}, [][]string{{}},
		[][]string{{"a"}}, [][]string{{"b"}}, [][]string{{"a"}, {"b"}}, [][]string{{"a", "b"}}, [][]string{{"x"}}}
	tagSets = [][]string{{}, {"a"}, {"b"}, {"a", "b"}, {"b", "a"}, {"a", "c"}}
)

type memSpec struct {
	tags []string
	spec any
}

func allMemories() []memSpec {
	var out []memSpec
	for _, tags := range tagSets {
		for _, spec := range scopeSpecs {
			var s any
			if spec != nil {
				s = js(spec)
			}
			out = append(out, memSpec{slices.Clone(tags), s})
		}
	}
	return out
}

func effectivePassScopes(t *testing.T, m memSpec) map[string]bool {
	return scopeSetOf(mustSig(t, m.tags, m.spec))
}

func setKey(m map[string]bool) string {
	return js(slices.Sorted(func(y func(string) bool) {
		for k := range m {
			if !y(k) {
				return
			}
		}
	}))
}

func TestConsolidationBatchKeyUpstream(t *testing.T) {
	byKey := map[string][]memSpec{}
	var order []string
	for _, m := range allMemories() {
		k := js(mustKey(t, m.tags, m.spec))
		if _, ok := byKey[k]; !ok {
			order = append(order, k)
		}
		byKey[k] = append(byKey[k], m)
	}
	t.Run("same key implies same written scopes", func(t *testing.T) {
		for _, k := range order {
			seen := map[string]bool{}
			for _, m := range byKey[k] {
				seen[setKey(effectivePassScopes(t, m))] = true
			}
			if len(seen) != 1 {
				t.Errorf("batch key %s pools memories that write different scopes: %v", k, seen)
			}
		}
	})
	t.Run("same key implies same lock scopes", func(t *testing.T) {
		for _, k := range order {
			seen := map[string]bool{}
			for _, m := range byKey[k] {
				seen[setKey(scopeSetOf(mustWrite(t, m.tags, m.spec)))] = true
			}
			if len(seen) != 1 {
				t.Errorf("batch key %s pools memories with different lock scopes: %v", k, seen)
			}
		}
	})
	t.Run("stable across tag order and encoding", func(t *testing.T) {
		if !slices.Equal(mustKey(t, []string{"a", "b"}, nil), mustKey(t, []string{"b", "a"}, js("combined"))) {
			t.Error("combined key depends on tag order or encoding")
		}
		if !slices.Equal(mustKey(t, []string{"a"}, js([][]string{{"b"}, {"a"}})), mustKey(t, []string{"z"}, []any{[]any{"a"}, []any{"b"}})) {
			t.Error("explicit key depends on scope order or encoding")
		}
	})
	t.Run("shared pools across native tags", func(t *testing.T) {
		if !slices.Equal(mustKey(t, []string{"suggested_tool:terraform"}, js("shared")), mustKey(t, []string{"suggested_tool:gardea"}, js("shared"))) {
			t.Error("shared memories with different tags get different keys")
		}
	})
	for _, pair := range [][2]any{{nil, "shared"}, {nil, "per_tag"}, {nil, "all_combinations"}, {"shared", "per_tag"},
		{"per_tag", "all_combinations"}, {nil, [][]string{{"a"}}}, {"shared", [][]string{{}}}} {
		t.Run(fmt.Sprintf("same tags different modes %v %v", pair[0], pair[1]), func(t *testing.T) {
			enc := func(v any) any {
				if v == nil {
					return nil
				}
				return js(v)
			}
			a := memSpec{[]string{"a", "b"}, enc(pair[0])}
			b := memSpec{[]string{"a", "b"}, enc(pair[1])}
			sameKey := slices.Equal(mustKey(t, a.tags, a.spec), mustKey(t, b.tags, b.spec))
			sameScopes := reflect.DeepEqual(effectivePassScopes(t, a), effectivePassScopes(t, b))
			if sameKey != sameScopes {
				t.Errorf("keys equal %v, written scopes equal %v", sameKey, sameScopes)
			}
		})
	}
	for _, spec := range []any{nil, js("combined"), js([]any{})} {
		t.Run(fmt.Sprintf("falsy resolution keys as combined %v", spec), func(t *testing.T) {
			if got := mustKey(t, []string{"a", "b"}, spec); !slices.Equal(got, []string{"combined", "a", "b"}) {
				t.Errorf("key %v", got)
			}
		})
	}
	t.Run("empty explicit list does not pool across tags", func(t *testing.T) {
		if slices.Equal(mustKey(t, []string{"user:alice"}, js([]any{})), mustKey(t, []string{"user:bob"}, js([]any{}))) {
			t.Error("[] pooled two tag sets")
		}
	})
}

func TestBatchScopeSignatureUpstream(t *testing.T) {
	cases := []struct {
		tags []string
		spec any
		want [][]string
	}{
		{[]string{"b", "a"}, nil, [][]string{{"a", "b"}}},
		{[]string{"b", "a"}, "combined", [][]string{{"a", "b"}}},
		{[]string{"a", "b"}, "per_tag", [][]string{{"a"}, {"b"}}},
		{[]string{"a"}, "per_tag", [][]string{{"a"}}},
		{[]string{}, "per_tag", [][]string{{}}},
		{[]string{"a", "b"}, "all_combinations", [][]string{{"a"}, {"a", "b"}, {"b"}}},
		{[]string{"a", "b"}, "shared", [][]string{{}}},
		{[]string{}, nil, [][]string{{}}},
		{[]string{"a", "b"}, []any{}, [][]string{{"a", "b"}}},
		{[]string{"x"}, [][]string{{"b"}, {"a"}}, [][]string{{"a"}, {"b"}}},
		{[]string{"x"}, [][]string{{}}, [][]string{{}}},
	}
	for _, c := range cases {
		var spec any
		if c.spec != nil {
			spec = js(c.spec)
		}
		if got := mustSig(t, c.tags, spec); !reflect.DeepEqual(got, c.want) {
			t.Errorf("tags %v spec %v: %v, want %v", c.tags, c.spec, got, c.want)
		}
	}
	for _, m := range allMemories() {
		dispatched := mustObs(t, m.tags, m.spec)
		expected := scopeSetOf(dispatched)
		if len(dispatched) == 0 {
			expected = sets(m.tags)
		}
		if got := effectivePassScopes(t, m); !reflect.DeepEqual(got, expected) {
			t.Errorf("signature of %v disagrees with the pass loop: %v vs %v", m, got, expected)
		}
	}
	a := mustSig(t, []string{"x"}, js([][]string{{"b", "a"}, {"c"}}))
	b := mustSig(t, []string{"y"}, js([][]string{{"c"}, {"a", "b"}}))
	if !reflect.DeepEqual(a, b) {
		t.Errorf("signature depends on scope order: %v vs %v", a, b)
	}
}

type stored struct {
	id   int
	tags []string
	spec any
}

func storedScope(m stored) ([]string, any) { return m.tags, m.spec }

func TestFairGroupSliceUpstream(t *testing.T) {
	var n int
	mem := func(tags []string, spec any) stored { n++; return stored{n, tags, spec} }
	keys := func(ms []stored) map[string]bool {
		out := map[string]bool{}
		for _, m := range ms {
			out[js(mustKey(t, m.tags, m.spec))] = true
		}
		return out
	}
	slice := func(ms []stored, limit, quota int) []stored {
		got, err := FairGroupSlice(ms, storedScope, limit, quota)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	var oldest []stored
	for range 20 {
		oldest = append(oldest, mem([]string{}, nil))
	}
	for _, name := range []string{"alice", "bob", "carol"} {
		oldest = append(oldest, mem([]string{"user:" + name}, nil))
	}
	taken := slice(oldest, 5, 2)
	untagged := 0
	for _, m := range taken {
		if len(m.tags) == 0 {
			untagged++
		}
	}
	if len(keys(taken)) != 4 || untagged != 2 {
		t.Errorf("one group took the round: %d groups, %d untagged", len(keys(taken)), untagged)
	}

	group := func(name string, k int) []stored {
		var out []stored
		for range k {
			out = append(out, mem([]string{"user:" + name}, nil))
		}
		return out
	}
	ids := func(ms []stored) []int {
		var out []int
		for _, m := range ms {
			out = append(out, m.id)
		}
		return out
	}
	only := func(taken, of []stored) []stored {
		var out []stored
		for _, m := range taken {
			if slices.ContainsFunc(of, func(o stored) bool { return o.id == m.id }) {
				out = append(out, m)
			}
		}
		return out
	}
	alice, bob := group("alice", 20), group("bob", 20)
	taken = slice(slices.Concat(alice, bob), 8, 2)
	if len(taken) != 8 || !slices.Equal(ids(only(taken, alice)), ids(alice[:4])) || !slices.Equal(ids(only(taken, bob)), ids(bob[:4])) {
		t.Errorf("a short round is topped up: %v", ids(taken))
	}

	alice, bob = group("alice", 20), group("bob", 20)
	carol := group("carol", 1)
	taken = slice(slices.Concat(alice, bob, carol), 8, 2)
	if len(only(taken, alice)) != 4 || len(only(taken, bob)) != 3 || len(only(taken, carol)) != 1 {
		t.Errorf("the top-up takes turns: %v", ids(taken))
	}

	oldest = nil
	for i := range 50 {
		oldest = append(oldest, mem([]string{fmt.Sprintf("user:%d", i)}, nil))
	}
	if taken := slice(oldest, 8, 2); len(taken) != 8 {
		t.Errorf("limit: took %d", len(taken))
	}

	first, second, own := mem([]string{"user:alice"}, "shared"), mem([]string{"user:bob"}, "shared"), mem([]string{"user:alice"}, nil)
	if taken := slice([]stored{first, second, own}, 2, 1); !slices.Equal(ids(taken), []int{first.id, own.id}) {
		t.Errorf("shared memories are one group: took %v", ids(taken))
	}
}
