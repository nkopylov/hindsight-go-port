package consolidation

import (
	"context"
	"fmt"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// review lets the operation validator drop prepared writes or change their tags. It holds no connection.
func (p *Pass) review(ctx context.Context, out *Prepared) error {
	n := len(out.Updates)
	if p.Engine == nil || p.Engine.Validator == nil || n+len(out.Creates) == 0 {
		return nil
	}
	into := func(d *DedupOutcome) string {
		if d == nil || !d.ShouldMerge {
			return ""
		}
		return d.BestID
	}
	r := &plugin.ConsolidationActions{By: engine.Actor(ctx, p.RC), Bank: p.BankID}
	for _, u := range out.Updates {
		r.Actions = append(r.Actions, plugin.ConsolidationAction{Update: true, Text: u.Update.Text, Observation: u.Update.ObservationID,
			Tags: slices.Clone(u.SourceFactTags), SourceMemoryIDs: slices.Clone(u.SourceMemoryIDs), MergeInto: into(u.Dedup)})
	}
	for _, c := range out.Creates {
		r.Actions = append(r.Actions, plugin.ConsolidationAction{Text: c.Text, Tags: slices.Clone(c.SourceFactTags),
			SourceMemoryIDs: slices.Clone(c.SourceMemoryIDs), MergeInto: into(c.Dedup)})
	}
	var reviews []plugin.Review
	if err := p.Engine.Ask(ctx, "filter_consolidation_actions", func(v plugin.OperationValidator) (err error) {
		reviews, err = v.FilterConsolidationActions(ctx, r)
		return err
	}); err != nil || reviews == nil {
		return err
	}
	if len(reviews) != len(r.Actions) {
		return fmt.Errorf("FilterConsolidationActions returned %d reviews for %d actions", len(reviews), len(r.Actions))
	}
	updates, creates := []*PreparedUpdate{}, []*PreparedCreate{}
	for i, v := range reviews {
		switch {
		case v.Drop:
		case i < n:
			if v.Tags != nil {
				out.Updates[i].SourceFactTags = slices.Clone(v.Tags)
			}
			updates = append(updates, out.Updates[i])
		default:
			c := out.Creates[i-n]
			if v.Tags != nil {
				c.SourceFactTags = slices.Clone(v.Tags)
			}
			creates = append(creates, c)
		}
	}
	out.Updates, out.Creates = updates, creates
	return nil
}
