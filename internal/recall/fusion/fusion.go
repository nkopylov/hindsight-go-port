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

// collect merges the lists into one candidate per document, in first-seen order.
func collect(lists [][]*recall.RetrievalResult) ([]*recall.MergedCandidate, map[string]*recall.MergedCandidate) {
	n := 0
	for _, results := range lists {
		n += len(results)
	}
	order := make([]*recall.MergedCandidate, 0, n)
	places := make([]recall.MergedCandidate, n)
	byID := make(map[string]*recall.MergedCandidate, n)
	for i, results := range lists {
		name := sourceName(i)
		key := name + "_rank"
		for j, r := range results {
			c, ok := byID[r.ID]
			if ok {
				c.Retrieval = mergeRetrieval(c.Retrieval, r)
			} else {
				c = &places[len(order)]
				c.Retrieval = r
				byID[r.ID] = c
				order = append(order, c)
			}
			c.SourceRanks.Set(key, j+1)
			switch {
			case name == "semantic" && r.Similarity != nil:
				v := *r.Similarity
				c.ArmScores.Semantic = &v
			case name == "bm25" && r.BM25Score != nil:
				v := *r.BM25Score
				c.ArmScores.Keyword = &v
			}
		}
	}
	return order, byID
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

// ReciprocalRankFusion sums 1/(k+rank) over the lists in list order and orders documents by that
// sum, descending, ties in first-seen order. Each document's row carries every arm's fields.
func ReciprocalRankFusion(lists [][]*recall.RetrievalResult, k int) []*recall.MergedCandidate {
	out, byID := collect(lists)
	for _, results := range lists {
		for j, r := range results {
			byID[r.ID].RRFScore += 1.0 / float64(k+j+1)
		}
	}
	slices.SortStableFunc(out, func(x, y *recall.MergedCandidate) int { return cmp.Compare(y.RRFScore, x.RRFScore) })
	for i, c := range out {
		c.RRFRank = i + 1
	}
	return out
}

// InterleaveFusion takes every list's first result, then every list's second, and so on in list
// order, skipping documents already placed; rrf_score is n - position.
func InterleaveFusion(lists [][]*recall.RetrievalResult) []*recall.MergedCandidate {
	found, byID := collect(lists)
	maxLen := 0
	for _, results := range lists {
		maxLen = max(maxLen, len(results))
	}
	n := len(found)
	out := make([]*recall.MergedCandidate, 0, n)
	for r := range maxLen {
		for _, results := range lists {
			if r >= len(results) {
				continue
			}
			if c := byID[results[r].ID]; c.RRFRank == 0 {
				c.RRFScore = float64(n - len(out))
				out = append(out, c)
				c.RRFRank = len(out)
			}
		}
	}
	return out
}
