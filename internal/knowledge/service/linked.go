package service

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
)

// LinkedHit is one result of a memory bank's linked knowledge bank.
type LinkedHit struct {
	BankID string
	Item   *ResultItem
}

// DocumentsForMemoryBank searches the knowledge banks linked to a memory bank for its reflect; nil when none are.
// The banks' hits are taken in turn, best of each first, within maxTokens: scores of two banks do not compare. A
// failure only costs the documents.
func (s *Service) DocumentsForMemoryBank(ctx context.Context, rc *engine.RequestContext, bankID string, linked []string,
	query string, maxTokens int, filters kb.Filters) []LinkedHit {
	req := SearchRequest{Query: &query, Filters: filters, MaxTokens: maxTokens, Budget: s.cfg.ReflectKBSearchBudget}
	linked = slices.DeleteFunc(slices.Clone(linked), func(id string) bool { return id == bankID })
	if !s.cfg.EnableKB || len(linked) == 0 || req.text() == "" {
		return nil
	}
	enc, err := s.tokens()
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Knowledge search for memory bank '%s' failed: %s", bankID, pyRepr(err)))
		return []LinkedHit{}
	}
	ctx = engine.Authorized(ctx)
	ranked := make([][]*ResultItem, len(linked))
	steps := make([]func() error, len(linked))
	for i, id := range linked {
		own := *rc // Authenticate writes to it
		steps[i] = func() error {
			items, err := s.Search(ctx, &own, id, req, nil)
			if err != nil {
				slog.WarnContext(ctx, fmt.Sprintf("Linked knowledge bank '%s' of '%s' skipped: %s", id, bankID, pyRepr(err)))
			}
			ranked[i] = items
			return nil
		}
	}
	_ = together(len(steps), steps)
	out, spent := []LinkedHit{}, 0
	for turn, more := 0, true; more; turn++ {
		more = false
		for i, items := range ranked {
			if turn >= len(items) {
				continue
			}
			more = true
			item := items[turn]
			cost := enc.Count(item.Text())
			if item.Hit.Passage.Modality != kb.Text {
				cost += mediaHitTokens
			}
			if spent+cost <= maxTokens {
				spent += cost
				out = append(out, LinkedHit{linked[i], item})
			}
		}
	}
	return out
}

// Text is what a result shows: a text hit's run of passages, any other hit's own text.
func (i *ResultItem) Text() string {
	if i.Context != nil {
		return *i.Context
	}
	return deref(i.Hit.Passage.Text)
}
