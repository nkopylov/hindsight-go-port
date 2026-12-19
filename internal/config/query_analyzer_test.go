package config

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// Upstream tests/test_text2date_query_analyzer.py test_config and test_invalid_name_warns (8a4563fde).
func TestQueryAnalyzer(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	for _, c := range []struct {
		env  []string
		want string
		warn bool
	}{
		{nil, "text2date", false},
		{[]string{"HINDSIGHT_API_QUERY_ANALYZER=dateparser"}, "dateparser", false},
		{[]string{"HINDSIGHT_API_QUERY_ANALYZER= Text2Date "}, "text2date", false},
		{[]string{"HINDSIGHT_API_QUERY_ANALYZER=nope"}, "text2date", true},
	} {
		buf.Reset()
		cfg, err := Parse(c.env)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Static.QueryAnalyzer != c.want {
			t.Errorf("%v: query_analyzer = %q, want %q", c.env, cfg.Static.QueryAnalyzer, c.want)
		}
		const msg = "Invalid query analyzer 'nope', must be one of ('text2date', 'dateparser'). Defaulting to 'text2date'."
		if got := strings.Contains(buf.String(), msg); got != c.warn {
			t.Errorf("%v: warning logged %v, want %v:\n%s", c.env, got, c.warn, buf.String())
		}
	}
}
