package maintenance

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// cronRow is one mental_models_with_cron() row.
type cronRow struct {
	Schema              string
	BankID              string
	MentalModelID       string
	RefreshCron         *string
	LastRefreshedAt     *time.Time
	FullRefreshCron     *string
	LastFullRefreshedAt *time.Time
}

// prevFires caches each expression's last fire before now for one pass; nil marks an invalid one.
type prevFires struct {
	now     time.Time
	fires   map[string]*time.Time
	getPrev func(expr string, base time.Time) (time.Time, error)
}

func newPrevFires(now time.Time) *prevFires {
	return &prevFires{now: now, fires: map[string]*time.Time{}, getPrev: GetPrev}
}

func (p *prevFires) firedSince(cron *string, last *time.Time, row cronRow) bool {
	if cron == nil || *cron == "" {
		return false
	}
	prev, seen := p.fires[*cron]
	if !seen {
		if t, err := p.getPrev(*cron, p.now); err == nil {
			prev = &t
		} else {
			r, _ := pyfmt.Repr(*cron)
			slog.Warn(fmt.Sprintf("Scheduled mental model refresh: skipping invalid cron %s (first seen on %s/%s): %v",
				r, row.Schema, row.MentalModelID, err))
		}
		p.fires[*cron] = prev
	}
	if prev == nil {
		return false
	}
	return last == nil || prev.After(*last)
}

// scheduleDue is whether a refresh of row is due, and whether it is the full one: a full refresh
// is due when its cron fired since the last full refresh and a refresh ran since then.
func (p *prevFires) scheduleDue(row cronRow) (due, full bool) {
	lastFull := row.LastFullRefreshedAt
	full = p.firedSince(row.FullRefreshCron, lastFull, row) &&
		(lastFull == nil || row.LastRefreshedAt == nil || row.LastRefreshedAt.After(*lastFull))
	return full || p.firedSince(row.RefreshCron, row.LastRefreshedAt, row), full
}

func scheduledRefreshDiscoverySQL(n fq.Names) string {
	return "SELECT * FROM " + n.Routine("mental_models_with_cron") + "()"
}

func staleRowSQL(table string) string {
	return "SELECT id, tags, trigger, last_refreshed_at, last_memory_seen_at FROM " + table + " WHERE bank_id = $1 AND id = $2"
}

func reflectResponseSQL(table string) string {
	return "SELECT reflect_response FROM " + table + " WHERE bank_id = $1 AND id = $2"
}

// runScheduledRefresh queues a refresh of every cron-scheduled mental model whose schedule fired
// since its last refresh; a delta refresh only when the model is stale.
func (l *Loop) runScheduledRefresh(ctx context.Context) error {
	e := l.Engine
	if e == nil {
		return errNoEngine
	}
	rows, err := l.cronRows(ctx)
	if err != nil {
		slog.Warn(fmt.Sprintf("Scheduled mental model refresh discovery failed: %v", err))
		return nil
	}
	if len(rows) == 0 {
		return nil
	}
	fires := newPrevFires(e.Clock.Now().UTC())
	if l.getPrev != nil {
		fires.getPrev = l.getPrev
	}
	type dueRefresh struct {
		row  cronRow
		full bool
	}
	var due []dueRefresh
	for _, row := range rows {
		if d, full := fires.scheduleDue(row); d {
			due = append(due, dueRefresh{row, full})
		}
	}
	if len(due) == 0 {
		return nil
	}
	var submitted, skippedUnknown, skippedFresh, skippedInFlight, skippedPaused int
	for _, item := range due {
		if l.stopped() {
			break
		}
		row := item.row
		if !l.knownSchema(row.Schema) {
			skippedUnknown++
			continue
		}
		res, skip, err := l.refreshDue(fq.WithSchema(ctx, row.Schema), row, item.full)
		switch {
		case err != nil:
			slog.Warn(fmt.Sprintf("Scheduled mental model refresh failed for %s in %s: %v", row.MentalModelID, row.Schema, err))
		case skip == skipGone:
		case skip == skipFresh:
			skippedFresh++
		case res.Paused:
			skippedPaused++
		case res.Deduplicated:
			skippedInFlight++
		default:
			submitted++
		}
	}
	if submitted > 0 || skippedUnknown > 0 || skippedFresh > 0 || skippedInFlight > 0 || skippedPaused > 0 {
		msg := fmt.Sprintf("Scheduled mental model refresh: scheduled %d model(s)", submitted)
		if skippedFresh > 0 {
			msg += fmt.Sprintf(", %d up-to-date", skippedFresh)
		}
		if skippedInFlight > 0 {
			msg += fmt.Sprintf(", %d already in flight", skippedInFlight)
		}
		if skippedPaused > 0 {
			msg += fmt.Sprintf(", %d paused after a failed refresh", skippedPaused)
		}
		if skippedUnknown > 0 {
			msg += fmt.Sprintf(", skipped %d in unrecognized schema(s)", skippedUnknown)
		}
		slog.Info(msg)
	}
	return nil
}

