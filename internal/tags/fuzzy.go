package tags

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

const (
	// MinSimilarity is the trigram similarity at or above which a token resolves to a tag.
	MinSimilarity = 0.45
	// MaxVocabulary is the most distinct tags a bank may hold for fuzzy resolution.
	MaxVocabulary = 5000
	// MaxExactCombinations caps the branches one fuzzy exact leaf may expand into.
	MaxExactCombinations = 32
)

// ResolutionError is a fuzzy leaf that cannot be resolved; callers answer it with 422.
type ResolutionError struct{ Msg string }

func (e *ResolutionError) Error() string { return e.Msg }

// Trigrams is a pg_trgm trigram set.
type Trigrams map[string]struct{}

// Sorted lists the trigrams in code point order.
func (t Trigrams) Sorted() []string {
	out := make([]string, 0, len(t))
	for k := range t {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func isTrigramWord(r rune) bool { return r != '_' && pyre.IsWord(r) }

// TrigramSet is the trigrams pg_trgm takes from text: lowercase, words of letters and digits,
// each padded with two leading blanks and one trailing.
func TrigramSet(text string) Trigrams {
	out := Trigrams{}
	for _, word := range strings.FieldsFunc(pyfmt.Lower(text), func(r rune) bool { return !isTrigramWord(r) }) {
		padded := []rune("  " + word + " ")
		for i := 0; i+3 <= len(padded); i++ {
			out[string(padded[i:i+3])] = struct{}{}
		}
	}
	return out
}

// TrigramSetSimilarity is the Jaccard index of two trigram sets; 0 when both are empty.
func TrigramSetSimilarity(a, b Trigrams) float64 {
	inter := 0
	for k := range a {
		if _, ok := b[k]; ok {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

// TrigramSimilarity is pg_trgm similarity(a, b).
func TrigramSimilarity(a, b string) float64 {
	return TrigramSetSimilarity(TrigramSet(a), TrigramSet(b))
}

func normalizeTag(v string) string { return pyfmt.CaseFold(pyfmt.Strip(v)) }

func splitNamespace(tag string) (string, string) {
	ns, value, ok := strings.Cut(tag, ":")
	if !ok {
		return "", tag
	}
	return ns, value
}

// ExpandToken is the tags token matches in vocabulary: its case-insensitive equals if any, else
// the same-namespace tags at MinSimilarity or above, most similar first (ties in vocabulary
// order), else the token itself.
func ExpandToken(token string, vocabulary []string) []string {
	normalized := normalizeTag(token)
	var exact []string
	for _, tag := range vocabulary {
		if normalizeTag(tag) == normalized {
			exact = append(exact, tag)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	tokenNS, tokenValue := splitNamespace(normalized)
	tokenSet := TrigramSet(tokenValue)
	type scored struct {
		tag   string
		score float64
	}
	var candidates []scored
	for _, tag := range vocabulary {
		ns, value := splitNamespace(normalizeTag(tag))
		if ns == tokenNS {
			candidates = append(candidates, scored{tag, TrigramSetSimilarity(tokenSet, TrigramSet(value))})
		}
	}
	slices.SortStableFunc(candidates, func(a, b scored) int {
		switch {
		case a.score > b.score:
			return -1
		case a.score < b.score:
			return 1
		}
		return 0
	})
	var matches []string
	for _, c := range candidates {
		if c.score >= MinSimilarity {
			matches = append(matches, c.tag)
		}
	}
	if len(matches) == 0 {
		return []string{token}
	}
	return matches
}

func leaf(tags []string, match Match) Group {
	return Group{Kind: Leaf, Tags: tags, Match: match, Resolve: ResolveExact}
}

func resolveLeaf(g Group, vocabulary []string) (Group, error) {
	if len(g.Tags) == 0 {
		return leaf([]string{}, g.Match), nil
	}
	expanded := make([][]string, len(g.Tags))
	for i, tok := range g.Tags {
		expanded[i] = ExpandToken(tok, vocabulary)
	}
	switch g.Match {
	case Any, AnyStrict:
		union := []string{}
		for _, tags := range expanded {
			for _, tag := range tags {
				if !slices.Contains(union, tag) {
					union = append(union, tag)
				}
			}
		}
		return leaf(union, g.Match), nil
	case All, AllStrict:
		inner := AnyStrict
		if g.Match == All {
			inner = Any
		}
		conjuncts := make([]Group, len(expanded))
		for i, tags := range expanded {
			conjuncts[i] = leaf(tags, inner)
		}
		if len(conjuncts) == 1 {
			return conjuncts[0], nil
		}
		return Group{Kind: And, Filters: conjuncts}, nil
	}
	branches := 1
	for _, tags := range expanded {
		branches *= len(tags)
		if branches > MaxExactCombinations {
			break
		}
	}
	if branches > MaxExactCombinations {
		return Group{}, &ResolutionError{Msg: fmt.Sprintf("Fuzzy resolution of an 'exact' tag filter expands to %s "+
			"candidate scopes, above the ceiling of %d. Narrow the tags, or use resolve='exact'.",
			product(expanded), MaxExactCombinations)}
	}
	var combinations [][]string
	for _, combo := range cartesian(expanded) {
		distinct := []string{}
		for _, tag := range combo {
			if !slices.Contains(distinct, tag) {
				distinct = append(distinct, tag)
			}
		}
		if len(distinct) != len(combo) {
			continue
		}
		if !slices.ContainsFunc(combinations, func(c []string) bool { return slices.Equal(c, distinct) }) {
			combinations = append(combinations, distinct)
		}
	}
	switch len(combinations) {
	case 0:
		return leaf(slices.Clone(g.Tags), Exact), nil
	case 1:
		return leaf(combinations[0], Exact), nil
	}
	branchesOut := make([]Group, len(combinations))
	for i, c := range combinations {
		branchesOut[i] = leaf(c, Exact)
	}
	return Group{Kind: Or, Filters: branchesOut}, nil
}

// product is the branch count as Python's arbitrary-precision math.prod prints it.
func product(expanded [][]string) string {
	n := []uint64{1}
	for _, tags := range expanded {
		carry := uint64(0)
		for i := range n {
			v := n[i]*uint64(len(tags)) + carry
			n[i], carry = v%1e9, v/1e9
		}
		for carry > 0 {
			n = append(n, carry%1e9)
			carry /= 1e9
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d", n[len(n)-1])
	for i := len(n) - 2; i >= 0; i-- {
		fmt.Fprintf(&b, "%09d", n[i])
	}
	return b.String()
}

func cartesian(lists [][]string) [][]string {
	out := [][]string{{}}
	for _, l := range lists {
		next := make([][]string, 0, len(out)*len(l))
		for _, prefix := range out {
			for _, v := range l {
				next = append(next, append(slices.Clone(prefix), v))
			}
		}
		out = next
	}
	return out
}

func resolveGroup(g Group, vocabulary []string) (Group, error) {
	switch g.Kind {
	case Leaf:
		if g.Resolve == ResolveExact {
			return g, nil
		}
		return resolveLeaf(g, vocabulary)
	case And, Or:
		children := make([]Group, len(g.Filters))
		for i, c := range g.Filters {
			r, err := resolveGroup(c, vocabulary)
			if err != nil {
				return Group{}, err
			}
			children[i] = r
		}
		return Group{Kind: g.Kind, Filters: children}, nil
	case Not:
		r, err := resolveGroup(*g.Filter, vocabulary)
		if err != nil {
			return Group{}, err
		}
		return Group{Kind: Not, Filter: &r}, nil
	}
	return g, nil
}

// NeedsResolution reports whether any leaf asks for fuzzy matching.
func NeedsResolution(groups []Group) bool {
	var walk func(g Group) bool
	walk = func(g Group) bool {
		switch g.Kind {
		case Leaf:
			return g.Resolve != ResolveExact
		case And, Or:
			return slices.ContainsFunc(g.Filters, walk)
		case Not:
			return walk(*g.Filter)
		}
		return false
	}
	return slices.ContainsFunc(groups, walk)
}

// ResolveGroups rewrites groups into exact leaves only, against the bank's tag vocabulary.
func ResolveGroups(groups []Group, vocabulary []string) ([]Group, error) {
	out := make([]Group, len(groups))
	for i, g := range groups {
		r, err := resolveGroup(g, vocabulary)
		if err != nil {
			return nil, err
		}
		out[i] = r
	}
	return out, nil
}
