// Package autorefresh queues the mental-model refreshes a drained consolidation chain calls for.
package autorefresh

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// scopeReachesUntagged is the predicate "an untagged write can make this model stale".
const scopeReachesUntagged = "((tags IS NULL OR tags = '{}') OR jsonb_typeof(trigger->'tag_groups') = 'array')"

// SubmitFunc queues one refresh; submit.RefreshMentalModel by default.
type SubmitFunc func(ctx context.Context, e *engine.Engine, rc *engine.RequestContext, bankID, mentalModelID string, o submit.RefreshOptions) (*submit.Result, error)

// Trigger queues a refresh of each stale mental model with refresh_after_consolidation.
type Trigger struct {
	Engine *engine.Engine
	Submit SubmitFunc
}

// New is the trigger of e.
func New(e *engine.Engine) *Trigger { return &Trigger{Engine: e} }

var _ consolidation.MentalModelRefreshTrigger = (*Trigger)(nil).Run

// Run reads the models whose refresh scope can contain what was consolidated (consolidatedTags
// nil: only untagged facts), keeps the stale ones, adds any other refresh_after_consolidation
// model whose grounding cites a memory that is gone, and queues one automatic refresh each, skipping
// a model with a refresh in flight. A failed submit is logged and the others still go; it returns
// how many it queued.
func (t *Trigger) Run(ctx context.Context, rc *engine.RequestContext, bankID string, consolidatedTags []string) (int, error) {
	e := t.Engine
	c, err := e.Pool.AcquireWithRetry(ctx, time.Duration(e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
	if err != nil {
		return 0, err
	}
	rows, err := t.staleCandidates(ctx, c.Conn, bankID, consolidatedTags)
	c.Release()
	if err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	if len(consolidatedTags) > 0 {
		consolidation.SummaryLine(ctx, fmt.Sprintf("[5] Triggering refresh for %d mental models with refresh_after_consolidation=true "+
			"(filtered by tags: %s)", len(rows), pyList(consolidatedTags)))
	} else {
		consolidation.SummaryLine(ctx, fmt.Sprintf("[5] Triggering refresh for %d mental models with refresh_after_consolidation=true", len(rows)))
	}
	sub := t.Submit
	if sub == nil {
		sub = submit.RefreshMentalModel
	}
	n := 0
	for _, r := range rows {
		id := r.ID
		res, err := sub(ctx, e, rc, bankID, id, submit.RefreshOptions{SkipIfInFlight: true, Automatic: true})
		if err != nil {
			if ctx.Err() != nil {
				return n, ctx.Err()
			}
			slog.WarnContext(ctx, fmt.Sprintf("[CONSOLIDATION] Failed to trigger refresh for mental model %s: %s", id, pyerrors.Str(err)))
			continue
		}
		if res.Paused {
			slog.InfoContext(ctx, fmt.Sprintf("[CONSOLIDATION] Skipped refresh for mental model %s: its last refresh failed", id))
			continue
		}
		n++
		slog.InfoContext(ctx, fmt.Sprintf("[CONSOLIDATION] Triggered refresh for mental model %s (name: %s) in bank %s", id, r.Name, bankID))
	}
	return n, nil
}

func (t *Trigger) staleCandidates(ctx context.Context, c *tx.Conn, bankID string, consolidatedTags []string) ([]*mentalmodels.Row, error) {
	table := t.Engine.Names.Table(ctx, "mental_models")
	var sql string
	args := []any{bankID}
	if len(consolidatedTags) > 0 {
		sql = `
                SELECT id, name, tags, last_refreshed_at, last_memory_seen_at, trigger
                FROM ` + table + `
                WHERE bank_id = $1
                  AND (trigger->>'refresh_after_consolidation')::boolean = true
                  AND (
                    (tags IS NOT NULL AND tags != '{}' AND tags && $2::varchar[])
                    OR ` + scopeReachesUntagged + `
                  )
                `
		args = append(args, consolidatedTags)
	} else {
		sql = `
                SELECT id, name, tags, last_refreshed_at, last_memory_seen_at, trigger
                FROM ` + table + `
                WHERE bank_id = $1
                  AND (trigger->>'refresh_after_consolidation')::boolean = true
                  AND ` + scopeReachesUntagged + `
                `
	}
	q, err := c.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	var all []*mentalmodels.Row
	for q.Next() {
		r := &mentalmodels.Row{BankID: bankID}
		if err := q.Scan(&r.ID, &r.Name, &r.Tags, &r.LastRefreshedAt, &r.LastMemorySeenAt, &r.Trigger); err != nil {
			q.Close()
			return nil, err
		}
		all = append(all, r)
	}
	q.Close()
	if err := q.Err(); err != nil {
		return nil, err
	}
	mm := mentalmodels.New(t.Engine, nil, nil)
	var stale []*mentalmodels.Row
	checked := map[string]bool{}
	for _, r := range all {
		checked[r.ID] = true
		ok, err := isStale(ctx, mm, c, table, bankID, r)
		if err != nil {
			return nil, err
		}
		if ok {
			stale = append(stale, r)
		}
	}
	// A delete while consolidation was pending leaves its retraction check to this hook, so the
	// pages the tag prefilter skipped are asked whether their grounding cites a memory that is gone.
	q, err = c.Query(ctx, `
            SELECT id, name FROM `+table+`
            WHERE bank_id = $1 AND (trigger->>'refresh_after_consolidation')::boolean = true
            `, bankID)
	if err != nil {
		return nil, err
	}
	var pages []*mentalmodels.Row
	for q.Next() {
		r := &mentalmodels.Row{BankID: bankID}
		if err := q.Scan(&r.ID, &r.Name); err != nil {
			q.Close()
			return nil, err
		}
		pages = append(pages, r)
	}
	q.Close()
	if err := q.Err(); err != nil {
		return nil, err
	}
	for _, r := range pages {
		if checked[r.ID] {
			continue
		}
		gone, err := submit.HasRetractedGrounding(ctx, t.Engine, c, bankID, r.ID)
		if err != nil {
			return nil, err
		}
		if gone {
			stale = append(stale, r)
		}
	}
	return stale, nil
}

// isStale asks ComputeIsStale with the model's stored grounding, read only when the model has a
// staleness scope.
func isStale(ctx context.Context, mm *mentalmodels.Service, c *tx.Conn, table, bankID string, r *mentalmodels.Row) (bool, error) {
	scope, err := r.StaleScope("")
	if err != nil {
		return false, err
	}
	if scope != nil {
		err := c.QueryRow(ctx, "SELECT reflect_response FROM "+table+" WHERE bank_id = $1 AND id = $2", bankID, r.ID).Scan(&r.ReflectResponse)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
	}
	return mm.ComputeIsStale(ctx, c, bankID, r)
}

func pyList(xs []string) string {
	l := make([]any, len(xs))
	for i, x := range xs {
		l[i] = x
	}
	s, _ := pyfmt.Repr(l)
	return s
}