func (l *Loop) cronRows(ctx context.Context) ([]cronRow, error) {
	c, err := l.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	rows, err := c.Query(ctx, scheduledRefreshDiscoverySQL(l.Engine.Names))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cronRow
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		var r cronRow
		for i, fd := range rows.FieldDescriptions() {
			switch v := vals[i].(type) {
			case string:
				switch fd.Name {
				case "schema_name":
					r.Schema = v
				case "bank_id":
					r.BankID = v
				case "mental_model_id":
					r.MentalModelID = v
				case "refresh_cron":
					r.RefreshCron = &v
				case "full_refresh_cron":
					r.FullRefreshCron = &v
				}
			case time.Time:
				switch fd.Name {
				case "last_refreshed_at":
					r.LastRefreshedAt = &v
				case "last_full_refreshed_at":
					r.LastFullRefreshedAt = &v
				}
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type refreshSkip int

const (
	skipNone refreshSkip = iota
	skipGone
	skipFresh
)

// refreshDue submits the due refresh of row, after the staleness gate for a delta refresh.
func (l *Loop) refreshDue(ctx context.Context, row cronRow, full bool) (*submit.Result, refreshSkip, error) {
	e := l.Engine
	if !full {
		stale, found, err := l.mentalModelIsStale(ctx, row.BankID, row.MentalModelID)
		if err != nil {
			return nil, skipNone, err
		}
		if !found {
			return nil, skipGone, nil
		}
		if !stale {
			return nil, skipFresh, nil
		}
	}
	mode := ""
	if full {
		mode = "full"
	}
	o := submit.RefreshOptions{SkipIfInFlight: true, Automatic: true, Mode: mode}
	if l.submitRefresh != nil {
		res, err := l.submitRefresh(ctx, row.BankID, row.MentalModelID, o)
		return res, skipNone, err
	}
	res, err := submit.RefreshMentalModel(ctx, e, &engine.RequestContext{Internal: true}, row.BankID, row.MentalModelID, o)
	return res, skipNone, err
}

// mentalModelIsStale re-reads the model's staleness columns and asks whether a memory in its
// scope changed since its last refresh; found is false when the model is gone.
func (l *Loop) mentalModelIsStale(ctx context.Context, bankID, id string) (stale, found bool, err error) {
	e := l.Engine
	c, err := l.acquire(ctx)
	if err != nil {
		return false, false, err
	}
	defer c.Release()
	table := e.Names.Table(ctx, "mental_models")
	r := &mentalmodels.Row{BankID: bankID}
	err = c.QueryRow(ctx, staleRowSQL(table), bankID, id).Scan(&r.ID, &r.Tags, &r.Trigger, &r.LastRefreshedAt, &r.LastMemorySeenAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	scope, err := r.StaleScope("")
	if err != nil {
		return false, true, err
	}
	if scope == nil {
		return true, true, nil
	}
	if err := c.QueryRow(ctx, reflectResponseSQL(table), bankID, id).Scan(&r.ReflectResponse); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, true, err
	}
	stale, err = mentalmodels.New(e, nil, nil).ComputeIsStale(ctx, c.Conn, bankID, r)
	return stale, true, err
}
