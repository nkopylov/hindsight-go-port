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
	entity := map[string]float64{}
	semantic := map[string]float64{}
	causal := map[string]float64{}
	rows := map[string]*RetrievalResult{}
	for _, r := range e.Entity {
		entity[r.Result.ID] = math.Tanh(r.Score * 0.5)
		rows[r.Result.ID] = r.Result
	}
	best := func(scores map[string]float64, rs []ExpansionRow) {
		for _, r := range rs {
			id := r.Result.ID
			cur := scores[id]
			if r.Score > cur {
				cur = r.Score
			}
			scores[id] = cur
			if _, ok := rows[id]; !ok {
				rows[id] = r.Result
			}
		}
	}
	best(semantic, e.Semantic)
	best(causal, e.Causal)

	ids := make([]*RetrievalResult, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r)
	}
	slices.SortStableFunc(ids, CompareTieKey)
	score := make(map[string]float64, len(ids))
	for _, r := range ids {
		score[r.ID] = entity[r.ID] + semantic[r.ID] + causal[r.ID]
	}
	slices.SortStableFunc(ids, func(a, b *RetrievalResult) int { return cmp.Compare(score[b.ID], score[a.ID]) })
	if budget < 0 {
		budget = max(len(ids)+budget, 0)
	}
	ids = ids[:min(budget, len(ids))]

	results := make([]*RetrievalResult, len(ids))
	for i, r := range ids {
		out := *r
		s := score[r.ID]
		out.Activation = &s
		results[i] = &out
	}
	results, err := tags.FilterByTags(results, tagsOf, f.Tags, f.TagsMatch)
	if err != nil {
		return nil, err
	}
	return tags.FilterByGroups(results, tagsOf, f.TagGroups), nil
}

func tagsOf(r *RetrievalResult) []string { return r.Tags }
