// Package graphmaint is the graph_maintenance task: it drains the bank's relink queue (topping
// up the temporal and semantic links of units that lost neighbours to a delete) and its entity
// prune queue (deleting orphan entities and unwitnessed cooccurrences), within a time budget.
package graphmaint

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/links"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

const (
	jobTimeBudget           = 240 * time.Second
	drainBatchSize          = 50
	claimStaleAfter         = 10 * time.Minute
	relinkIterationCap      = 10000
	entityPruneBatchSize    = 50
	pruneBatchMaxRetries    = 3
	maxSemanticLinksPerUnit = 50
	temporalLateralBatch    = 500
	temporalWindowHours     = 24
)

// Result are the job's counters. QueuesDrained is false when the budget stopped a pass with work
// still queued.
type Result struct {
	RelinkUnitsProcessed     int
	RelinkLinksAdded         int
	EntitiesExamined         int
	OrphanEntitiesPruned     int
	StaleCooccurrencesPruned int
	QueuesDrained            bool
}

// Dict is the result as the operation reports it, keys in their fixed order.
func (r Result) Dict() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("relink_units_processed", int64(r.RelinkUnitsProcessed))
	m.Set("relink_links_added", int64(r.RelinkLinksAdded))
	m.Set("entities_examined", int64(r.EntitiesExamined))
	m.Set("orphan_entities_pruned", int64(r.OrphanEntitiesPruned))
	m.Set("stale_cooccurrences_pruned", int64(r.StaleCooccurrencesPruned))
	m.Set("queues_drained", r.QueuesDrained)
	return m
}

// Job runs graph maintenance on the engine's database.
type Job struct {
	Engine *engine.Engine
	Store  *pg.Store
}

