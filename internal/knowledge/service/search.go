package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

const (
	// maxViewsPerThing bounds how much deeper a search asks when views of one thing fill its depth.
	maxViewsPerThing = 16
	// mediaHitTokens is what a hit with no text of its own costs the token budget.
	mediaHitTokens = 64
	// maxContextPassages is the most passages one text result holds.
	maxContextPassages = 5
)

// SearchRequest is one search; Budget is low, mid or high.
type SearchRequest struct {
	Query      *string
	QueryImage []byte
	QueryVideo []byte
	Filters    kb.Filters
	MaxTokens  int
	Budget     string
	// EnableReranking nil follows HINDSIGHT_API_KB_ENABLE_RERANKING.
	EnableReranking *bool
}

func (r *SearchRequest) text() string { return pyfmt.Strip(deref(r.Query)) }

// depth is how many candidates a search ranks before the token budget picks from them.
func (r *SearchRequest) depth() int {
	switch r.Budget {
	case "low":
		return 50
	case "high":
		return 500
	}
	return 200
}

// ResultItem is one result; Context is a text hit's run of passages, ContextFirst to ContextLast.
type ResultItem struct {
	Hit                       *kb.SearchHit
	Context                   *string
	ContextFirst, ContextLast int
}

// What the token budget did with a ranked hit.
const (
	Returned   = "returned"
	Merged     = "merged"
	OverBudget = "over_budget"
)

// TracedHit is a ranked candidate and its outcome; MergedInto is the hit whose result holds it.
type TracedHit struct {
	Hit        *kb.SearchHit
	Outcome    string
	MergedInto *kb.SearchHit
}

// BudgetStep is one step of filling the token budget, in order.
type BudgetStep struct {
	// Action is window, alone, media, merged, widened or skipped.
	Action      string
	Hit         *kb.SearchHit
	First, Last int
	Tokens      int
	Total       int
	Into        *kb.SearchHit
}

// SearchTrace is filled by Search when given.
type SearchTrace struct {
	Store kb.SearchTrace
	// Hits are the ranked candidates, best first.
	Hits        []TracedHit
	TokensUsed  int
	BudgetSteps []BudgetStep
	Phases      []kb.Phase
}

// hits are ranked hits by reference, so a trace can say which is which.
type hits []*kb.SearchHit

func refOf(h *kb.SearchHit) kb.PassageRef {
	return kb.PassageRef{DocumentID: h.Document.ID, Index: h.Passage.Index}
}

// Search ranks the bank's passages for the request and answers those the token budget holds.
func (s *Service) Search(ctx context.Context, rc *engine.RequestContext, bankID string, req SearchRequest, trace *SearchTrace) ([]*ResultItem, error) {
	ctx, timing := kb.WithTiming(ctx)
	if req.text() == "" && req.QueryImage == nil && req.QueryVideo == nil {
		return nil, refuse(400, "search needs a query, a query_image or a query_video")
	}
	rerank := s.Reranker != nil && s.cfg.KBEnableReranking
	if req.EnableReranking != nil {
		rerank = s.Reranker != nil && *req.EnableReranking
	}
	ctx, vector, err := s.openAndEmbed(ctx, rc, bankID, &req)
	if err != nil {
		return nil, err
	}
	if err := s.resolveTagGroups(ctx, bankID, &req.Filters); err != nil {
		return nil, err
	}
	done := kb.Timed(ctx, "store.search")
	found, nearby, err := s.rank(ctx, bankID, &req, vector, rerank, trace)
	done()
	if errors.Is(err, kb.ErrNotKnowledgeBank) {
		return nil, bankNotFound(bankID)
	}
	if err != nil {
		return nil, err
	}
	done = kb.Timed(ctx, "rerank")
	if rerank {
		var reranked hits
		if reranked, err = s.reranked(ctx, &req, found, nearby); err != nil {
			return nil, err
		}
		if reranked != nil {
			found = reranked
		}
	}
	done()
	done = kb.Timed(ctx, "context")
	items, err := s.withinBudget(found, nearby, req.MaxTokens, trace)
	done()
	if err != nil {
		return nil, err
	}
	phases := timing.Phases()
	if trace != nil {
		trace.Phases = phases
	}
	logTiming(ctx, bankID, phases)
	return items, nil
}

func logTiming(ctx context.Context, bankID string, phases []kb.Phase) {
	var b strings.Builder
	for _, p := range phases {
		_, _ = fmt.Fprintf(&b, " %s=%.3fs", p.Name, p.Seconds)
	}
	slog.InfoContext(ctx, "[knowledge_search-timing] bank="+bankID+b.String())
}

