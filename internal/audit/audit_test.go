package audit

import (
	"math"
	"math/big"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func TestDurationMs(t *testing.T) {
	t0 := time.Date(2026, 2, 20, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		d    time.Duration
		want int64
	}{
		{0, 0}, {999 * time.Microsecond, 0}, {1000 * time.Microsecond, 1}, {1999 * time.Microsecond, 1},
		{90*time.Second + 123456*time.Microsecond, 90123}, {-1500 * time.Microsecond, -1},
	} {
		if got := DurationMs(t0, t0.Add(c.d)); got != c.want {
			t.Errorf("%s: got %d, want %d", c.d, got, c.want)
		}
	}
}

func TestStatsStart(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 47, 12, 5000, time.UTC)
	for p, want := range map[string]time.Time{
		"1d": now.Add(-24 * time.Hour), "30d": now.Add(-30 * 24 * time.Hour), "7d": now.Add(-7 * 24 * time.Hour), "x": now.Add(-7 * 24 * time.Hour),
	} {
		if got := StatsStart(p, now); !got.Equal(want) {
			t.Errorf("%s: got %s, want %s", p, got, want)
		}
	}
}

func TestSafeJSON(t *testing.T) {
	m := pyjson.NewOrderedMap()
	m.Set("a", math.NaN())
	m.Set("b", []any{math.Inf(1), int64(2)})
	if got := SafeJSON(m); got != `{"a": null, "b": [null, 2]}` {
		t.Errorf("non-finite: %v", got)
	}
	huge, _ := new(big.Int).SetString("99999999999999999999999", 10)
	m2 := pyjson.NewOrderedMap()
	m2.Set("a", math.NaN())
	m2.Set("n", huge)
	if got := SafeJSON(m2); got != `{"a": NaN, "n": 99999999999999999999999}` {
		t.Errorf("wide int: %v", got)
	}
	if SafeJSON(nil) != nil {
		t.Error("nil")
	}
}
