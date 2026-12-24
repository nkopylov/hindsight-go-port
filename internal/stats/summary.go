package stats

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// summaryMaxWindow is _STATS_SUMMARY_MAX_WINDOW.
const summaryMaxWindow = 366 * 24 * time.Hour

// Summary is get_stats_summary's answer: the window, its UTC hours and the store's aggregates.
type Summary struct {
	BankID, StartDate, EndDate string
	Hours                      []Bucket
	Aggregates                 *pg.StatsSummaryAggregates
}

// StatsSummary sums up the bank's [start, end) (memory_engine.get_stats_summary). start and end
// are aware; startISO and endISO are their isoformat.
func (s *Service) StatsSummary(ctx context.Context, rc *engine.RequestContext, bankID string, start, end time.Time, startISO, endISO string) (*Summary, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.GetStatsSummary)
	if err != nil {
		return nil, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return nil, err
	}
	if !end.After(start) {
		return nil, &engine.ErrValue{Msg: "end_date must be after start_date"}
	}
	if end.Sub(start) > summaryMaxWindow {
		return nil, &engine.ErrValue{Msg: fmt.Sprintf("The window can span at most %d days", int(summaryMaxWindow/(24*time.Hour)))}
	}
	var rows []pg.TimeseriesRow
	var agg *pg.StatsSummaryAggregates
	if err := s.withConn(ctx, func(c *tx.Conn) error {
		if rows, err = s.store.MemoriesTimeseries(ctx, c, bankID, "mentioned_at", "hour", start, scope.Read); err != nil {
			return err
		}
		agg, err = s.store.StatsSummary(ctx, c, bankID, start, end, 50, scope.Read)
		return err
	}); err != nil {
		return nil, err
	}
	hours := map[time.Time]*Bucket{}
	for _, r := range rows {
		b := r.Bucket
		at := time.Date(b.Year(), b.Month(), b.Day(), b.Hour(), b.Minute(), b.Second(), b.Nanosecond(), time.UTC)
		if !at.Before(end) {
			continue
		}
		e, ok := hours[at]
		if !ok {
			e = &Bucket{Time: pyfmt.Isoformat(at)}
			hours[at] = e
		}
		switch r.FactType {
		case "world":
			e.World += r.Count
		case "experience":
			e.Experience += r.Count
		case "observation":
			e.Observation += r.Count
		}
	}
	keys := make([]time.Time, 0, len(hours))
	for k := range hours {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b time.Time) int { return a.Compare(b) })
	out := &Summary{BankID: bankID, StartDate: startISO, EndDate: endISO, Hours: make([]Bucket, 0, len(keys)), Aggregates: agg}
	for _, k := range keys {
		out.Hours = append(out.Hours, *hours[k])
	}
	return out, nil
}
