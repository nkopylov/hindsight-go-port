package entities

import (
	"slices"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
)

func TestForgetMentionsDropsEarliestPerID(t *testing.T) {
	d := func(day int) *pyiso.Zoned {
		return &pyiso.Zoned{DateTime: pyiso.DateTime{Year: 2026, Month: 1, Day: day, Aware: true}}
	}
	s := Stats{mentions: []Stat{{"a", d(1)}, {"b", d(2)}, {"a", d(3)}, {"a", d(4)}}}
	s.ForgetMentions([]string{"a", "a", "c"})
	var got []int
	for _, m := range s.mentions {
		got = append(got, m.EventDate.Day)
	}
	if !slices.Equal(got, []int{2, 4}) {
		t.Errorf("kept days %v, want [2 4]", got)
	}
}

func TestLaterDate(t *testing.T) {
	a := &pyiso.Zoned{DateTime: pyiso.DateTime{Year: 2026, Month: 1, Day: 1, Aware: true}}
	b := &pyiso.Zoned{DateTime: pyiso.DateTime{Year: 2026, Month: 1, Day: 2, Aware: true}}
	same := &pyiso.Zoned{DateTime: pyiso.DateTime{Year: 2026, Month: 1, Day: 1, Hour: 1, Aware: true, OffsetUS: 3600_000_000}}
	for _, c := range []struct {
		x, y, want *pyiso.Zoned
	}{{nil, a, a}, {a, nil, a}, {a, b, b}, {b, a, b}, {a, same, same}} {
		got, err := laterDate(c.x, c.y)
		if err != nil || got != c.want {
			t.Errorf("laterDate(%v, %v) = %v, %v", c.x, c.y, got, err)
		}
	}
	naive := &pyiso.Zoned{DateTime: pyiso.DateTime{Year: 2026, Month: 1, Day: 1}}
	if _, err := laterDate(a, naive); err == nil {
		t.Error("aware vs naive: want an error")
	}
}
