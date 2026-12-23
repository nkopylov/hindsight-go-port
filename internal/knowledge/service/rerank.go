package service

import (
	"bytes"
	"cmp"
	"context"
	"image"
	_ "image/jpeg" // the decoder of the pictures below
	"math"
	"slices"
	"strconv"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// Measured by the original (knowledge/service.py) and part of what a search answers.
const (
	judgePictureTokens = 2_000
	candidateTokens    = 60
	judgeContextTokens = 2048
	textJudgeTokens    = 512
	// judgeSpan is how many passages are read on each side of a text hit before trimming to textJudgeTokens.
	judgeSpan = 16
	// judgePool is the most hits the rerank reads its candidates from.
	judgePool            = 300
	rerankerLowTokens    = 26_000
	rerankFusionK        = 10
	rerankDocumentWeight = 2.0
	// Image rerankers refuse a picture outside these sides or over this size, and the whole request with it.
	pictureSideLow  = 280
	pictureSideHigh = 1568
	pictureMaxBytes = 16 * 1024 * 1024
)

// rerankerTakes reports whether image rerankers accept the JPEG.
func rerankerTakes(jpeg []byte) bool {
	if len(jpeg) > pictureMaxBytes {
		return false
	}
	c, _, err := image.DecodeConfig(bytes.NewReader(jpeg))
	return err == nil && min(c.Width, c.Height) >= pictureSideLow && max(c.Width, c.Height) <= pictureSideHigh
}

// queryPicture is the JPEG the hits are judged against when the search is by an image, nil without one.
func (s *Service) queryPicture(req *SearchRequest) ([]byte, error) {
	if !s.cfg.KBRerankerImages || !s.cfg.KBRerankerQueryImages || req.QueryImage == nil || req.QueryVideo != nil {
		return nil, nil
	}
	picture, err := s.Media.QueryPicture(req.QueryImage, pictureSideLow, pictureSideHigh)
	if err != nil || picture == nil || !rerankerTakes(picture) {
		return nil, err
	}
	return picture, nil
}

// candidate is what the reranker reads for one group of hits that would show it the same.
type candidate struct {
	group   int
	text    string
	picture bool
	cost    int
}

// reranked is the ranked hits with the best of them reordered by the reranker, nil when no request was sent: nothing
// to rerank by, or too few hits to compare. Candidates go in search order into one request, as many as its token
// window holds. A video, or a hit with nothing to read, is not shown and keeps its place.
func (s *Service) reranked(ctx context.Context, req *SearchRequest, found hits, nearby map[kb.PassageRef]kb.Passage) (hits, error) {
	text := req.text()
	picture, err := s.queryPicture(req)
	if err != nil || text == "" && picture == nil {
		return nil, err
	}
	enc, err := s.tokens()
	if err != nil {
		return nil, err
	}
	rerankerEnc := enc
	if name := deref(s.cfg.KBRerankerTokenizer); name != "" {
		if rerankerEnc, err = tokenizer.Get(name); err != nil {
			return nil, err
		}
	}
	pool := found[:min(len(found), judgePool)]
	texts := judgedTexts(pool, nearby, enc)
	groups := groupByText(pool, texts)
	shown := s.candidates(pool, texts, groups, rerankerEnc)
	if len(shown) < 2 {
		return nil, nil
	}
	limit := s.cfg.KBRerankerMaxTokens
	if req.Budget == "low" {
		limit = min(limit, rerankerLowTokens)
	}
	queryCost := rerankerEnc.Count(text) + candidateTokens
	if picture != nil {
		queryCost += judgePictureTokens
	}
	costs := make([]int, len(shown))
	for i, c := range shown {
		costs[i] = c.cost
	}
	shown = shown[:fitting(costs, limit-queryCost)]
	documents, sent, err := s.rerankDocuments(ctx, pool, groups, shown)
	if err != nil || len(sent) < 2 {
		return nil, err
	}
	scores, err := s.Reranker.Scores(ctx, RerankInput{Text: text, Picture: picture}, documents)
	if err != nil {
		if ctx.Err() == nil && (IsUpstreamError(err) || IsTimeout(err)) {
			return nil, refuse(503, "knowledge reranker unavailable: %s", pyerrors.Str(err))
		}
		return nil, err
	}
	return reorder(pool, found, groups, sent, scores), nil
}

func reorder(pool, found hits, groups [][]int, sent []candidate, scores []float64) hits {
	scoreOf := map[int]float64{}
	for i, c := range sent {
		scoreOf[c.group] = scores[i]
	}
	documents := make([]string, len(groups))
	for n, g := range groups {
		documents[n] = fusionDocument(pool[g[0]])
	}
	head := make([]int, sent[len(sent)-1].group+1)
	for i := range head {
		head[i] = i
	}
	out := make(hits, 0, len(found))
	for _, n := range rerankedOrder(head, scoreOf, documents) {
		for _, i := range groups[n] {
			out = append(out, pool[i])
		}
	}
	for _, g := range groups[len(head):] {
		for _, i := range g {
			out = append(out, pool[i])
		}
	}
	return append(out, found[len(pool):]...)
}

// groupByText are the pool's hits by what the reranker would read, in search order: pieces of one short page are one
// candidate.
func groupByText(pool hits, texts []string) [][]int {
	var groups [][]int
	groupOf := map[string]int{}
	for i, h := range pool {
		if h.Passage.Modality == kb.Text {
			if n, ok := groupOf[texts[i]]; ok {
				groups[n] = append(groups[n], i)
				continue
			}
			groupOf[texts[i]] = len(groups)
		}
		groups = append(groups, []int{i})
	}
	return groups
}

func (s *Service) candidates(pool hits, texts []string, groups [][]int, enc *tokenizer.Encoding) []candidate {
	var out []candidate
	for n, g := range groups {
		h := pool[g[0]]
		if h.Passage.Modality == kb.Video {
			continue
		}
		text := titled(h, texts[g[0]])
		if enc.Count(text) > judgeContextTokens {
			text = enc.Truncate(text, judgeContextTokens).Text
		}
		c := candidate{group: n, text: text,
			picture: s.cfg.KBRerankerImages && h.Passage.Modality == kb.Image && deref(h.Passage.MediaKey) != ""}
		if !c.picture && pyfmt.Strip(text) == "" {
			continue
		}
		c.cost = enc.Count(text) + candidateTokens
		if c.picture {
			c.cost += judgePictureTokens
		}
		out = append(out, c)
	}
	return out
}

// rerankDocuments are the documents of the request, and the candidates they stand for: one whose picture the reranker
// cannot take is judged by its text, and left out without any.
func (s *Service) rerankDocuments(ctx context.Context, pool hits, groups [][]int, shown []candidate) ([]RerankInput, []candidate, error) {
	keyOf := func(c candidate) string { return deref(pool[groups[c.group][0]].Passage.MediaKey) }
	var keys []string
	for _, c := range shown {
		if c.picture {
			keys = append(keys, keyOf(c))
		}
	}
	files, err := s.Files.GetMany(ctx, keys)
	if err != nil {
		return nil, nil, err
	}
	pictures := make([][]byte, len(shown))
	var steps []func() error
	for i, c := range shown {
		if c.picture {
			steps = append(steps, func() error {
				picture, err := s.Media.JudgePicture(files[keyOf(c)])
				if err == nil && rerankerTakes(picture) {
					pictures[i] = picture
				}
				return err
			})
		}
	}
	if err := together(passageFileConcurrency, steps); err != nil {
		return nil, nil, err
	}
	var documents []RerankInput
	var sent []candidate
	for i, c := range shown {
		if pictures[i] == nil && pyfmt.Strip(c.text) == "" {
			continue
		}
		documents = append(documents, RerankInput{Text: c.text, Picture: pictures[i]})
		sent = append(sent, c)
	}
	return documents, sent, nil
}

// judgedTexts is what each hit is judged by: a text passage with those around it, up to textJudgeTokens; any other hit
// its own text.
func judgedTexts(pool hits, nearby map[kb.PassageRef]kb.Passage, enc *tokenizer.Encoding) []string {
	counts := map[kb.PassageRef]int{}
	out := make([]string, len(pool))
	for i, h := range pool {
		out[i] = deref(h.Passage.Text)
		if h.Passage.Modality != kb.Text {
			continue
		}
		if text := around(nearby, refOf(h), enc, counts); text != "" {
			out[i] = text
		}
	}
	return out
}

// around is the text of the passages around at, grown one side then the other while they fit; "" when at itself is not
// among them.
func around(nearby map[kb.PassageRef]kb.Passage, at kb.PassageRef, enc *tokenizer.Encoding, counts map[kb.PassageRef]int) string {
	count := func(index int) (int, bool) {
		ref := kb.PassageRef{DocumentID: at.DocumentID, Index: index}
		p, ok := nearby[ref]
		if !ok || index < at.Index-judgeSpan || index > at.Index+judgeSpan {
			return 0, false
		}
		n, known := counts[ref]
		if !known {
			n = enc.Count(deref(p.Text))
			counts[ref] = n
		}
		return n, true
	}
	used, ok := count(at.Index)
	if !ok {
		return ""
	}
	first, last := at.Index, at.Index
	for grew := true; grew; {
		grew = false
		for _, index := range [2]int{first - 1, last + 1} {
			if cost, ok := count(index); ok && used+cost <= textJudgeTokens {
				used += cost
				first, last = min(first, index), max(last, index)
				grew = true
			}
		}
	}
	var b bytes.Buffer
	for i := first; i <= last; i++ {
		if i > first {
			b.WriteString("\n\n")
		}
		b.WriteString(deref(nearby[kb.PassageRef{DocumentID: at.DocumentID, Index: i}].Text))
	}
	return b.String()
}

// titled is a text candidate under its document's title, as its passages were embedded.
func titled(h *kb.SearchHit, text string) string {
	if h.Passage.Modality == kb.Text {
		if title := deref(titleHint(&h.Document)); title != "" {
			return "Document: " + title + "\n\n" + text
		}
	}
	return text
}

// fitting is how many candidates of these costs fit the window, at least one: the first that does not ends it.
func fitting(costs []int, window int) int {
	used := 0
	for n, cost := range costs {
		if used += cost; used > window {
			return max(1, n)
		}
	}
	return len(costs)
}

// fusionDocument is what a candidate counts as its document in rerankedOrder: a page or clip is judged whole and
// stands for itself.
func fusionDocument(h *kb.SearchHit) string {
	if h.Passage.Modality == kb.Text {
		return h.Document.ID
	}
	return h.Document.ID + "#" + strconv.Itoa(h.Passage.Index)
}

// rerankedOrder is head, candidates in search order, reordered by the reranker's scores fused with the search's order
// of their documents (reciprocal rank fusion). Only scored candidates move, among their own positions. The
// document order weighs by how much documents repeat among the candidates.
func rerankedOrder(head []int, scores map[int]float64, documents []string) []int {
	var slots []int
	for m, n := range head {
		if _, ok := scores[n]; ok {
			slots = append(slots, m)
		}
	}
	if len(slots) == 0 {
		return slices.Clone(head)
	}
	place := map[int]int{}
	for r, m := range slices.SortedStableFunc(slices.Values(slots), func(a, b int) int {
		return cmp.Compare(scores[head[b]], scores[head[a]])
	}) {
		place[m] = r
	}
	documentPlace := map[string]int{}
	for _, m := range slots {
		if _, ok := documentPlace[documents[head[m]]]; !ok {
			documentPlace[documents[head[m]]] = len(documentPlace)
		}
	}
	weight := rerankDocumentWeight * math.Pow(1-float64(len(documentPlace))/float64(len(slots)), 2)
	fused := func(m int) float64 {
		// The conversions keep the compiler from fusing the sum with the divisions.
		return float64(1/float64(rerankFusionK+place[m])) + float64(weight/float64(rerankFusionK+documentPlace[documents[head[m]]]))
	}
	ranked := slices.SortedStableFunc(slices.Values(slots), func(a, b int) int { return cmp.Compare(fused(b), fused(a)) })
	out := slices.Clone(head)
	for i, slot := range slots {
		out[slot] = head[ranked[i]]
	}
	return out
}
