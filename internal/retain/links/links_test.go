package links

import (
	"errors"
	"math"
	"testing"
	"time"
)

func at(h, m int) *time.Time {
	t := time.Date(2024, 6, 5, h, m, 0, 0, time.UTC)
	return &t
}

func TestWithinBatchTemporalTable(t *testing.T) {
	berlin := time.FixedZone("", 3600)
	sameInstant := time.Date(2024, 6, 5, 11, 0, 0, 0, berlin)
	units := []Unit{
		{ID: "c", EventDate: at(16, 0), FactType: "world"},
		{ID: "a", EventDate: at(10, 0), FactType: "world"},
		{ID: "x", EventDate: at(10, 0), FactType: "experience"},
		{ID: "b", EventDate: &sameInstant, FactType: "world"},
		{ID: "n", FactType: "world"},
	}
	got := WithinBatchTemporal(units, 24, 1)
	want := []Link{
		{From: "a", To: "b", Type: TypeTemporal, Weight: 1},
		{From: "b", To: "a", Type: TypeTemporal, Weight: 1},
		{From: "b", To: "c", Type: TypeTemporal, Weight: 0.75},
		{From: "c", To: "b", Type: TypeTemporal, Weight: 0.75},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("link %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestMicrosToSecondsRoundsOnce(t *testing.T) {
	us := int64(1<<53 + 1)
	if got, want := microsToSeconds(us), 9007199254.740993; got != want {
		t.Errorf("microsToSeconds(%d) = %v, want %v", us, got, want)
	}
	if got := microsToSeconds(-1_500_000); got != -1.5 {
		t.Errorf("got %v", got)
	}
}

func TestCausalLinksIndexError(t *testing.T) {
	_, err := CausalLinks([]string{"u0"}, [][]CausalRelation{nil, {{RelationType: CausedBy, TargetFactIndex: 0}}}, CanonicalCausalTypes)
	var ie *IndexError
	if !errors.As(err, &ie) {
		t.Fatalf("err = %v", err)
	}
}

func TestSemanticSkipsInvalidRows(t *testing.T) {
	nan := float32(math.NaN())
	got := SemanticWithinBatch([]string{"a", "b", "c", "d"}, [][]float32{{1, 0}, {2, 0}, {0, 0}, {nan, 1}}, 50, 0.7)
	if len(got) != 2 || got[0].From != "a" || got[0].To != "b" || got[1].From != "b" || got[0].Weight != 1 {
		t.Fatalf("got %+v", got)
	}
}
