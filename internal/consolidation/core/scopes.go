// Package core holds the pure parts of consolidation: observation scope resolution and batch
// keys, strategy parsing and matching, temporal aggregation, the earlier-state notes and the
// translation of a model answer into create/update/delete actions.
//
// Values decoded from JSON (observation_scopes specs, strategy configs) use the internal/pyjson
// shapes: nil, bool, string, int64, *big.Int, float64, []any, *pyjson.OrderedMap. A Python
// exception comes back as *pyval.Exception with its class.
package core

import (
	"slices"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/obscopes"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

func typeError(msg string) error { return &pyval.Exception{Class: "TypeError", Msg: msg} }

// fnmatch is fnmatchcase; an invalid set raises re.error ("error").
func fnmatch(name, pat string) (bool, error) {
	ok, err := obscopes.FnmatchCase(name, pat)
	if err != nil {
		return false, &pyval.Exception{Class: "error", Msg: err.Error()}
	}
	return ok, nil
}

// ParseObservationScopes is a memory's observation_scopes value as consolidation reads it: a
// string is decoded as JSON when it is JSON, else kept as the bare mode it names.
func ParseObservationScopes(raw any) any {
	s, ok := raw.(string)
	if !ok {
		return raw
	}
	v, err := pyjson.LoadsString(s)
	if err != nil {
		return raw
	}
	return v
}

// explicitScopes is an explicit scope spec iterated element by element: scopes, each a sequence
// of tag strings (a string scope yields its characters).
func explicitScopes(spec any) ([][]string, error) {
	outer, err := pyval.Iter(spec)
	if err != nil {
		return nil, err
	}
	out := make([][]string, len(outer))
	for i, scope := range outer {
		entries, err := pyval.Iter(scope)
		if err != nil {
			return nil, err
		}
		tags := make([]string, len(entries))
		for k, e := range entries {
			s, ok := e.(string)
			if !ok {
				return nil, typeError("argument of type '" + pyval.TypeName(e) + "' is not iterable")
			}
			tags[k] = s
		}
		out[i] = tags
	}
	return out, nil
}

// ExpandScopeGlobs replaces every entry containing '*' by the tags it matches (fnmatchcase); a
// scope whose globs matched nothing is dropped, a scope without globs is kept as written. The
// result is never nil.
func ExpandScopeGlobs(scopes [][]string, tags []string) ([][]string, error) {
	out := [][]string{}
	for _, scope := range scopes {
		if !slices.ContainsFunc(scope, func(e string) bool { return strings.Contains(e, "*") }) {
			out = append(out, scope)
			continue
		}
		set := map[string]bool{}
		for _, e := range scope {
			if !strings.Contains(e, "*") {
				set[e] = true
			}
		}
		for _, e := range scope {
			if !strings.Contains(e, "*") {
				continue
			}
			for _, t := range tags {
				ok, err := fnmatch(t, e)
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

// combinations is every combination of tags of every size from 1 up, in itertools order.
func combinations(tags []string) [][]string {
	var out [][]string
	n := len(tags)
	for r := 1; r <= n; r++ {
		idx := make([]int, r)
		for i := range idx {
			idx[i] = i
		}
		for {
			c := make([]string, r)
			for i, k := range idx {
				c[i] = tags[k]
			}
			out = append(out, c)
			i := r - 1
			for i >= 0 && idx[i] == i+n-r {
				i--
			}
			if i < 0 {
				break
			}
			idx[i]++
			for j := i + 1; j < r; j++ {
				idx[j] = idx[j-1] + 1
			}
		}
	}
	return out
}

// ResolveObsTagsList is the list of scopes a memory consolidates into, one pass each; nil is the
// default combined pass over the memory's own tags. An explicit spec whose scopes all dropped
// resolves to an empty, non-nil list.
func ResolveObsTagsList(tags []string, spec any) ([][]string, error) {
	parsed := ParseObservationScopes(spec)
	switch parsed {
	case "per_tag":
		if len(tags) == 0 {
			return nil, nil
		}
		out := make([][]string, len(tags))
		for i, t := range tags {
			out[i] = []string{t}
		}
		return out, nil
	case "all_combinations":
		if len(tags) == 0 {
			return nil, nil
		}
		return combinations(tags), nil
	case "shared":
		return [][]string{{}}, nil
	case "combined", nil:
		return nil, nil
	}
	scopes, err := explicitScopes(parsed)
	if err != nil {
		return nil, err
	}
	return ExpandScopeGlobs(scopes, tags)
}

// scopeSet is a scope as a frozenset: its distinct tags, sorted.
func scopeSet(tags []string) []string {
	s := slices.Clone(tags)
	if s == nil {
		s = []string{}
	}
	slices.Sort(s)
	return slices.Compact(s)
}

// ResolveWriteScopes is the scopes, each as a sorted set of tags, a memory writes observations
// to: the scopes its group locks.
func ResolveWriteScopes(tags []string, spec any) ([][]string, error) {
	parsed := ParseObservationScopes(spec)
	switch parsed {
	case "per_tag":
		if len(tags) == 0 {
			return [][]string{{}}, nil
		}
		out := make([][]string, len(tags))
		for i, t := range tags {
			out[i] = []string{t}
		}
		return out, nil
	case "all_combinations":
		if len(tags) == 0 {
			return [][]string{{}}, nil
		}
		combos := combinations(tags)
		for i, c := range combos {
			combos[i] = scopeSet(c)
		}
		return combos, nil
	case "shared":
		return [][]string{{}}, nil
	case "combined", nil:
		return [][]string{scopeSet(tags)}, nil
	}
	scopes, err := explicitScopes(parsed)
	if err != nil {
		return nil, err
	}
	expanded, err := ExpandScopeGlobs(scopes, tags)
	if err != nil {
		return nil, err
	}
	if len(expanded) == 0 {
		return [][]string{scopeSet(tags)}, nil
	}
	for i, s := range expanded {
		expanded[i] = scopeSet(s)
	}
	return expanded, nil
}

func sortedCopy(tags []string) []string {
	s := slices.Clone(tags)
	if s == nil {
		s = []string{}
	}
	slices.Sort(s)
	return s
}

// BatchScopeSignature is the sorted list of sorted scopes the pass loop writes for a memory; two
// memories may share an LLM call only when their signatures are equal.
func BatchScopeSignature(tags []string, spec any) ([][]string, error) {
	resolved, err := ResolveObsTagsList(tags, spec)
	if err != nil {
		return nil, err
	}
	if len(resolved) == 0 {
		return [][]string{sortedCopy(tags)}, nil
	}
	out := make([][]string, len(resolved))
	for i, s := range resolved {
		out[i] = sortedCopy(s)
	}
	slices.SortFunc(out, slices.Compare)
	return out, nil
}

// BatchKey is the key that decides which memories may share an LLM batch: "combined" plus the
// sorted tags, "scope" plus the one resolved scope, or "fanout" plus every resolved scope.
func BatchKey(tags []string, spec any) ([]string, error) {
	resolved, err := ResolveObsTagsList(tags, spec)
	if err != nil {
		return nil, err
	}
	switch len(resolved) {
	case 0:
		return append([]string{"combined"}, sortedCopy(tags)...), nil
	case 1:
		return append([]string{"scope"}, sortedCopy(resolved[0])...), nil
	}
	joined := make([]string, len(resolved))
	for i, s := range resolved {
		joined[i] = strings.Join(sortedCopy(s), "\x1f")
	}
	slices.Sort(joined)
	return append([]string{"fanout"}, joined...), nil
}

// ScopeSortKey is the total order scope locks are taken in: the scope's distinct tags, sorted;
// compare two keys with slices.Compare.
func ScopeSortKey(scope []string) []string { return scopeSet(scope) }

func keyString(key []string) string {
	q := make([]string, len(key))
	for i, k := range key {
		q[i] = strconv.Quote(k)
	}
	return strings.Join(q, ",")
}

// FairGroupSlice takes oldest-first memories (already in that order) up to limit, at most quota
// per batch key; a round still short is topped up from the skipped memories, one per key in
// turn. scope returns a memory's tags and observation_scopes value.
func FairGroupSlice[M any](memories []M, scope func(M) ([]string, any), limit, quota int) ([]M, error) {
	var taken []M
	seen := map[string]int{}
	var order []string
	skipped := map[string][]M{}
	for _, m := range memories {
		tags, spec := scope(m)
		key, err := BatchKey(tags, spec)
		if err != nil {
			return nil, err
		}
		k := keyString(key)
		if seen[k] >= quota {
			if _, ok := skipped[k]; !ok {
				order = append(order, k)
			}
			skipped[k] = append(skipped[k], m)
			continue
		}
		seen[k]++
		taken = append(taken, m)
		if len(taken) >= limit {
			return taken, nil
		}
	}
	for len(order) > 0 && len(taken) < limit {
		var next []string
		for i, k := range order {
			taken = append(taken, skipped[k][0])
			if skipped[k] = skipped[k][1:]; len(skipped[k]) > 0 {
				next = append(next, k)
			}
			if len(taken) >= limit {
				next = append(next, order[i+1:]...)
				break
			}
		}
		order = next
	}
	return taken, nil
}
