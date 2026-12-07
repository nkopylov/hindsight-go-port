// Package obscopes resolves a memory's observation_scopes spec against its tags into the set of
// observation scopes consolidation writes to, and carries tag renames into explicit specs.
//
// Scope values are decoded JSON: nil, a mode string ("per_tag", "all_combinations", "shared",
// "combined"), or a list of tag lists.
package obscopes

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// iterStrings is v iterated as a sequence of strings: a list's elements, or a string's characters.
func iterStrings(v any) ([]string, error) {
	switch x := v.(type) {
	case string:
		out := make([]string, 0, len(x))
		for _, r := range x {
			out = append(out, string(r))
		}
		return out, nil
	case []any:
		out := make([]string, len(x))
		for i, e := range x {
			s, ok := e.(string)
			if !ok {
				return nil, fmt.Errorf("observation scope entry %v is not a string", e)
			}
			out[i] = s
		}
		return out, nil
	case []string:
		return x, nil
	}
	return nil, fmt.Errorf("observation scopes value %v is not a string or a list", v)
}

func iterScopes(v any) ([][]string, error) {
	switch x := v.(type) {
	case [][]string:
		return x, nil
	case string:
		chars, err := iterStrings(x)
		if err != nil {
			return nil, err
		}
		out := make([][]string, len(chars))
		for i, c := range chars {
			out[i] = []string{c}
		}
		return out, nil
	case []any:
		out := make([][]string, len(x))
		for i, e := range x {
			s, err := iterStrings(e)
			if err != nil {
				return nil, err
			}
			out[i] = s
		}
		return out, nil
	}
	return nil, fmt.Errorf("observation scopes value %v is not a string or a list", v)
}

// ExpandScopeGlobs replaces each '*' entry of an explicit scope list by the tags it matches; a
// scope whose globs matched nothing is dropped, a scope without globs is kept as written.
func ExpandScopeGlobs(scopes [][]string, tags []string) ([][]string, error) {
	var out [][]string
	for _, scope := range scopes {
		if !slices.ContainsFunc(scope, func(e string) bool { return strings.Contains(e, "*") }) {
			out = append(out, scope)
			continue
		}
		set := map[string]bool{}
		for _, e := range scope {
			if !strings.Contains(e, "*") {
				set[e] = true
				continue
			}
			for _, t := range tags {
				ok, err := FnmatchCase(t, e)
				if err != nil {
					return nil, err
				}
				if ok {
					set[t] = true
				}
			}
		}
		if len(set) > 0 {
			expanded := make([]string, 0, len(set))
			for t := range set {
				expanded = append(expanded, t)
			}
			slices.Sort(expanded)
			out = append(out, expanded)
		}
	}
	return out, nil
}

// scopeKey is a scope as a set: its distinct tags, sorted and joined.
func scopeKey(tags []string) string {
	s := slices.Clone(tags)
	slices.Sort(s)
	return strings.Join(slices.Compact(s), "\x00")
}

// ResolveWriteScopes is the set of scopes (each a set of tags, as scopeKey) a memory with these
// tags and observation_scopes writes observations to.
func ResolveWriteScopes(tags []string, scopes any) (map[string]bool, error) {
	out := map[string]bool{}
	switch scopes {
	case "per_tag":
		if len(tags) == 0 {
			out[""] = true
		}
		for _, t := range tags {
			out[scopeKey([]string{t})] = true
		}
		return out, nil
	case "all_combinations":
		if len(tags) == 0 {
			out[""] = true
			return out, nil
		}
		if len(tags) > 24 {
			return nil, fmt.Errorf("all_combinations over %d tags", len(tags))
		}
		for mask := 1; mask < 1<<len(tags); mask++ {
			var c []string
			for i, t := range tags {
				if mask&(1<<i) != 0 {
					c = append(c, t)
				}
			}
			out[scopeKey(c)] = true
		}
		return out, nil
	case "shared":
		out[""] = true
		return out, nil
	case "combined", nil:
		out[scopeKey(tags)] = true
		return out, nil
	}
	list, err := iterScopes(scopes)
	if err != nil {
		return nil, err
	}
	expanded, err := ExpandScopeGlobs(list, tags)
	if err != nil {
		return nil, err
	}
	if len(expanded) == 0 {
		out[scopeKey(tags)] = true
	}
	for _, s := range expanded {
		out[scopeKey(s)] = true
	}
	return out, nil
}

// WriteScopesChanged reports whether relabelling a memory moves it to a different set of
// observation scopes.
func WriteScopesChanged(oldTags []string, oldScopes any, newTags []string, newScopes any) (bool, error) {
	a, err := ResolveWriteScopes(oldTags, oldScopes)
	if err != nil {
		return false, err
	}
	b, err := ResolveWriteScopes(newTags, newScopes)
	if err != nil {
		return false, err
	}
	return !reflect.DeepEqual(a, b), nil
}

// Renamed carries a single-tag rename (exactly one tag removed and one added) into an explicit
// scope list; any other spec or retag comes back unchanged. oldTags nil means unknown.
func Renamed(scopes any, oldTags []string, newTags []string) (any, error) {
	list, ok := scopes.([]any)
	if !ok || oldTags == nil {
		return scopes, nil
	}
	removed := setMinus(oldTags, newTags)
	added := setMinus(newTags, oldTags)
	if len(removed) != 1 || len(added) != 1 {
		return scopes, nil
	}
	out := make([]any, len(list))
	for i, scope := range list {
		entries, err := iterStrings(scope)
		if err != nil {
			return nil, err
		}
		renamed := make([]any, len(entries))
		for k, t := range entries {
			if t == removed[0] {
				t = added[0]
			}
			renamed[k] = t
		}
		out[i] = renamed
	}
	return out, nil
}

func setMinus(a, b []string) []string {
	var out []string
	for _, x := range a {
		if !slices.Contains(b, x) && !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// Equal is equality of two decoded scope values.
func Equal(a, b any) bool { return reflect.DeepEqual(normalize(a), normalize(b)) }

func normalize(v any) any {
	switch x := v.(type) {
	case [][]string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = normalize(s)
		}
		return out
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = normalize(e)
		}
		return out
	}
	return v
}
