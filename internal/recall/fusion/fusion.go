// Package fusion merges the ranked lists of the recall arms (RRF, interleave), caps them, and
// applies the per-strategy boosts before and after reranking.
package fusion

import (
	"cmp"
	"slices"
	"strconv"

	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

// DefaultK is the RRF constant recall fuses with.
const DefaultK = 60

var sourceNames = [...]string{"semantic", "bm25", "graph", "temporal"}

// sourceName names a result list by its position, not by what it holds.
func sourceName(i int) string {
	if i < len(sourceNames) {
		return sourceNames[i]
	}
	return "source_" + strconv.Itoa(i)
}

// CapPerSource keeps the first cap results of one arm; cap <= 0 or a list within the cap comes
// back as the same slice.
func CapPerSource(results []*recall.RetrievalResult, cap int) []*recall.RetrievalResult {
	if cap <= 0 || len(results) <= cap {
		return results
	}
	return results[:cap:cap]
}

type accum struct {
	ids        []string
	retrievals map[string]*recall.RetrievalResult
	ranks      map[string]*recall.SourceRanks
	arms       map[string]*recall.ArmScores
}

func collect(lists [][]*recall.RetrievalResult) *accum {
	a := &accum{
		retrievals: map[string]*recall.RetrievalResult{},
		ranks:      map[string]*recall.SourceRanks{},
		arms:       map[string]*recall.ArmScores{},
	}
	for i, results := range lists {
		name := sourceName(i)
		for j, r := range results {
			rank := j + 1
			id := r.ID
			if kept, ok := a.retrievals[id]; ok {
				a.retrievals[id] = mergeRetrieval(kept, r)
			} else {
				a.ids = append(a.ids, id)
				a.retrievals[id] = r
				a.ranks[id] = &recall.SourceRanks{}
				a.arms[id] = &recall.ArmScores{}
			}
			a.ranks[id].Set(name+"_rank", rank)
			arm := a.arms[id]
			switch {
			case name == "semantic" && r.Similarity != nil:
				v := *r.Similarity
				arm.Semantic = &v
			case name == "bm25" && r.BM25Score != nil:
				v := *r.BM25Score
				arm.Keyword = &v
			}
		}
	}
	return a
}

// mergeRetrieval fills the fields kept lacks from another arm's row of the same document, first
// non-nil winning; it returns a copy and never changes either row.
func mergeRetrieval(kept, other *recall.RetrievalResult) *recall.RetrievalResult {
	m := *kept
	changed := false
	changed = fillPtr(&m.Context, other.Context) || changed
	changed = fillPtr(&m.EventDate, other.EventDate) || changed
	changed = fillPtr(&m.OccurredStart, other.OccurredStart) || changed
	changed = fillPtr(&m.OccurredEnd, other.OccurredEnd) || changed
	changed = fillPtr(&m.MentionedAt, other.MentionedAt) || changed
	changed = fillPtr(&m.DocumentID, other.DocumentID) || changed
	changed = fillPtr(&m.ChunkID, other.ChunkID) || changed
	changed = fillSlice(&m.Tags, other.Tags) || changed
	if m.Metadata == nil && m.OtherMetadata == nil && (other.Metadata != nil || other.OtherMetadata != nil) {
		m.Metadata, m.OtherMetadata, changed = other.Metadata, other.OtherMetadata, true
	}
	changed = fillPtr(&m.ProofCount, other.ProofCount) || changed
	changed = fillSlice(&m.EntityIDs, other.EntityIDs) || changed
	changed = fillSlice(&m.SourceMemoryIDs, other.SourceMemoryIDs) || changed
	changed = fillSlice(&m.AttachmentIDs, other.AttachmentIDs) || changed
	changed = fillPtr(&m.Similarity, other.Similarity) || changed
	changed = fillPtr(&m.BM25Score, other.BM25Score) || changed
	changed = fillPtr(&m.Activation, other.Activation) || changed
	changed = fillPtr(&m.TemporalScore, other.TemporalScore) || changed
	changed = fillPtr(&m.TemporalProximity, other.TemporalProximity) || changed
	if !changed {
		return kept
	}
	return &m
}

func fillPtr[T any](dst **T, src *T) bool {
	if *dst != nil || src == nil {
		return false
	}
	*dst = src
	return true
}

func fillSlice[T any](dst *[]T, src []T) bool {
	if *dst != nil || src == nil {
		return false
	}
	*dst = src
	return true
}

func (a *accum) candidate(id string, score float64, rank int) *recall.MergedCandidate {
	return &recall.MergedCandidate{
		Retrieval:   a.retrievals[id],
		RRFScore:    score,
		RRFRank:     rank,
		SourceRanks: *a.ranks[id],
		ArmScores:   *a.arms[id],
	}
}

// ReciprocalRankFusion sums 1/(k+rank) over the lists in list order and orders documents by that
// sum, descending, ties in first-seen order. Each document's row carries every arm's fields.
func ReciprocalRankFusion(lists [][]*recall.RetrievalResult, k int) []*recall.MergedCandidate {
	scores := map[string]float64{}
	for _, results := range lists {
		for j, r := range results {
			scores[r.ID] += 1.0 / float64(k+j+1)
		}
	}
	a := collect(lists)
	order := slices.Clone(a.ids)
	slices.SortStableFunc(order, func(x, y string) int { return cmp.Compare(scores[y], scores[x]) })
	out := make([]*recall.MergedCandidate, len(order))
	for i, id := range order {
		out[i] = a.candidate(id, scores[id], i+1)
	}
	return out
}

// InterleaveFusion takes every list's first result, then every list's second, and so on in list
// order, skipping documents already placed; rrf_score is n - position.
func InterleaveFusion(lists [][]*recall.RetrievalResult) []*recall.MergedCandidate {
	a := collect(lists)
	maxLen := 0
	for _, results := range lists {
		maxLen = max(maxLen, len(results))
	}
	var order []string
	seen := map[string]bool{}
	for r := range maxLen {
		for _, results := range lists {
			if r < len(results) && !seen[results[r].ID] {
				seen[results[r].ID] = true
				order = append(order, results[r].ID)
			}
		}
	}
	n := len(order)
	out := make([]*recall.MergedCandidate, n)
	for pos, id := range order {
		out[pos] = a.candidate(id, float64(n-pos), pos+1)
	}
	return out
}