func (j *Job) acquire(ctx context.Context) (*pool.Conn, error) {
	e := j.Engine
	return e.Pool.AcquireWithRetry(ctx, time.Duration(e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

// Run drains both queues of bankID, relink first, then hands off to a follow-up operation for
// whatever is left: always when the budget ran out, else when work arrived during a run that
// made progress. A failed hand-off is logged, never returned.
func (j *Job) Run(ctx context.Context, bankID string, rc *engine.RequestContext, operationID *string) (Result, error) {
	start := clock.MonoNow()
	deadline := start.Add(jobTimeBudget)
	res := Result{}
	processed, added, relinkDrained, err := j.relinkPass(ctx, bankID, deadline)
	if err != nil {
		return res, err
	}
	res.RelinkUnitsProcessed, res.RelinkLinksAdded = processed, added
	examined, orphans, stale, pruneDrained, err := j.entityPrunePass(ctx, bankID, deadline)
	if err != nil {
		return res, err
	}
	res.EntitiesExamined, res.OrphanEntitiesPruned, res.StaleCooccurrencesPruned = examined, orphans, stale
	res.QueuesDrained = relinkDrained && pruneDrained
	elapsed := clock.Since(start).Seconds()

	if !res.QueuesDrained {
		slog.WarnContext(ctx, fmt.Sprintf("[GRAPH_MAINT] bank=%s hit the %.0fs budget with work still queued; committed %s in %.2fs",
			bankID, jobTimeBudget.Seconds(), pyval.Repr(res.Dict()), elapsed))
		if _, err := submit.GraphMaintenance(ctx, j.Engine, rc, bankID, operationID, false); err != nil {
			slog.ErrorContext(ctx, fmt.Sprintf("[GRAPH_MAINT] bank=%s follow-up submit failed: %v", bankID, err))
		}
	} else {
		j.handOffArrivals(ctx, bankID, rc, operationID, res.RelinkUnitsProcessed > 0 || res.EntitiesExamined > 0)
	}
	opRepr := "None"
	if operationID != nil {
		opRepr = *operationID
	}
	slog.InfoContext(ctx, fmt.Sprintf("[GRAPH_MAINT] bank=%s done: %s, elapsed=%.2fs, operation_id=%s",
		bankID, pyval.Repr(res.Dict()), elapsed, opRepr))
	return res, nil
}

func (j *Job) handOffArrivals(ctx context.Context, bankID string, rc *engine.RequestContext, operationID *string, madeProgress bool) {
	err := func() error {
		c, err := j.acquire(ctx)
		if err != nil {
			return err
		}
		var remains bool
		err = c.QueryRow(ctx, `
                        SELECT 1 WHERE
                            EXISTS (SELECT 1 FROM `+j.Store.Table(ctx, "graph_maintenance_queue")+` WHERE bank_id = $1)
                            OR EXISTS (SELECT 1 FROM `+j.Store.Table(ctx, "entity_maintenance_queue")+` WHERE bank_id = $1)
                        `, bankID).Scan(new(int))
		c.Release()
		switch {
		case err == nil:
			remains = true
		case !isNoRows(err):
			return err
		}
		switch {
		case remains && !madeProgress:
			slog.WarnContext(ctx, fmt.Sprintf("[GRAPH_MAINT] bank=%s queue still non-empty after a run that drained nothing; not chaining a successor (it would repeat this outcome)", bankID))
		case remains:
			slog.InfoContext(ctx, fmt.Sprintf("[GRAPH_MAINT] bank=%s work arrived during the run; submitting a follow-up job", bankID))
			_, err := submit.GraphMaintenance(ctx, j.Engine, rc, bankID, operationID, false)
			return err
		}
		return nil
	}()
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[GRAPH_MAINT] bank=%s follow-up submit failed: %v", bankID, err))
	}
}

// relinkPass claims the relink queue a batch at a time (claim and relink in separate
// transactions) until it is empty, the deadline passes or the iteration cap is hit.
func (j *Job) relinkPass(ctx context.Context, bankID string, deadline time.Time) (processed, added int, drained bool, err error) {
	drained = true
	iterations := 0
	for {
		if !clock.MonoNow().Before(deadline) {
			drained = false
			break
		}
		claimedAt := j.Engine.Clock.Now().UTC()
		n, a, err := j.relinkIteration(ctx, bankID, claimedAt)
		if err != nil {
			return processed, added, drained, err
		}
		if n == 0 {
			break
		}
		added += a
		processed += n
		iterations++
		if iterations > relinkIterationCap {
			slog.ErrorContext(ctx, fmt.Sprintf("[GRAPH_MAINT] bank=%s hit iteration cap (%d); aborting relink (units_processed=%d, links_added=%d)",
				bankID, iterations, processed, added))
			drained = false
			break
		}
	}
	return processed, added, drained, nil
}

func (j *Job) relinkIteration(ctx context.Context, bankID string, claimedAt time.Time) (claimed, added int, err error) {
	c, err := j.acquire(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer c.Release()
	var unitIDs []string
	if err := c.Transaction(ctx, func(ctx context.Context) error {
		unitIDs, err = j.Store.ClaimGraphMaintenanceBatch(ctx, c.Conn, bankID, drainBatchSize, claimedAt, claimedAt.Add(-claimStaleAfter))
		return err
	}); err != nil || len(unitIDs) == 0 {
		return 0, 0, err
	}
	err = c.Transaction(ctx, func(ctx context.Context) error {
		if added, err = j.relinkBatch(ctx, c.Conn, bankID, unitIDs); err != nil {
			return err
		}
		return j.Store.FinishGraphMaintenanceBatch(ctx, c.Conn, bankID, unitIDs, claimedAt)
	})
	return len(unitIDs), added, err
}

// relinkBatch tops up the outgoing temporal and semantic links of the victims still alive that
// are below the per-unit caps, and returns how many links it wrote (duplicates included).
func (j *Job) relinkBatch(ctx context.Context, c *tx.Conn, bankID string, victimIDs []string) (int, error) {
	victims, err := j.Store.RelinkVictims(ctx, c, bankID, victimIDs)
	if err != nil || len(victims) == 0 {
		return 0, err
	}
	alive := make([]string, len(victims))
	for i, v := range victims {
		alive[i] = v.ID
	}
	counts, err := j.Store.OutgoingLinkCounts(ctx, c, bankID, alive)
	if err != nil {
		return 0, err
	}

	var newLinks []links.Link
	var ids, types []string
	var dates []time.Time
	for _, v := range victims {
		if counts[[2]string{v.ID, links.TypeTemporal}] < links.MaxTemporalLinksPerUnit && v.EventDate != nil {
			ids, dates, types = append(ids, v.ID), append(dates, v.EventDate.UTC()), append(types, v.FactType)
		}
	}
	if len(ids) > 0 {
		rows, err := j.Store.FetchTemporalNeighbors(ctx, c, bankID, ids, dates, types, links.MaxTemporalLinksPerUnit, temporalLateralBatch)
		if err != nil {
			return 0, err
		}
		for _, r := range rows {
			d, ok := r.Get("time_diff_hours").(pg.Decimal)
			if !ok {
				return 0, fmt.Errorf("time_diff_hours: want numeric, got %T", r.Get("time_diff_hours"))
			}
			h, err := strconv.ParseFloat(string(d), 64)
			if err != nil {
				return 0, err
			}
			if h > temporalWindowHours {
				continue
			}
			newLinks = append(newLinks, links.Link{From: r.Get("from_id").(string), To: r.Get("id").(uuid.UUID).String(),
				Type: links.TypeTemporal, Weight: max(0.3, 1.0-h/temporalWindowHours)})
		}
	}

	var seedIDs, seedEmbs, seedTypes []string
	for _, v := range victims {
		if counts[[2]string{v.ID, links.TypeSemantic}] < maxSemanticLinksPerUnit && v.Embedding != nil {
			seedIDs, seedEmbs, seedTypes = append(seedIDs, v.ID), append(seedEmbs, *v.Embedding), append(seedTypes, v.FactType)
		}
	}
	if len(seedIDs) > 0 {
		ann, err := j.acquire(ctx)
		if err != nil {
			return 0, err
		}
		st := &j.Engine.Config.Static
		tuning := links.ANNTuning(st.VectorExtension, st.AnnIterativeScan, j.Engine.Pool.SettingRejected)
		found, err := links.ComputeSemanticLinksANNText(ctx, j.Store, ann.Conn, bankID, seedIDs, seedEmbs, seedTypes,
			maxSemanticLinksPerUnit, st.SemanticLinkMinSimilarity, tuning)
		ann.Release()
		if err != nil {
			slog.WarnContext(ctx, fmt.Sprintf("[GRAPH_MAINT] Semantic top-up failed for bank=%s: %v", bankID, err))
		}
		for _, l := range found {
			if l.From != l.To {
				newLinks = append(newLinks, l)
			}
		}
	}

	if len(newLinks) == 0 {
		return 0, nil
	}
	if err := links.InsertLinks(ctx, j.Store, c, newLinks, bankID, links.InsertChunkSize); err != nil {
		return 0, err
	}
	return len(newLinks), nil
}

type pruneBatch struct {
	claimed, orphans, stale int
}

// entityPrunePass claims the entity prune queue a batch at a time, each batch one transaction
// retried on transient errors, until it is empty or the deadline passes.
func (j *Job) entityPrunePass(ctx context.Context, bankID string, deadline time.Time) (examined, orphans, stale int, drained bool, err error) {
	drained = true
	for {
		if !clock.MonoNow().Before(deadline) {
			drained = false
			break
		}
		var b pruneBatch
		err := pool.Retry(ctx, pruneBatchMaxRetries, func(ctx context.Context) error {
			b = pruneBatch{}
			c, err := j.acquire(ctx)
			if err != nil {
				return err
			}
			defer c.Release()
			return c.Transaction(ctx, func(ctx context.Context) error {
				ids, err := j.Store.ClaimEntityMaintenanceBatch(ctx, c.Conn, bankID, entityPruneBatchSize)
				if err != nil || len(ids) == 0 {
					return err
				}
				if b.orphans, err = j.Store.PruneOrphanEntities(ctx, c.Conn, bankID, ids); err != nil {
					return err
				}
				if b.stale, err = j.Store.PruneStaleCooccurrences(ctx, c.Conn, ids); err != nil {
					return err
				}
				b.claimed = len(ids)
				return nil
			})
		})
		if err != nil {
			return examined, orphans, stale, drained, err
		}
		if b.claimed == 0 {
			break
		}
		examined += b.claimed
		orphans += b.orphans
		stale += b.stale
	}
	return examined, orphans, stale, drained, nil
}

func isNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }
