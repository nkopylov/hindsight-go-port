package kbstore

import (
	"cmp"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
)

// The float64 conversions around products below keep the compiler from fusing them with the
// addition (arm64), which would round differently from Python.

// maxOf is Python's max: the first of equal values, comparisons with NaN false.
func maxOf(first float64, rest ...float64) float64 {
	for _, v := range rest {
		if v > first {
			first = v
		}
	}
	return first
}

// PageScore is a passage's score from its main vector's similarity and those of its extra vectors
// by role: a text passage is the better of itself and its window, a page mixes picture and text.
func PageScore(primary float64, roles map[string][]float64, textWeight float64) float64 {
	if w := roles["window"]; len(w) > 0 {
		return maxOf(primary, w...)
	}
	image := primary
	if b := roles["band"]; len(b) > 0 {
		image = float64(0.5*primary) + float64(0.5*maxOf(b[0], b[1:]...))
	}
	texts := slices.Concat(roles["page_text"], roles["unit"], roles["sentence"])
	if len(texts) == 0 {
		return image
	}
	return float64((1-textWeight)*image) + float64(textWeight*maxOf(texts[0], texts[1:]...))
}

// WithDocumentPrior averages each passage's score with its document's best.
func WithDocumentPrior(documentIDs []string, scores []float64) []float64 {
	best := map[string]float64{}
	for i, d := range documentIDs {
		if b, ok := best[d]; ok {
			best[d] = maxOf(scores[i], b)
		} else {
			best[d] = scores[i]
		}
	}
	out := make([]float64, len(scores))
	for i, d := range documentIDs {
		out[i] = (scores[i] + best[d]) / 2
	}
	return out
}

func scaled(values []float64) []float64 {
	lo, hi := values[0], values[0]
	for _, v := range values[1:] {
		if v < lo {
			lo = v
		}
		if v > hi {
			hi = v
		}
	}
	out := make([]float64, len(values))
	for i, v := range values {
		out[i] = 1
		if hi > lo {
			out[i] = (v - lo) / (hi - lo)
		}
	}
	return out
}

// FuseKeyword is (1 - weight) * dense + weight * keyword, both min-max scaled over the candidates;
// a passage without text keeps its scaled dense score, and without any keyword match dense returns
// as it is.
func FuseKeyword(dense, keyword []float64, weight float64, hasText []bool) []float64 {
	if weight <= 0 || !slices.ContainsFunc(keyword, func(k float64) bool { return k > 0 }) {
		return dense
	}
	d, k := scaled(dense), scaled(keyword)
	for i := range d {
		if hasText[i] {
			d[i] = float64((1-weight)*d[i]) + float64(weight*k[i])
		}
	}
	return d
}

func compareRanges(a, b kb.PassageRange) int {
	return cmp.Or(cmp.Compare(a.DocumentID, b.DocumentID), cmp.Compare(a.First, b.First), cmp.Compare(a.Last, b.Last))
}

// mergedRanges joins the overlapping or touching ranges of a document.
func mergedRanges(spans []kb.PassageRange) []kb.PassageRange {
	var out []kb.PassageRange
	for _, s := range slices.SortedFunc(slices.Values(spans), compareRanges) {
		if n := len(out) - 1; n >= 0 && out[n].DocumentID == s.DocumentID && s.First <= out[n].Last+1 {
			out[n].Last = max(out[n].Last, s.Last)
		} else {
			out = append(out, s)
		}
	}
	return out
}
