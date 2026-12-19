package core

import (
	"fmt"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

func fromTime(t time.Time) pyiso.DateTime {
	d := pyiso.DateTime{Year: t.Year(), Month: int(t.Month()), Day: t.Day(), Hour: t.Hour(), Minute: t.Minute(),
		Second: t.Second(), Microsecond: t.Nanosecond() / 1000}
	if t.Location() != pyfmt.Naive {
		_, off := t.Zone()
		d.Aware, d.OffsetUS = true, int64(off)*1_000_000
	}
	return d
}

// AsDT reads a stored time (nil, an ISO string, time.Time or pyiso.DateTime) as an aware value,
// naive read as UTC; a year-1/9999 placeholder reads as nil. A bad string raises ValueError.
func AsDT(v any) (*pyiso.DateTime, error) {
	var d pyiso.DateTime
	switch x := v.(type) {
	case nil:
		return nil, nil
	case *pyiso.DateTime:
		if x == nil {
			return nil, nil
		}
		d = *x
	case pyiso.DateTime:
		d = x
	case time.Time:
		d = fromTime(x)
	case string:
		var err error
		if d, err = pyiso.FromISOFormat(x); err != nil {
			return nil, pyval.ValueError(err.Error())
		}
	default:
		panic(fmt.Sprintf("core: unsupported time value %T", v))
	}
	if pyiso.IsPlaceholderDate(d) {
		return nil, nil
	}
	if !d.Aware {
		d.Aware, d.OffsetUS = true, 0
	}
	return &d, nil
}

func instant(d *pyiso.DateTime) int64 { return d.Time().UnixMicro() }

// extreme is the first earliest (latest when later) known time among values, or nil.
func extreme(later bool, values []any) (*pyiso.DateTime, error) {
	var best *pyiso.DateTime
	for _, v := range values {
		d, err := AsDT(v)
		if err != nil {
			return nil, err
		}
		if d == nil {
			continue
		}
		if best == nil || later && instant(d) > instant(best) || !later && instant(d) < instant(best) {
			best = d
		}
	}
	return best, nil
}

// StatedAt is when something was said, for "stated after": mentioned_at with its seconds and
// microseconds cut in its own offset, or nil. Not occurred_*: a plan's event date lies after the
// day it was said.
func StatedAt(mentionedAt any) (*pyiso.DateTime, error) {
	d, err := AsDT(mentionedAt)
	if d != nil {
		d.Second, d.Microsecond = 0, 0
	}
	return d, err
}

// MinDate is the earliest known time, or nil.
func MinDate(values ...any) (*pyiso.DateTime, error) { return extreme(false, values) }

// MaxDate is the latest known time, or nil.
func MaxDate(values ...any) (*pyiso.DateTime, error) { return extreme(true, values) }

// TemporalBounds are the time columns an observation inherits from the facts behind it.
type TemporalBounds struct {
	EventDate, OccurredStart, OccurredEnd, MentionedAt *pyiso.DateTime
}

// MergedWith widens b by o: earliest event_date and occurred_start, latest occurred_end and
// mentioned_at, a missing value on either side ignored.
func (b TemporalBounds) MergedWith(o TemporalBounds) TemporalBounds {
	pick := func(later bool, x, y *pyiso.DateTime) *pyiso.DateTime {
		switch {
		case y == nil:
			return x
		case x == nil:
			return y
		case later && instant(y) > instant(x), !later && instant(y) < instant(x):
			return y
		}
		return x
	}
	return TemporalBounds{
		EventDate:     pick(false, b.EventDate, o.EventDate),
		OccurredStart: pick(false, b.OccurredStart, o.OccurredStart),
		OccurredEnd:   pick(true, b.OccurredEnd, o.OccurredEnd),
		MentionedAt:   pick(true, b.MentionedAt, o.MentionedAt),
	}
}

// SourceFields are the fields of one source memory an observation inherits; times as AsDT reads them.
type SourceFields struct {
	EventDate, OccurredStart, OccurredEnd, MentionedAt any
	Tags                                               []string
}

// SourceAggregation is what an observation inherits from its source memories.
type SourceAggregation struct {
	TemporalBounds
	Tags []string
}

// AggregateSourceFields aggregates the sources' times (earliest event_date and occurred_start,
// latest occurred_end and mentioned_at). Tags nil takes the first source's tags.
func AggregateSourceFields(sources []SourceFields, tags []string) (SourceAggregation, error) {
	if tags == nil {
		tags = []string{}
		if len(sources) > 0 && len(sources[0].Tags) > 0 {
			tags = sources[0].Tags
		}
	}
	agg := SourceAggregation{Tags: tags}
	col := func(f func(SourceFields) any) []any {
		out := make([]any, len(sources))
		for i, s := range sources {
			out[i] = f(s)
		}
		return out
	}
	var err error
	if agg.EventDate, err = MinDate(col(func(s SourceFields) any { return s.EventDate })...); err != nil {
		return agg, err
	}
	if agg.OccurredStart, err = MinDate(col(func(s SourceFields) any { return s.OccurredStart })...); err != nil {
		return agg, err
	}
	if agg.OccurredEnd, err = MaxDate(col(func(s SourceFields) any { return s.OccurredEnd })...); err != nil {
		return agg, err
	}
	agg.MentionedAt, err = MaxDate(col(func(s SourceFields) any { return s.MentionedAt })...)
	return agg, err
}
