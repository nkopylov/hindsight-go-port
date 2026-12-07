package llmtrace

import (
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
)

func TestCallTypeClause(t *testing.T) {
	want := map[string]string{
		"embedding": `scope LIKE 'embedding\_%' ESCAPE '\'`,
		"rerank":    `scope = 'rerank'`,
		"decision":  `scope LIKE 'decision\_%' ESCAPE '\'`,
		"llm": `NOT (COALESCE(scope, '') LIKE 'embedding\_%' ESCAPE '\' OR COALESCE(scope, '') = 'rerank' OR ` +
			`COALESCE(scope, '') LIKE 'decision\_%' ESCAPE '\')`,
	}
	for k, w := range want {
		got, err := CallTypeClause(k)
		if err != nil || got != w {
			t.Errorf("%s: got %q, %v; want %q", k, got, err, w)
		}
	}
	if _, err := CallTypeClause("LLM"); err == nil || err.Error() != "call_type must be one of embedding, rerank, decision, llm, got 'LLM'" {
		t.Errorf("unknown kind: %v", err)
	}
}

func TestStatsWindow(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 47, 12, 345678000, time.UTC)
	for _, c := range []struct {
		period, trunc string
		start         time.Time
	}{
		{"1d", "hour", time.Date(2026, 2, 28, 10, 0, 0, 0, time.UTC)},
		{"30d", "day", time.Date(2026, 1, 30, 9, 47, 12, 345678000, time.UTC)},
		{"7d", "day", time.Date(2026, 2, 22, 9, 47, 12, 345678000, time.UTC)},
		{"bogus", "day", time.Date(2026, 2, 22, 9, 47, 12, 345678000, time.UTC)},
		{"", "day", time.Date(2026, 2, 22, 9, 47, 12, 345678000, time.UTC)},
	} {
		trunc, start := StatsWindow(c.period, now)
		if trunc != c.trunc || !start.Equal(c.start) {
			t.Errorf("%q: got %s %s, want %s %s", c.period, trunc, start, c.trunc, c.start)
		}
	}
}

func TestRetentionDays(t *testing.T) {
	for _, c := range []struct {
		sweep, days int
		enabled     bool
		want        int
	}{
		{3600, 1, true, 1}, {0, 1, true, 0}, {3600, 0, true, 0}, {3600, 5, false, 0}, {3600, -1, true, 0},
	} {
		s := &config.StaticConfig{RetentionSweepIntervalSeconds: c.sweep, LLMTraceEnabled: c.enabled, LLMTraceRetentionDays: c.days}
		got := RetentionDays(s)
		if (got == nil) != (c.want == 0) || got != nil && *got != c.want {
			t.Errorf("%+v: got %v", c, got)
		}
	}
}
