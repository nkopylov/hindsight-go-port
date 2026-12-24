package recall

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func isoOrEmpty(t *time.Time) string {
	if t == nil {
		return ""
	}
	return pyfmt.Isoformat(*t)
}

// CompareTieKey orders results by the RP-3c content key: text, fact type, occurred_start,
// mentioned_at, sorted tags, chunk id, id.
func CompareTieKey(a, b *RetrievalResult) int {
	if c := cmp.Or(strings.Compare(a.Text, b.Text), strings.Compare(a.FactType, b.FactType)); c != 0 {
		return c
	}
	if c := strings.Compare(isoOrEmpty(a.OccurredStart), isoOrEmpty(b.OccurredStart)); c != 0 {
		return c
	}
	if c := strings.Compare(isoOrEmpty(a.MentionedAt), isoOrEmpty(b.MentionedAt)); c != 0 {
		return c
	}
	return cmp.Or(
		slices.Compare(slices.Sorted(slices.Values(a.Tags)), slices.Sorted(slices.Values(b.Tags))),
		strings.Compare(deref(a.ChunkID), deref(b.ChunkID)),
		strings.Compare(a.ID, b.ID),
	)
}

// OrderSeedIDs keeps the first seed of each id and lists the ids in tie-key order.
func OrderSeedIDs(seeds []*RetrievalResult) []string {
	seen := make(map[string]bool, len(seeds))
	uniq := make([]*RetrievalResult, 0, len(seeds))
	for _, s := range seeds {
		if !seen[s.ID] {
			seen[s.ID] = true
			uniq = append(uniq, s)
		}
	}
	slices.SortStableFunc(uniq, CompareTieKey)
	ids := make([]string, len(uniq))
	for i, s := range uniq {
		ids[i] = s.ID
	}
	return ids
}

// ExpansionRow is one link-expansion row: the unit and the score of its signal.
type ExpansionRow struct {
	Result *RetrievalResult
	Score  float64
}

// Expansion is one link expansion's rows split by signal, each in SQL row order.
type Expansion struct {
	Entity   []ExpansionRow
	Semantic []ExpansionRow
	Causal   []ExpansionRow
}

// MergeGraph scores each expanded unit tanh(0.5·entity count) + best semantic weight + best
// causal weight, lists the units in tie-key order, stable-sorts them by score descending, keeps
// budget of them with the score as activation and applies the tag filters.
func MergeGraph(e Expansion, budget int, f Filter) ([]*RetrievalResult, error) {
	type node struct {
		row                             *RetrievalResult
		entity, semantic, causal, score float64
	}
	n := len(e.Entity) + len(e.Semantic) + len(e.Causal)
	byID := make(map[string]*node, n)
	nodes := make([]*node, 0, n)
	places := make([]node, n)
	find := func(r *RetrievalResult) *node {
		x, ok := byID[r.ID]
		if !ok {
			x = &places[len(nodes)]
			x.row = r
			byID[r.ID] = x
			nodes = append(nodes, x)
		}
		return x
	}
	for _, r := range e.Entity {
		x := find(r.Result)
		x.row, x.entity = r.Result, math.Tanh(r.Score*0.5)
	}
	for _, r := range e.Semantic {
		if x := find(r.Result); r.Score > x.semantic {
			x.semantic = r.Score
		}
	}
	for _, r := range e.Causal {
		if x := find(r.Result); r.Score > x.causal {
			x.causal = r.Score
		}
	}
	for _, x := range nodes {
		x.score = x.entity + x.semantic + x.causal
	}
	slices.SortFunc(nodes, func(a, b *node) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		return CompareTieKey(a.row, b.row)
	})
	if budget < 0 {
		budget = max(len(nodes)+budget, 0)
	}
	nodes = nodes[:min(budget, len(nodes))]

	results := make([]*RetrievalResult, len(nodes))
	copies := make([]RetrievalResult, len(nodes))
	for i, x := range nodes {
		copies[i] = *x.row
		copies[i].Activation = &x.score
		results[i] = &copies[i]
	}
	results, err := tags.FilterByTags(results, tagsOf, f.Tags, f.TagsMatch)
	if err != nil {
		return nil, err
	}
	return tags.FilterByGroups(results, tagsOf, f.TagGroups), nil
}

func tagsOf(r *RetrievalResult) []string { return r.Tags }
