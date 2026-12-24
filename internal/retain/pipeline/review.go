package pipeline

import (
	"context"
	"fmt"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/retain/embed"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// review is the look of the operation validator at the memories found, before they are embedded; nil without one.
func (p *Pipeline) review(req Request, documentID string) embed.Review {
	if p.Engine == nil || p.Engine.Validator == nil {
		return nil
	}
	return func(ctx context.Context, facts []extract.ExtractedFact) ([]extract.ExtractedFact, error) {
		r := &plugin.RetainFacts{By: engine.Actor(ctx, req.RC), Bank: req.BankID, Document: documentID, Facts: make([]plugin.Fact, len(facts))}
		for i, f := range facts {
			r.Facts[i] = plugin.Fact{Text: f.FactText, FactType: f.FactType, Tags: slices.Clone(f.Tags), Entities: slices.Clone(f.Entities)}
		}
		var reviews []plugin.Review
		if err := p.Engine.Ask(ctx, "filter_retain_facts", func(v plugin.OperationValidator) (err error) {
			reviews, err = v.FilterRetainFacts(ctx, r)
			return err
		}); err != nil || reviews == nil {
			return facts, err
		}
		if len(reviews) != len(facts) {
			return nil, fmt.Errorf("FilterRetainFacts returned %d reviews for %d memories", len(reviews), len(facts))
		}
		var kept []extract.ExtractedFact
		retained := make([]int, len(facts))
		relations := make([][]extract.CausalRelation, len(facts))
		for i, f := range facts {
			retained[i], relations[i] = -1, f.CausalRelations
			if reviews[i].Drop {
				continue
			}
			if reviews[i].Tags != nil {
				f.Tags = slices.Clone(reviews[i].Tags)
			}
			retained[i] = len(kept)
			kept = append(kept, f)
		}
		if len(kept) < len(facts) {
			for i, l := range embed.RemapCausalRelations(relations, retained) {
				kept[i].CausalRelations = l
			}
		}
		return kept, nil
	}
}
