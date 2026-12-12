package core

import (
	"reflect"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
)

var (
	early = time.Date(2020, 3, 1, 0, 0, 0, 0, time.UTC)
	late  = time.Date(2021, 7, 4, 12, 30, 0, 0, time.UTC)
)

func dt(t time.Time) *pyiso.DateTime {
	d := fromTime(t)
	return &d
}

func TestTemporalBoundsMergeUpstream(t *testing.T) {
	merged := TemporalBounds{EventDate: dt(late), OccurredStart: dt(late), OccurredEnd: dt(early)}.MergedWith(
		TemporalBounds{EventDate: dt(early), OccurredEnd: dt(late), MentionedAt: dt(late)})
	want := TemporalBounds{EventDate: dt(early), OccurredStart: dt(late), OccurredEnd: dt(late), MentionedAt: dt(late)}
	if !reflect.DeepEqual(merged, want) {
		t.Errorf("merged %+v", merged)
	}
	if got := (TemporalBounds{}).MergedWith(TemporalBounds{}); got != (TemporalBounds{}) {
		t.Errorf("empty merge %+v", got)
	}
}

func TestTemporalBoundsOfAggregationUpstream(t *testing.T) {
	agg, err := AggregateSourceFields([]SourceFields{
		{EventDate: late, OccurredStart: late, OccurredEnd: late, MentionedAt: early},
		{EventDate: early, OccurredStart: early, OccurredEnd: nil, MentionedAt: late},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := TemporalBounds{EventDate: dt(early), OccurredStart: dt(early), OccurredEnd: dt(late), MentionedAt: dt(late)}
	if !reflect.DeepEqual(agg.TemporalBounds, want) {
		t.Errorf("bounds %+v", agg.TemporalBounds)
	}
}

func TestAsDTReadsNaiveAsUTCAndDropsPlaceholders(t *testing.T) {
	d, err := AsDT("2026-03-05T09:00:00")
	if err != nil || d == nil || !d.Aware || d.OffsetUS != 0 {
		t.Errorf("naive: %+v %v", d, err)
	}
	for _, v := range []any{"0001-01-01T00:00:00", time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC), nil} {
		if d, err := AsDT(v); d != nil || err != nil {
			t.Errorf("%v: %+v %v", v, d, err)
		}
	}
	if d, _ := AsDT(time.Date(2026, 3, 5, 10, 0, 0, 0, time.FixedZone("", 3600))); d.OffsetUS != 3_600_000_000 || d.Hour != 10 {
		t.Errorf("fixed zone: %+v", d)
	}
}
