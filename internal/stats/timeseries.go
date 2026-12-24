package stats

import (
	"context"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// Period is how one timeseries period slices the time axis.
type Period struct {
	Trunc string
	Step  time.Duration
	Count int
}

// Periods are the accepted timeseries periods; anything else is "7d".
var Periods = map[string]Period{
	"1h":  {"minute", time.Minute, 60},
	"12h": {"hour", time.Hour, 12},
	"1d":  {"hour", time.Hour, 24},
	"7d":  {"day", 24 * time.Hour, 7},
	"30d": {"day", 24 * time.Hour, 30},
	"90d": {"day", 24 * time.Hour, 90},
}

var timeFields = []string{"created_at", "mentioned_at", "occurred_start"}

// Bucket is one point of the memories timeseries.
type Bucket struct {
	Time                           string
	World, Experience, Observation int64
}

// Timeseries is the memories ingested over a period, per bucket and fact type.
type Timeseries struct {
	BankID, Period, Trunc, TimeField string
	Buckets                          []Bucket
}

// BucketTimes are the period's bucket starts, oldest first, ending at now truncated to the unit.
func BucketTimes(p Period, now time.Time) []time.Time {
	now = now.UTC()
	var end time.Time
	switch p.Trunc {
	case "minute":
		end = time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), now.Minute(), 0, 0, time.UTC)
	case "hour":
		end = time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), 0, 0, 0, time.UTC)
	default:
		end = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	}
	out := make([]time.Time, p.Count)
	for i := range out {
		out[i] = end.Add(-p.Step * time.Duration(p.Count-1-i))
	}
	return out
}

// MemoriesTimeseries buckets the bank's memories over the period by timeField (unknown values are
// created_at). The window and the buckets come from one clock reading.
func (s *Service) MemoriesTimeseries(ctx context.Context, rc *engine.RequestContext, bankID, period, timeField string) (*Timeseries, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, bankID, plugin.GetMemoriesTimeseries)
	if err != nil {
		return nil, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return nil, err
	}
	p, ok := Periods[period]
	if !ok {
		period, p = "7d", Periods["7d"]
	}
	known := false
	for _, f := range timeFields {
		known = known || f == timeField
	}
	if !known {
		timeField = "created_at"
	}
	now := s.e.Clock.Now().UTC()
	since := now.Add(-p.Step * time.Duration(p.Count))
	var rows []pg.TimeseriesRow
	if err := s.withConn(ctx, func(c *tx.Conn) error {
		rows, err = s.store.MemoriesTimeseries(ctx, c, bankID, timeField, p.Trunc, since, scope.Read)
		return err
	}); err != nil {
		return nil, err
	}
	out := &Timeseries{BankID: bankID, Period: period, Trunc: p.Trunc, TimeField: timeField}
	index := map[int64]int{}
	for i, t := range BucketTimes(p, now) {
		out.Buckets = append(out.Buckets, Bucket{Time: pyfmt.Isoformat(t)})
		index[t.Unix()] = i
	}
	for _, r := range rows {
		b := r.Bucket
		at := time.Date(b.Year(), b.Month(), b.Day(), b.Hour(), b.Minute(), b.Second(), b.Nanosecond(), time.UTC)
		i, ok := index[at.Unix()]
		if !ok || at.Nanosecond() != 0 {
			continue
		}
		switch r.FactType {
		case "world":
			out.Buckets[i].World += r.Count
		case "experience":
			out.Buckets[i].Experience += r.Count
		case "observation":
			out.Buckets[i].Observation += r.Count
		}
	}
	return out, nil
}
