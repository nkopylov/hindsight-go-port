package tags

type tagSet map[string]struct{}

func setOf(tags []string) tagSet {
	s := make(tagSet, len(tags))
	for _, t := range tags {
		s[t] = struct{}{}
	}
	return s
}

func (s tagSet) overlaps(tags []string) bool {
	for _, t := range tags {
		if _, ok := s[t]; ok {
			return true
		}
	}
	return false
}

func (s tagSet) subsetOf(other tagSet) bool {
	for t := range s {
		if _, ok := other[t]; !ok {
			return false
		}
	}
	return true
}

// rowMatches applies a mode to a tagged row; want is the filter's tag set.
func rowMatches(rowTags []string, want tagSet, match Match) bool {
	switch match {
	case Exact:
		row := setOf(rowTags)
		return len(row) == len(want) && row.subsetOf(want)
	case Any, AnyStrict:
		return want.overlaps(rowTags)
	}
	return want.subsetOf(setOf(rowTags))
}

// FilterByTags keeps the results whose tags pass tags/match, in order; tagsOf reads a result's
// tags (nil or empty is untagged). With no filter it returns results itself.
func FilterByTags[T any](results []T, tagsOf func(T) []string, tags []string, match Match) ([]T, error) {
	if match == Exact && len(tags) == 0 {
		out := []T{}
		for _, r := range results {
			if len(tagsOf(r)) == 0 {
				out = append(out, r)
			}
		}
		return out, nil
	}
	if len(tags) == 0 {
		return results, nil
	}
	sem, err := parseMatch(match)
	if err != nil {
		return nil, err
	}
	want := setOf(tags)
	out := []T{}
	for _, r := range results {
		rt := tagsOf(r)
		if len(rt) == 0 {
			if sem.includeUntagged {
				out = append(out, r)
			}
			continue
		}
		if rowMatches(rt, want, match) {
			out = append(out, r)
		}
	}
	return out, nil
}

// MatchGroup evaluates one tag group against a row's tags (nil or empty is untagged).
func MatchGroup(rowTags []string, g Group) bool {
	switch g.Kind {
	case Leaf:
		untagged := len(rowTags) == 0
		if g.Match == Exact && len(g.Tags) == 0 {
			return untagged
		}
		sem, _ := parseMatch(g.Match)
		if untagged {
			return sem.includeUntagged
		}
		return rowMatches(rowTags, setOf(g.Tags), g.Match)
	case And:
		for _, c := range g.Filters {
			if !MatchGroup(rowTags, c) {
				return false
			}
		}
		return true
	case Or:
		for _, c := range g.Filters {
			if MatchGroup(rowTags, c) {
				return true
			}
		}
		return false
	case Not:
		return !MatchGroup(rowTags, *g.Filter)
	}
	return true
}

// SatisfyGroups is whether a row's tags pass every top-level group (no groups passes).
func SatisfyGroups(rowTags []string, groups []Group) bool {
	for _, g := range groups {
		if !MatchGroup(rowTags, g) {
			return false
		}
	}
	return true
}

// FilterByGroups keeps the results whose tags pass every top-level group, in order. With no
// groups it returns results itself.
func FilterByGroups[T any](results []T, tagsOf func(T) []string, groups []Group) []T {
	if len(groups) == 0 {
		return results
	}
	out := []T{}
	for _, r := range results {
		if SatisfyGroups(tagsOf(r), groups) {
			out = append(out, r)
		}
	}
	return out
}