// openAndEmbed opens the bank while the query is embedded. A refused caller learns of the refusal only.
func (s *Service) openAndEmbed(ctx context.Context, rc *engine.RequestContext, bankID string, req *SearchRequest) (context.Context, []float64, error) {
	embedCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var vector []float64
	embedding := start(func() (err error) {
		vector, err = s.embedQuery(embedCtx, req)
		return err
	})
	done := kb.Timed(ctx, "open_bank")
	open, err := s.ready(ctx, rc)
	if err == nil && tags.NeedsResolution(req.Filters.TagGroups) {
		err = s.requireBank(open, bankID)
	}
	done()
	if err != nil {
		cancel()
		<-embedding.done
		return ctx, nil, err
	}
	return open, vector, waitAll([]*job{embedding})
}

func (s *Service) embedQuery(ctx context.Context, req *SearchRequest) ([]float64, error) {
	defer kb.Timed(ctx, "embed")()
	e, err := s.theEmbedder()
	if err != nil {
		return nil, err
	}
	v, err := e.EmbedQuery(ctx, kb.QueryInput{Text: req.Query, Image: req.QueryImage, Video: req.QueryVideo})
	var unsupported *kb.UnsupportedModalityError
	if errors.As(err, &unsupported) {
		return nil, refuse(415, "%s", unsupported.Msg)
	}
	return v, err
}

// resolveTagGroups rewrites fuzzy tag leaves against the bank's own tags.
func (s *Service) resolveTagGroups(ctx context.Context, bankID string, f *kb.Filters) error {
	if !tags.NeedsResolution(f.TagGroups) {
		return nil
	}
	page, err := s.Store.ListTags(ctx, bankID, nil, tags.MaxVocabulary, 0)
	if err != nil {
		return err
	}
	if page.Total > tags.MaxVocabulary {
		return refuse(422, "Bank has more than %d distinct tags, above what fuzzy tag matching can "+
			"resolve against. Use resolve='exact'.", tags.MaxVocabulary)
	}
	vocabulary := make([]string, len(page.Tags))
	for i, t := range page.Tags {
		vocabulary[i] = t.Tag
	}
	resolved, err := tags.ResolveGroups(f.TagGroups, vocabulary)
	var bad *tags.ResolutionError
	if errors.As(err, &bad) {
		return refuse(422, "%s", bad.Msg)
	}
	f.TagGroups = resolved
	return err
}

// rank answers the store's hits of the first depth things. When views of one thing left the depth short, the store is
// asked once more, as much deeper as the views per thing it showed.
func (s *Service) rank(ctx context.Context, bankID string, req *SearchRequest, vector []float64, rerank bool, trace *SearchTrace) (hits, map[kb.PassageRef]kb.Passage, error) {
	depth := req.depth()
	q := kb.Search{
		Vector: vector, Filters: req.Filters, TextWeight: s.cfg.KBPdfTextWeight, QueryText: req.Query,
		KeywordWeight: s.cfg.KBKeywordWeight, Around: maxContextPassages - 1,
	}
	if rerank {
		q.Around = judgeSpan
	}
	ask := func(topK int) (kb.SearchResult, error) {
		q.TopK = topK
		if trace != nil {
			trace.Store = kb.SearchTrace{}
			q.Trace = &trace.Store
		}
		found, err := s.Store.Search(ctx, bankID, q)
		if trace != nil {
			for _, phase := range []string{"store.candidates_sql", "store.score", "store.sentences_sql", "store.context_sql"} {
				if seconds, ok := trace.Store.Seconds[phase]; ok {
					kb.Record(ctx, phase, seconds)
				}
			}
		}
		return found, err
	}
	found, err := ask(depth)
	if err != nil {
		return nil, nil, err
	}
	things := thingCount(found.Hits)
	if len(found.Hits) >= depth && things < depth {
		deeper := int(math.Ceil(float64(depth*len(found.Hits)) / float64(things)))
		if found, err = ask(min(deeper, depth*maxViewsPerThing)); err != nil {
			return nil, nil, err
		}
	}
	return firstThings(found.Hits, depth), found.Nearby, nil
}

// thing is what the views of one thing share.
type thing struct{ documentID, viewOf string }

// viewKey is the thing a picture or clip is a view of; false for a hit that is a thing of its own.
func viewKey(h *kb.SearchHit) (thing, bool) {
	if h.Passage.Modality == kb.Text || deref(h.Passage.ViewOf) == "" {
		return thing{}, false
	}
	return thing{h.Document.ID, *h.Passage.ViewOf}, true
}

func thingCount(found []kb.SearchHit) int {
	views, alone := map[thing]bool{}, 0
	for i := range found {
		if key, ok := viewKey(&found[i]); ok {
			views[key] = true
		} else {
			alone++
		}
	}
	return len(views) + alone
}

// firstThings are the hits of the first depth things in rank order, every view of each.
func firstThings(found []kb.SearchHit, depth int) hits {
	views, things := map[thing]bool{}, 0
	kept := make(hits, 0, len(found))
	for i := range found {
		h := &found[i]
		key, isView := viewKey(h)
		if !isView || !views[key] {
			if things == depth {
				continue
			}
			things++
			if isView {
				views[key] = true
			}
		}
		kept = append(kept, h)
	}
	return kept
}
