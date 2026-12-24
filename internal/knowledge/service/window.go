package service

import (
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

// window is a text hit's returned run of passages. A side stops growing at the document's edge or at another window.
type window struct {
	item        *ResultItem
	documentID  string
	first, last int
	growsBefore bool
	growsAfter  bool
}

func (w *window) holds(ref kb.PassageRef) bool {
	return w.documentID == ref.DocumentID && w.first <= ref.Index && ref.Index <= w.last
}

// filling is the token budget of one search while it is spent.
type filling struct {
	enc       *tokenizer.Encoding
	passages  map[kb.PassageRef]kb.Passage
	maxTokens int
	trace     *SearchTrace

	used    int
	costs   map[kb.PassageRef]int
	items   []*ResultItem
	windows []*window
	held    map[kb.PassageRef]bool
	shown   map[thing]*kb.SearchHit
	leftOut map[*kb.SearchHit]*kb.SearchHit
}

// withinBudget picks the ranked hits that fit in maxTokens, each text hit with the passages around it. In rank order a
// text hit comes with one passage a side, or alone if only that fits; a passage is never returned twice, and
// neither is a second view of one thing. What is left widens the best results, one passage a side at a time.
func (s *Service) withinBudget(ranked hits, passages map[kb.PassageRef]kb.Passage, maxTokens int, trace *SearchTrace) ([]*ResultItem, int, error) {
	enc, err := s.tokens()
	if err != nil {
		return nil, 0, err
	}
	f := &filling{
		enc: enc, passages: passages, maxTokens: maxTokens, trace: trace, costs: map[kb.PassageRef]int{},
		held: map[kb.PassageRef]bool{}, shown: map[thing]*kb.SearchHit{}, leftOut: map[*kb.SearchHit]*kb.SearchHit{},
	}
	for _, h := range ranked {
		if h.Passage.Modality == kb.Text {
			f.placeText(h)
		} else {
			f.placeMedia(h)
		}
	}
	f.widen()
	for _, w := range f.windows {
		var texts []string
		for i := w.first; i <= w.last; i++ {
			if p, ok := passages[kb.PassageRef{DocumentID: w.documentID, Index: i}]; ok {
				texts = append(texts, deref(p.Text))
			}
		}
		text := strings.Join(texts, "\n\n")
		w.item.Context, w.item.ContextFirst, w.item.ContextLast = &text, w.first, w.last
	}
	if trace != nil {
		trace.TokensUsed = f.used
		trace.Hits = make([]TracedHit, len(ranked))
		for i, h := range ranked {
			trace.Hits[i] = f.outcome(h)
		}
	}
	return f.items, f.used, nil
}

func (f *filling) cost(ref kb.PassageRef) int {
	n, ok := f.costs[ref]
	if !ok {
		n = f.enc.Count(deref(f.passages[ref].Text))
		f.costs[ref] = n
	}
	return n
}

func (f *filling) step(action string, h *kb.SearchHit, first, last, tokens int, into *kb.SearchHit) {
	if f.trace != nil {
		f.trace.BudgetSteps = append(f.trace.BudgetSteps, BudgetStep{action, h, first, last, tokens, f.used, into})
	}
}

func (f *filling) placeMedia(h *kb.SearchHit) {
	index := h.Passage.Index
	key, isView := viewKey(h)
	if best := f.shown[key]; isView && best != nil {
		f.leftOut[h] = best
		f.step(Merged, h, best.Passage.Index, best.Passage.Index, 0, best)
		return
	}
	weight := mediaHitTokens + f.enc.Count(deref(h.Passage.Text))
	if f.used+weight > f.maxTokens {
		f.step("skipped", h, index, index, 0, nil)
		return
	}
	f.items = append(f.items, &ResultItem{Hit: h})
	f.used += weight
	if isView {
		f.shown[key] = h
	}
	f.step("media", h, index, index, weight, nil)
}

func (f *filling) windowOf(ref kb.PassageRef) *window {
	for _, w := range f.windows {
		if w.holds(ref) {
			return w
		}
	}
	return nil
}

func (f *filling) placeText(h *kb.SearchHit) {
	own := refOf(h)
	if f.held[own] {
		w := f.windowOf(own)
		f.step(Merged, h, w.first, w.last, 0, w.item.Hit)
		return
	}
	var around []kb.PassageRef
	for i := own.Index - 1; i <= own.Index+1; i++ {
		ref := kb.PassageRef{DocumentID: own.DocumentID, Index: i}
		if _, ok := f.passages[ref]; ok && !f.held[ref] {
			around = append(around, ref)
		}
	}
	for _, span := range [][]kb.PassageRef{around, {own}} {
		weight := 0
		for _, ref := range span {
			weight += f.cost(ref)
		}
		if len(span) == 0 || f.used+weight > f.maxTokens {
			continue
		}
		f.used += weight
		for _, ref := range span {
			f.held[ref] = true
		}
		item := &ResultItem{Hit: h}
		f.items = append(f.items, item)
		first, last := span[0].Index, span[len(span)-1].Index
		f.windows = append(f.windows, &window{item, own.DocumentID, first, last, true, true})
		action := "alone"
		if len(span) > 1 {
			action = "window"
		}
		f.step(action, h, first, last, weight, nil)
		return
	}
	f.step("skipped", h, own.Index, own.Index, 0, nil)
}

func (f *filling) widen() {
	for range maxContextPassages {
		var growing []*window
		for _, w := range f.windows {
			if (w.growsBefore || w.growsAfter) && w.last-w.first+1 < maxContextPassages {
				growing = append(growing, w)
			}
		}
		if len(growing) == 0 {
			return
		}
		for _, w := range growing {
			if w.growsBefore && !f.grow(w, w.first-1) {
				w.growsBefore = false
			}
			if w.growsAfter && !f.grow(w, w.last+1) {
				w.growsAfter = false
			}
		}
	}
}

func (f *filling) grow(w *window, i int) bool {
	ref := kb.PassageRef{DocumentID: w.documentID, Index: i}
	if _, ok := f.passages[ref]; !ok || w.last-w.first+1 >= maxContextPassages || f.held[ref] || f.used+f.cost(ref) > f.maxTokens {
		return false
	}
	f.used += f.cost(ref)
	f.held[ref] = true
	w.first, w.last = min(w.first, i), max(w.last, i)
	f.step("widened", w.item.Hit, w.first, w.last, f.cost(ref), nil)
	return true
}

func (f *filling) outcome(h *kb.SearchHit) TracedHit {
	if slices.ContainsFunc(f.items, func(i *ResultItem) bool { return i.Hit == h }) {
		return TracedHit{h, Returned, nil}
	}
	if best := f.leftOut[h]; best != nil {
		return TracedHit{h, Merged, best}
	}
	if w := f.windowOf(refOf(h)); w != nil {
		return TracedHit{h, Merged, w.item.Hit}
	}
	return TracedHit{h, OverBudget, nil}
}
